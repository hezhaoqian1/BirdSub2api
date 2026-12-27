package cryptodeposit

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"
)

// memStore is an in-memory Store with the same rules as PGStore (the
// status guards, the one-in-flight-sweep rule, the never-reused index), so
// the engine can be tested without a database. PGStore itself is covered by
// store_pg_integration_test.go.
type memStore struct {
	mu        sync.Mutex
	now       func() time.Time
	nextIndex uint64
	nextID    int64
	addresses []AddressRow
	deposits  []*Deposit
	// afterAddressLoad runs once, right after the next load of the watch list.
	afterAddressLoad func()
	sweeps           []*Sweep
	states           map[string]*ChainState
	emails           map[int64]string
	failedAt         map[int64]time.Time // deposit -> its last failed confirmation
}

func newMemStore(now func() time.Time) *memStore {
	return &memStore{now: now, nextIndex: 1, states: map[string]*ChainState{}, emails: map[int64]string{}}
}

var _ Store = (*memStore)(nil)

func (m *memStore) id() int64 { m.nextID++; return m.nextID }

func (m *memStore) AddressOfUser(_ context.Context, userID int64, hub Address) (*AddressRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.addresses {
		if a.UserID == userID && a.Hub == hub {
			c := a
			return &c, nil
		}
	}
	return nil, nil
}

func (m *memStore) AllocateAddress(ctx context.Context, userID int64, hub Address, initCodeHash Hash, derive func(uint64) Address) (*AddressRow, error) {
	if row, _ := m.AddressOfUser(ctx, userID, hub); row != nil {
		return row, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	index := m.nextIndex
	m.nextIndex++
	row := AddressRow{ID: m.id(), UserID: userID, Index: index, Address: derive(index), Hub: hub, InitCodeHash: initCodeHash, CreatedAt: m.now()}
	m.addresses = append(m.addresses, row)
	return &row, nil
}

func (m *memStore) AddressesAfter(_ context.Context, afterID int64, limit int) ([]AddressRow, error) {
	m.mu.Lock()
	var out []AddressRow
	for _, a := range m.addresses {
		if a.ID > afterID && len(out) < limit {
			out = append(out, a)
		}
	}
	hook := m.afterAddressLoad
	m.afterAddressLoad = nil
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

func (m *memStore) FindAddress(_ context.Context, addr Address) (*AddressRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.addresses {
		if a.Address == addr {
			c := a
			return &c, nil
		}
	}
	return nil, nil
}

func (m *memStore) PageAddresses(_ context.Context, search string, _, _ int) ([]AdminAddress, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AdminAddress
	for _, a := range m.addresses {
		if search != "" && !strings.Contains(a.Address.Lower(), strings.ToLower(search)) {
			continue
		}
		item := AdminAddress{AddressRow: a, UserEmail: m.emails[a.UserID]}
		for _, d := range m.deposits {
			if d.To != a.Address {
				continue
			}
			if d.Status == StatusCredited {
				item.DepositCount++
				item.TotalCredited = item.TotalCredited.Add(d.Amount)
			}
			if (d.Status == StatusCredited || d.Status == StatusBelowMin) && !d.Swept {
				item.Unswept = item.Unswept.Add(d.Amount)
			}
		}
		out = append(out, item)
	}
	return out, len(out), nil
}

func (m *memStore) UpsertDeposit(_ context.Context, d Deposit) (bool, error) {
	if d.AmountRaw == nil || d.AmountRaw.Sign() <= 0 {
		return false, errors.New("deposit amount must be positive")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.deposits {
		if e.Chain == d.Chain && e.TxHash == d.TxHash && e.LogIndex == d.LogIndex {
			sameAmount := e.AmountRaw.Cmp(d.AmountRaw) == 0
			if e.Status == StatusConfirming || e.Status == StatusDropped || (e.Status == StatusBelowMin && !sameAmount) {
				same := e.Status == StatusConfirming && e.TokenContract == d.TokenContract && e.From == d.From && e.To == d.To && sameAmount
				c := d
				c.ID, c.Status, c.DetectedAt, c.Swept, c.SweepID = e.ID, StatusConfirming, m.now(), e.Swept, e.SweepID
				if same {
					c.DetectedAt, c.FailCount = e.DetectedAt, e.FailCount
				}
				*e = c
			}
			return false, nil
		}
	}
	c := d
	c.ID, c.Status, c.DetectedAt = m.id(), StatusConfirming, m.now()
	m.deposits = append(m.deposits, &c)
	return true, nil
}

func (m *memStore) DepositsToConfirm(_ context.Context, chain string, upToBlock uint64, limit int) ([]Deposit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	byUser := map[int64][]Deposit{}
	for _, d := range m.deposits {
		if d.Chain != chain || d.Status != StatusConfirming || d.BlockNumber > upToBlock ||
			(d.FailCount >= confirmTries && m.now().Sub(m.failedAt[d.ID]) < confirmPause) {
			continue
		}
		byUser[d.UserID] = append(byUser[d.UserID], *d)
	}
	first := func(a, b Deposit) int { return cmp.Or(cmp.Compare(a.FailCount, b.FailCount), cmp.Compare(a.ID, b.ID)) }
	var out []Deposit
	for turn, more := 0, true; more; turn++ {
		var round []Deposit
		for _, rows := range byUser {
			if turn == 0 {
				slices.SortFunc(rows, first)
			}
			if turn < len(rows) {
				round = append(round, rows[turn])
			}
		}
		slices.SortFunc(round, first)
		out, more = append(out, round...), len(round) > 0
	}
	return out[:min(limit, len(out))], nil
}

func (m *memStore) deposit(id int64) *Deposit {
	for _, d := range m.deposits {
		if d.ID == id {
			return d
		}
	}
	return nil
}

func (m *memStore) MarkDepositCredited(_ context.Context, paid Deposit, orderID int64, rate, creditAmount decimal.Decimal) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.deposit(paid.ID)
	if d == nil || (d.Status != StatusConfirming && d.Status != StatusCredited) ||
		d.TokenContract != paid.TokenContract || d.To != paid.To || d.AmountRaw.Cmp(paid.AmountRaw) != 0 {
		return errDepositChanged
	}
	now := m.now()
	d.Status, d.PaymentOrderID, d.LastError = StatusCredited, &orderID, ""
	d.CreditRate = decimal.NullDecimal{Decimal: rate, Valid: true}
	d.CreditAmount = decimal.NullDecimal{Decimal: creditAmount, Valid: true}
	if d.CreditedAt == nil {
		d.CreditedAt = &now
	}
	return nil
}

func (m *memStore) MarkDepositStatus(_ context.Context, seen Deposit, status, note string) error {
	if status != StatusBelowMin && status != StatusDropped {
		return errors.New("refusing status " + status)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.deposit(seen.ID); d != nil && d.Status == StatusConfirming && d.TokenContract == seen.TokenContract &&
		d.To == seen.To && d.AmountRaw.Cmp(seen.AmountRaw) == 0 && d.BlockHash == seen.BlockHash {
		d.Status, d.LastError = status, note
	}
	return nil
}

func (m *memStore) NoteDepositFailure(_ context.Context, id int64, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.deposit(id); d != nil && d.Status == StatusConfirming {
		d.FailCount++
		if m.failedAt == nil {
			m.failedAt = map[int64]time.Time{}
		}
		m.failedAt[id] = m.now()
		d.LastError = note
	}
	return nil
}

func (m *memStore) UserDeposits(_ context.Context, userID int64, limit int) ([]Deposit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Deposit
	for i := len(m.deposits) - 1; i >= 0; i-- {
		if d := m.deposits[i]; d.UserID == userID && (limit <= 0 || len(out) < limit) {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (m *memStore) PageDeposits(_ context.Context, f DepositFilter, _, _ int) ([]AdminDeposit, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AdminDeposit
	for i := len(m.deposits) - 1; i >= 0; i-- {
		d := m.deposits[i]
		if (f.Status != "" && d.Status != f.Status) || (f.Chain != "" && d.Chain != f.Chain) || (f.UserID > 0 && d.UserID != f.UserID) {
			continue
		}
		if s := strings.ToLower(strings.TrimSpace(f.Search)); s != "" &&
			!strings.Contains(d.TxHash.Hex(), s) && !strings.Contains(d.To.Lower(), s) && !strings.Contains(d.From.Lower(), s) {
			continue
		}
		out = append(out, AdminDeposit{Deposit: *d, UserEmail: m.emails[d.UserID]})
	}
	return out, len(out), nil
}

func (m *memStore) Stats(_ context.Context, dayStart time.Time) (Stats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Stats{AddressCount: len(m.addresses)}
	for _, d := range m.deposits {
		switch d.Status {
		case StatusConfirming:
			st.ConfirmingCount++
		case StatusCredited:
			st.DepositCount++
			st.TotalAmount = st.TotalAmount.Add(d.Amount)
			st.TotalCredit = st.TotalCredit.Add(d.CreditAmount.Decimal)
			if d.CreditedAt != nil && !d.CreditedAt.Before(dayStart) {
				st.TodayCount++
				st.TodayAmount = st.TodayAmount.Add(d.Amount)
			}
		}
		if d.Status == StatusCredited || d.Status == StatusBelowMin {
			if d.Swept {
				st.SweptAmount = st.SweptAmount.Add(d.Amount)
			} else {
				st.UnsweptAmount = st.UnsweptAmount.Add(d.Amount)
			}
		}
	}
	for _, s := range m.sweeps {
		if s.Status != SweepSent && s.FeeNative.Valid {
			st.SweepFees = st.SweepFees.Add(s.FeeNative.Decimal)
		}
	}
	return st, nil
}

func (m *memStore) InflightSweep(_ context.Context, chain string) (*Sweep, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sweeps {
		if s.Chain == chain && s.Status == SweepSent {
			c := *s
			return &c, nil
		}
	}
	return nil, nil
}

func (m *memStore) InsertSweep(_ context.Context, s Sweep) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.sweeps {
		if e.Chain == s.Chain && e.Status == SweepSent {
			return 0, errors.New("duplicate key value violates unique constraint uq_crypto_sweeps_inflight")
		}
	}
	c := s
	c.ID, c.Status, c.CreatedAt, c.UpdatedAt = m.id(), SweepSent, m.now(), m.now()
	m.sweeps = append(m.sweeps, &c)
	return c.ID, nil
}

func (m *memStore) sweep(id int64) *Sweep {
	for _, s := range m.sweeps {
		if s.ID == id {
			return s
		}
	}
	return nil
}

func (m *memStore) FinishSweep(_ context.Context, id int64, status string, amount decimal.Decimal, fee decimal.NullDecimal, note string) error {
	if status != SweepConfirmed && status != SweepFailed {
		return errors.New("refusing status " + status)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sweep(id); s != nil && s.Status == SweepSent {
		now := m.now()
		s.Status, s.Amount, s.FeeNative, s.Error, s.UpdatedAt = status, amount, fee, note, now
		if status == SweepConfirmed {
			s.ConfirmedAt = &now
		}
	}
	return nil
}

func (m *memStore) TouchSweep(_ context.Context, id int64, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sweep(id); s != nil && s.Status == SweepSent {
		s.Error, s.UpdatedAt = note, m.now()
	}
	return nil
}

func (m *memStore) SweepCandidates(_ context.Context, chain string, hub Address, failedSince, refusedSince time.Time, limit int) ([]SweepCandidate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type key struct{ addr, token Address }
	sums := map[key]*SweepCandidate{}
	for _, d := range m.deposits {
		if d.Chain != chain || d.Swept || (d.Status != StatusCredited && d.Status != StatusBelowMin) {
			continue
		}
		var owner *AddressRow
		for i := range m.addresses {
			if m.addresses[i].Address == d.To && m.addresses[i].Hub == hub {
				owner = &m.addresses[i]
			}
		}
		if owner == nil {
			continue
		}
		backoff := false
		for _, s := range m.sweeps {
			if s.Chain == chain && s.Address == d.To && s.TokenContract == d.TokenContract && s.Status == SweepFailed {
				since := failedSince
				if strings.HasPrefix(s.Error, sweepRefusedNote) {
					since = refusedSince
				}
				backoff = backoff || s.UpdatedAt.After(since)
			}
		}
		k := key{d.To, d.TokenContract}
		if sums[k] == nil {
			sums[k] = &SweepCandidate{Address: d.To, Index: owner.Index, Hub: owner.Hub, TokenSymbol: d.TokenSymbol, TokenContract: d.TokenContract, BackingOff: backoff}
		}
		sums[k].Pending = sums[k].Pending.Add(d.Amount)
	}
	out := make([]SweepCandidate, 0, len(sums))
	for _, c := range sums {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BackingOff != out[j].BackingOff {
			return out[j].BackingOff
		}
		if !out[i].Pending.Equal(out[j].Pending) {
			return out[i].Pending.GreaterThan(out[j].Pending)
		}
		return out[i].Index < out[j].Index
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memStore) MarkDepositsSwept(_ context.Context, chain string, addr, token Address, beforeBlock uint64, sweepID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.deposits {
		if d.Chain == chain && d.To == addr && d.TokenContract == token && !d.Swept &&
			(d.Status == StatusCredited || d.Status == StatusBelowMin) && d.BlockNumber < beforeBlock {
			d.Swept = true
			if sweepID > 0 {
				id := sweepID
				d.SweepID = &id
			}
		}
	}
	return nil
}

func (m *memStore) CountSweepsSince(_ context.Context, chain string, since time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sweeps {
		if s.Chain == chain && s.CreatedAt.After(since) && s.RawTx != "" {
			n++
		}
	}
	return n, nil
}

func (m *memStore) PageSweeps(_ context.Context, _, _ int) ([]Sweep, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Sweep
	for i := len(m.sweeps) - 1; i >= 0; i-- {
		out = append(out, *m.sweeps[i])
	}
	return out, len(out), nil
}

func (m *memStore) ChainState(_ context.Context, chain string) (*ChainState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.states[chain]; ok {
		c := *s
		return &c, nil
	}
	return nil, nil
}

func (m *memStore) state(chain string) *ChainState {
	if m.states[chain] == nil {
		m.states[chain] = &ChainState{Chain: chain, HubStatus: "{}"}
	}
	return m.states[chain]
}

func (m *memStore) SaveScanProgress(_ context.Context, chain string, cursor, head uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.state(chain)
	if head > s.Head {
		s.HeadMovedAt = m.now()
	}
	s.Cursor, s.Head, s.UpdatedAt = cursor, head, m.now()
	return nil
}

func (m *memStore) SaveSecondLook(_ context.Context, chain string, from, to uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.state(chain); s.Second == from {
		s.Second = to
	}
	return nil
}

func (m *memStore) SaveHubStatus(_ context.Context, chain, hubStatusJSON string, operatorBalance decimal.NullDecimal) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.state(chain)
	s.HubStatus, s.OperatorBalance = hubStatusJSON, operatorBalance
	return nil
}

func (m *memStore) RequestRescan(_ context.Context, chain string, from, to uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.states[chain]
	if !ok {
		return nil
	}
	if s.RescanTo == 0 {
		s.RescanFrom = from
	} else {
		s.RescanFrom = min(s.RescanFrom, from)
	}
	s.RescanTo = max(s.RescanTo, to)
	return nil
}

func (m *memStore) AdvanceRescan(_ context.Context, chain string, from, next uint64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.states[chain]
	if !ok || s.RescanTo == 0 || s.RescanFrom != from {
		return false, nil
	}
	if next > s.RescanTo {
		s.RescanFrom, s.RescanTo = 0, 0
	} else {
		s.RescanFrom = next
	}
	return true, nil
}

func (m *memStore) ClearRescan(_ context.Context, chain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.states[chain]; ok {
		s.RescanFrom, s.RescanTo = 0, 0
	}
	return nil
}

func (m *memStore) CountAddressesSince(_ context.Context, since time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, a := range m.addresses {
		if !a.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

// Test accessors.

func (m *memStore) allDeposits() []Deposit {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Deposit, 0, len(m.deposits))
	for _, d := range m.deposits {
		out = append(out, *d)
	}
	return out
}

func (m *memStore) allSweeps() []Sweep {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Sweep, 0, len(m.sweeps))
	for _, s := range m.sweeps {
		out = append(out, *s)
	}
	return out
}

func (m *memStore) CloseBelowMinimum(_ context.Context, chain string, min decimal.Decimal, upToBlock uint64, note string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, d := range m.deposits {
		if d.Chain == chain && d.Status == StatusConfirming && d.Amount.LessThan(min) && d.BlockNumber <= upToBlock {
			d.Status, d.LastError = StatusBelowMin, note
			n++
		}
	}
	return n, nil
}

func (m *memStore) CreditedInAnotherBlock(_ context.Context, chain string, txHash, blockHash Hash) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.deposits {
		if d.Chain == chain && d.TxHash == txHash && d.Status == StatusCredited && d.BlockHash != blockHash {
			return true, nil
		}
	}
	return false, nil
}
