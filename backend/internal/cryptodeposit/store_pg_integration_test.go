package cryptodeposit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/shopspring/decimal"
)

// These tests run PGStore and migration 263 against a real PostgreSQL. They
// are skipped unless CRYPTO_DEPOSIT_TEST_DSN names a database the test may
// create a scratch schema in, for example:
//
//	CRYPTO_DEPOSIT_TEST_DSN='postgres://postgres:pw@127.0.0.1:25432/sub2api?sslmode=disable' go test ./internal/cryptodeposit/
func openTestPG(t *testing.T) *sql.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("CRYPTO_DEPOSIT_TEST_DSN"))
	if dsn == "" {
		t.Skip("CRYPTO_DEPOSIT_TEST_DSN is not set")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("cd_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open("postgres", dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = admin.Close()
	})
	// The only table of the host application the store reads.
	if _, err := db.Exec(`CREATE TABLE users (id BIGINT PRIMARY KEY, email TEXT NOT NULL);
		INSERT INTO users VALUES (7, 'seven@example.com'), (8, 'eight@example.com')`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../../migrations/263_crypto_deposit.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // must be safe to run twice
		if _, err := db.Exec(string(migration)); err != nil {
			t.Fatalf("migration 263: %v", err)
		}
	}
	return db
}

func TestPGStoreFullFlow(t *testing.T) {
	db := openTestPG(t)
	h := newHarnessOn(t, NewPGStore(db), time.Now())
	ctx := h.ctx()

	addr := h.address(7)
	if again := h.address(7); again != addr {
		t.Fatalf("address changed: %s -> %s", addr.Hex(), again.Hex())
	}
	other := h.address(8)
	if other == addr {
		t.Fatal("two users share an address")
	}
	if want := DepositAddress(h.pins.Hub, h.pins.InitCodeHash, 1); addr != want {
		t.Fatalf("first address %s, want index 1 = %s", addr.Hex(), want.Hex())
	}

	tx := h.pay(addr, "10")
	h.pay(addr, "0.5")
	h.pay(other, "123.456789012345678")
	h.tick()
	views, err := h.svc.Deposits(ctx, 7, 20)
	if err != nil || len(views) != 2 || views[0].Status != StatusConfirming {
		t.Fatalf("deposits after first sight: %+v %v", views, err)
	}
	h.confirm()
	h.tick()
	if h.orders.balanceOf(7) != "66.50" || h.orders.balanceOf(8) != "820.99" {
		t.Fatalf("balances %s / %s", h.orders.balanceOf(7), h.orders.balanceOf(8))
	}
	views, _ = h.svc.Deposits(ctx, 7, 20)
	statuses := map[string]string{}
	for _, v := range views {
		statuses[v.Amount] = v.Status + "/" + v.CreditAmount
	}
	if statuses["10"] != "credited/66.50" || statuses["0.5"] != "below_min/" {
		t.Fatalf("statuses: %v", statuses)
	}

	// Exact 18-decimal amounts survive the round trip.
	rows, total, err := h.svc.AdminDeposits(ctx, DepositFilter{UserID: 8}, 1, 20)
	if err != nil || total != 1 || rows[0].Amount != "123.456789012345678" || rows[0].UserEmail != "eight@example.com" {
		t.Fatalf("admin deposits for user 8: %+v %d %v", rows, total, err)
	}
	for name, f := range map[string]DepositFilter{
		"by status":   {Status: StatusBelowMin},
		"by tx hash":  {Search: tx.Hex()},
		"by tx piece": {Search: strings.ToUpper(tx.Hex()[10:30])},
		"by email":    {Search: "SEVEN@", Status: StatusCredited},
		"by address":  {Search: addr.Hex()[:12], Status: StatusCredited},
	} {
		if _, total, err := h.svc.AdminDeposits(ctx, f, 1, 20); err != nil || total != 1 {
			t.Errorf("filter %s: total %d, %v", name, total, err)
		}
	}
	if _, total, _ := h.svc.AdminDeposits(ctx, DepositFilter{Search: "100%_"}, 1, 20); total != 0 {
		t.Errorf("LIKE wildcards in a search term must be literal, matched %d rows", total)
	}

	// Forwarding.
	if err := h.svc.RequestSweep(ctx); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		h.tick()
		h.clock.Advance(time.Second) // a later request is a new request
		if err := h.svc.RequestSweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.treasuryBalance(); got != "133.956789012345678" {
		t.Fatalf("treasury holds %s", got)
	}
	sweeps, total, err := h.svc.AdminSweeps(ctx, 1, 20)
	if err != nil || total != 2 || sweeps[0].Status != SweepConfirmed || sweeps[1].Status != SweepConfirmed || sweeps[0].Fee == "" {
		t.Fatalf("sweeps: %+v %d %v", sweeps, total, err)
	}
	rows, _, _ = h.svc.AdminDeposits(ctx, DepositFilter{}, 1, 20)
	for _, r := range rows {
		if r.Swept == nil || !*r.Swept {
			t.Fatalf("deposit %d not marked forwarded", r.ID)
		}
	}

	st, err := h.svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Stats.AddressCount != 2 || st.Stats.DepositCount != 2 || st.Stats.TotalAmount != "133.46" ||
		st.Stats.TotalCredit != "887.49" || st.Stats.TodayCount != 2 || st.Stats.UnsweptAmount != "0" ||
		st.Stats.SweptAmount != "133.96" || st.Stats.SweepFees == "0" {
		t.Fatalf("stats: %+v", st.Stats)
	}
	if len(st.Chains) != 1 || !st.Chains[0].Hub.Verified || !st.Chains[0].Hub.Sweepable || st.Chains[0].Head == 0 || st.Chains[0].OperatorBalance == "" {
		t.Fatalf("chain status: %+v", st.Chains)
	}

	addresses, total, err := h.svc.AdminAddresses(ctx, "", 1, 20)
	if err != nil || total != 2 || !addresses[0].Current {
		t.Fatalf("addresses: %+v %d %v", addresses, total, err)
	}
	for _, search := range []string{"eight@", other.Hex()[2:14], "8"} {
		got, total, err := h.svc.AdminAddresses(ctx, search, 1, 20)
		if err != nil || total != 1 || got[0].UserID != 8 || got[0].DepositCount != 1 || got[0].TotalCredited != "123.46" {
			t.Errorf("address search %q: %+v %d %v", search, got, total, err)
		}
	}

	before, _ := NewPGStore(db).ChainState(ctx, ChainBSC)
	target, err := h.svc.Rescan(ctx, ChainBSC, 50)
	after, _ := NewPGStore(db).ChainState(ctx, ChainBSC)
	if err != nil || target != before.Cursor-50 || after.Cursor != before.Cursor ||
		after.RescanFrom != target || after.RescanTo != before.Cursor {
		t.Fatalf("rescan: target %d, state %+v -> %+v, %v", target, before, after, err)
	}
	h.tick()
	if h.orders.count() != 2 {
		t.Fatalf("a rescan credited again: %d orders", h.orders.count())
	}
	if done, _ := NewPGStore(db).ChainState(ctx, ChainBSC); done.RescanTo != 0 || done.RescanFrom != 0 || done.Cursor < before.Cursor {
		t.Fatalf("after the rescan: %+v", done)
	}
}

func TestPGStoreRules(t *testing.T) {
	db := openTestPG(t)
	store := NewPGStore(db)
	ctx := context.Background()
	hub, initCodeHash := Address{0xaa}, Hash{0xbb}
	derive := func(i uint64) Address { return DepositAddress(hub, initCodeHash, i) }

	// Concurrent first requests of one user converge on one row; indexes are
	// never shared between users.
	var wg sync.WaitGroup
	got := make([]*AddressRow, 40)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row, err := store.AllocateAddress(ctx, int64(100+i%4), hub, initCodeHash, derive)
			if err != nil {
				t.Errorf("AllocateAddress: %v", err)
				return
			}
			got[i] = row
		}()
	}
	wg.Wait()
	byUser, byIndex := map[int64]Address{}, map[uint64]int64{}
	for _, row := range got {
		if row == nil {
			t.Fatal("missing row")
		}
		if prev, ok := byUser[row.UserID]; ok && prev != row.Address {
			t.Fatalf("user %d got two addresses", row.UserID)
		}
		byUser[row.UserID] = row.Address
		if owner, ok := byIndex[row.Index]; ok && owner != row.UserID {
			t.Fatalf("index %d given to users %d and %d", row.Index, owner, row.UserID)
		}
		byIndex[row.Index] = row.UserID
		if row.Index == 0 || row.Address != derive(row.Index) || row.Hub != hub || row.InitCodeHash != initCodeHash {
			t.Fatalf("bad row: %+v", row)
		}
	}
	if len(byUser) != 4 || len(byIndex) != 4 {
		t.Fatalf("%d users, %d indexes", len(byUser), len(byIndex))
	}
	// A new hub means new addresses for the same users.
	hub2 := Address{0xcc}
	row2, err := store.AllocateAddress(ctx, 100, hub2, initCodeHash, func(i uint64) Address { return DepositAddress(hub2, initCodeHash, i) })
	if err != nil || row2.Address == byUser[100] {
		t.Fatalf("address under a new hub: %+v %v", row2, err)
	}
	if found, err := store.FindAddress(ctx, byUser[100]); err != nil || found == nil || found.UserID != 100 {
		t.Fatalf("FindAddress: %+v %v", found, err)
	}
	if missing, err := store.FindAddress(ctx, Address{0x01}); err != nil || missing != nil {
		t.Fatalf("FindAddress of an unknown address: %+v %v", missing, err)
	}
	if page, err := store.AddressesAfter(ctx, 0, 3); err != nil || len(page) != 3 {
		t.Fatalf("AddressesAfter: %d %v", len(page), err)
	}

	// Deposit status rules.
	token := Address{0x55}
	dep := Deposit{
		Chain: ChainBSC, TxHash: Hash{0x01}, LogIndex: 4, BlockNumber: 100, BlockHash: Hash{0x10}, TokenSymbol: "USDT",
		TokenContract: token, From: Address{0x02}, To: byUser[100], UserID: 100,
		AmountRaw: big.NewInt(5_000_000_000_000_000_000), Amount: decimal.RequireFromString("5"),
	}
	if inserted, err := store.UpsertDeposit(ctx, dep); err != nil || !inserted {
		t.Fatalf("first upsert: %v %v", inserted, err)
	}
	moved := dep
	moved.BlockNumber, moved.BlockHash = 103, Hash{0x13}
	if inserted, err := store.UpsertDeposit(ctx, moved); err != nil || inserted {
		t.Fatalf("second upsert: %v %v", inserted, err)
	}
	list, _ := depositsByStatus(ctx, store, StatusConfirming, 10)
	if len(list) != 1 || list[0].BlockNumber != 103 || list[0].BlockHash != (Hash{0x13}) || list[0].AmountRaw.Cmp(dep.AmountRaw) != 0 {
		t.Fatalf("after re-sighting: %+v", list)
	}
	id := list[0].ID
	// Reported with another amount, the later report counts: the first one may
	// have come from a node that made it up.
	forged := dep
	forged.AmountRaw, forged.Amount = big.NewInt(9), decimal.RequireFromString("0.000000000000000009")
	forged.BlockNumber = 999
	if _, err := store.UpsertDeposit(ctx, forged); err != nil {
		t.Fatal(err)
	}
	if list, _ = depositsByStatus(ctx, store, StatusConfirming, 10); len(list) != 1 || list[0].ID != id || list[0].BlockNumber != 999 || list[0].AmountRaw.Int64() != 9 {
		t.Fatalf("a later report must replace an unproven one: %+v", list)
	}
	if err := store.MarkDepositCredited(ctx, list[0], 76, decimal.NewFromInt(1), decimal.NewFromInt(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE crypto_deposits SET status = 'confirming', payment_order_id = NULL, credited_at = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertDeposit(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDepositCredited(ctx, list[0], 76, decimal.NewFromInt(1), decimal.NewFromInt(1)); !errors.Is(err, errDepositChanged) {
		t.Fatalf("closed a row that no longer describes what was paid: %v", err)
	}
	if list, _ = depositsByStatus(ctx, store, StatusConfirming, 10); len(list) != 1 || list[0].AmountRaw.Cmp(dep.AmountRaw) != 0 {
		t.Fatalf("%+v", list)
	}
	if err := store.NoteDepositFailure(ctx, id, strings.Repeat("x", 2000)); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDepositStatus(ctx, list[0], StatusCredited, ""); err == nil {
		t.Fatal("MarkDepositStatus must not be a way to mark a deposit credited")
	}
	wrong := list[0]
	wrong.AmountRaw = big.NewInt(9)
	if err := store.MarkDepositStatus(ctx, wrong, StatusDropped, "another transfer"); err != nil {
		t.Fatal(err)
	}
	if list, _ = depositsByStatus(ctx, store, StatusConfirming, 10); len(list) != 1 {
		t.Fatal("closed a row for the fault of what it said before")
	}
	if err := store.MarkDepositStatus(ctx, list[0], StatusDropped, "gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertDeposit(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if list, _ = depositsByStatus(ctx, store, StatusConfirming, 10); len(list) != 1 || list[0].FailCount != 0 {
		t.Fatalf("a dropped deposit seen again must wait for confirmation again: %+v", list)
	}
	if err := store.MarkDepositCredited(ctx, list[0], 77, decimal.RequireFromString("6.65"), decimal.RequireFromString("33.25")); err != nil {
		t.Fatal(err)
	}
	later := moved
	later.BlockNumber = 500
	if _, err := store.UpsertDeposit(ctx, later); err != nil {
		t.Fatal(err)
	}
	credited, _ := depositsByStatus(ctx, store, StatusCredited, 10)
	if len(credited) != 1 {
		t.Fatalf("%+v", credited)
	}
	if err := store.MarkDepositStatus(ctx, credited[0], StatusDropped, "late"); err != nil {
		t.Fatal(err)
	}
	credited, _ = depositsByStatus(ctx, store, StatusCredited, 10)
	if len(credited) != 1 || credited[0].BlockNumber != 103 || credited[0].PaymentOrderID == nil || *credited[0].PaymentOrderID != 77 ||
		credited[0].CreditAmount.Decimal.String() != "33.25" || credited[0].CreditedAt == nil {
		t.Fatalf("a credited deposit must be final: %+v", credited)
	}

	// One forwarding transaction in flight per chain.
	sw := Sweep{
		Chain: ChainBSC, Address: byUser[100], Index: 1, TokenSymbol: "USDT", TokenContract: token,
		Amount: decimal.RequireFromString("5"), Hub: hub, Operator: Address{0x0f}, Nonce: 3, GasLimit: 500000,
		GasPrice: big.NewInt(55_000_000), TxHash: Hash{0x77}, RawTx: "0xf86b",
	}
	first, err := store.InsertSweep(ctx, sw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertSweep(ctx, sw); err == nil {
		t.Fatal("a second in-flight sweep on the same chain was accepted")
	}
	inflight, err := store.InflightSweep(ctx, ChainBSC)
	if err != nil || inflight == nil || inflight.ID != first || inflight.Nonce != 3 || inflight.GasPrice.Int64() != 55_000_000 || inflight.RawTx != "0xf86b" {
		t.Fatalf("in-flight sweep: %+v %v", inflight, err)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour), 10); len(cands) != 1 || cands[0].Pending.String() != "5" || cands[0].Index != credited[0].indexOf(got) {
		t.Fatalf("candidates: %+v", cands)
	}
	if err := store.FinishSweep(ctx, first, SweepFailed, sw.Amount, decimal.NullDecimal{}, "reverted"); err != nil {
		t.Fatal(err)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), 10); len(cands) != 1 || !cands[0].BackingOff {
		t.Fatalf("an address whose sweep just failed must back off: %+v", cands)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(time.Hour), time.Now().Add(-time.Hour), 10); len(cands) != 1 || cands[0].BackingOff {
		t.Fatalf("after the back-off the address is a candidate again: %+v", cands)
	}
	// A refused broadcast has its own, shorter back-off.
	refused, err := store.InsertSweep(ctx, sw)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSweep(ctx, refused, SweepFailed, sw.Amount, decimal.NullDecimal{}, sweepRefusedNote+"nonce too low"); err != nil {
		t.Fatal(err)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(time.Hour), time.Now().Add(-time.Hour), 10); len(cands) != 1 || !cands[0].BackingOff {
		t.Fatalf("a refused broadcast must back off: %+v", cands)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(time.Hour), time.Now().Add(time.Hour), 10); len(cands) != 1 || cands[0].BackingOff {
		t.Fatalf("after the short back-off: %+v", cands)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub2, time.Now().Add(time.Hour), time.Now().Add(time.Hour), 10); len(cands) != 0 {
		t.Fatalf("addresses of another hub cannot be swept through this one: %+v", cands)
	}
	second, err := store.InsertSweep(ctx, sw)
	if err != nil {
		t.Fatalf("after the first one finished: %v", err)
	}
	fee := decimal.NullDecimal{Decimal: decimal.RequireFromString("0.0000238"), Valid: true}
	if err := store.FinishSweep(ctx, second, SweepConfirmed, sw.Amount, fee, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDepositsSwept(ctx, ChainBSC, byUser[100], token, 103, second); err != nil {
		t.Fatal(err)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(time.Hour), time.Now().Add(time.Hour), 10); len(cands) != 1 {
		t.Fatal("a deposit in the sweep's own block may have come after it")
	}
	if err := store.MarkDepositsSwept(ctx, ChainBSC, byUser[100], token, 104, second); err != nil {
		t.Fatal(err)
	}
	if cands, _ := store.SweepCandidates(ctx, ChainBSC, hub, time.Now().Add(time.Hour), time.Now().Add(time.Hour), 10); len(cands) != 0 {
		t.Fatalf("still a candidate after being forwarded: %+v", cands)
	}
	if n, err := store.CountSweepsSince(ctx, ChainBSC, time.Now().Add(-time.Hour)); err != nil || n != 3 {
		t.Fatalf("CountSweepsSince: %d %v", n, err)
	}

	// Chain state.
	if state, err := store.ChainState(ctx, ChainBSC); err != nil || state != nil {
		t.Fatalf("state before the first scan: %+v %v", state, err)
	}
	if err := store.SaveHubStatus(ctx, ChainBSC, `{"verified":true}`, decimal.NullDecimal{Decimal: decimal.RequireFromString("0.0123"), Valid: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveScanProgress(ctx, ChainBSC, 1000, 1010); err != nil {
		t.Fatal(err)
	}
	state, err := store.ChainState(ctx, ChainBSC)
	if err != nil || state.Cursor != 1000 || state.Head != 1010 || state.RescanTo != 0 ||
		!parseHubStatus(state.HubStatus).Verified || state.OperatorBalance.Decimal.String() != "0.0123" {
		t.Fatalf("state: %+v %v", state, err)
	}

	// The second look has its own position and moves only from where the
	// caller found it.
	for _, m := range []struct{ from, to, want uint64 }{{0, 800, 800}, {700, 900, 800}, {800, 950, 950}} {
		if err := store.SaveSecondLook(ctx, ChainBSC, m.from, m.to); err != nil {
			t.Fatal(err)
		}
		if st, err := store.ChainState(ctx, ChainBSC); err != nil || st.Second != m.want || st.Cursor != 1000 {
			t.Fatalf("second look %d -> %d: %+v %v", m.from, m.to, st, err)
		}
	}

	// A rescan has its own range and leaves the cursor alone.
	rescan := func() (uint64, uint64) {
		t.Helper()
		st, err := store.ChainState(ctx, ChainBSC)
		if err != nil || st.Cursor != 1000 {
			t.Fatalf("state: %+v %v (a rescan must not touch the cursor)", st, err)
		}
		return st.RescanFrom, st.RescanTo
	}
	if err := store.RequestRescan(ctx, ChainBSC, 400, 1000); err != nil {
		t.Fatal(err)
	}
	if from, to := rescan(); from != 400 || to != 1000 {
		t.Fatalf("rescan range %d..%d", from, to)
	}
	if moved, err := store.AdvanceRescan(ctx, ChainBSC, 400, 700); err != nil || !moved {
		t.Fatalf("advance: %v %v", moved, err)
	}
	// A second request while one is running widens the range to cover both.
	if err := store.RequestRescan(ctx, ChainBSC, 600, 1200); err != nil {
		t.Fatal(err)
	}
	if from, to := rescan(); from != 600 || to != 1200 {
		t.Fatalf("merged range %d..%d", from, to)
	}
	if err := store.RequestRescan(ctx, ChainBSC, 100, 300); err != nil {
		t.Fatal(err)
	}
	if from, to := rescan(); from != 100 || to != 1200 {
		t.Fatalf("merged range %d..%d", from, to)
	}
	// The pass that was working on block 600 finds the range changed under it.
	if moved, err := store.AdvanceRescan(ctx, ChainBSC, 600, 900); err != nil || moved {
		t.Fatalf("a stale advance went through: %v %v", moved, err)
	}
	// A scan pass saving its progress meanwhile does not undo the request.
	if err := store.SaveScanProgress(ctx, ChainBSC, 1000, 1020); err != nil {
		t.Fatal(err)
	}
	if from, to := rescan(); from != 100 || to != 1200 {
		t.Fatalf("range after a scan pass %d..%d", from, to)
	}
	// Only a higher head counts as movement: a node that has stopped syncing
	// is recognised by head_moved_at standing still.
	moved1, err := store.ChainState(ctx, ChainBSC)
	if err != nil || !moved1.HeadMovedAt.After(state.HeadMovedAt) {
		t.Fatalf("head_moved_at must follow a rising head: %v then %v, %v", state.HeadMovedAt, moved1.HeadMovedAt, err)
	}
	if err := store.SaveScanProgress(ctx, ChainBSC, 1000, 1020); err != nil {
		t.Fatal(err)
	}
	if again, err := store.ChainState(ctx, ChainBSC); err != nil || !again.HeadMovedAt.Equal(moved1.HeadMovedAt) || !again.UpdatedAt.After(moved1.UpdatedAt) {
		t.Fatalf("head_moved_at must stay with an unchanged head: %+v %v", again, err)
	}
	if moved, err := store.AdvanceRescan(ctx, ChainBSC, 100, 1201); err != nil || !moved {
		t.Fatalf("final advance: %v %v", moved, err)
	}
	if from, to := rescan(); from != 0 || to != 0 {
		t.Fatalf("range after the last block %d..%d", from, to)
	}
	if err := store.RequestRescan(ctx, ChainBSC, 10, 20); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearRescan(ctx, ChainBSC); err != nil {
		t.Fatal(err)
	}
	if from, to := rescan(); from != 0 || to != 0 {
		t.Fatalf("range after cancelling %d..%d", from, to)
	}
	// Dust is closed in one statement; a transaction credited in one block is
	// recognised when it turns up in another.
	large := Deposit{
		Chain: ChainBSC, TxHash: Keccak256([]byte("big")), LogIndex: 1, BlockNumber: 5000, BlockHash: Keccak256([]byte("block a")),
		TokenSymbol: "USDT", TokenContract: mustAddr(t, "0x55d398326f99059fF775485246999027B3197955"),
		From: mustAddr(t, "0x00000000000000000000000000000000000000f1"), To: mustAddr(t, "0x00000000000000000000000000000000000000f2"),
		UserID: 70, AmountRaw: big10(18), Amount: decimal.NewFromInt(1),
	}
	small := large
	small.TxHash, small.AmountRaw, small.Amount = Keccak256([]byte("small")), big10(14), decimal.RequireFromString("0.0001")
	later = small
	later.TxHash, later.BlockNumber = Keccak256([]byte("small and recent")), 5001
	for _, d := range []Deposit{large, small, later} {
		if _, err := store.UpsertDeposit(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.CloseBelowMinimum(ctx, ChainBSC, decimal.NewFromInt(1), 5000, "too small"); err != nil || n != 1 {
		t.Fatalf("CloseBelowMinimum closed %d rows, %v", n, err)
	}
	open, err := depositsByStatus(ctx, store, StatusConfirming, 100)
	if err != nil {
		t.Fatal(err)
	}
	var largeRow Deposit
	stillOpen := map[Hash]bool{}
	for _, d := range open {
		stillOpen[d.TxHash] = true
		if d.TxHash == large.TxHash {
			largeRow = d
		}
	}
	if !stillOpen[large.TxHash] || stillOpen[small.TxHash] || !stillOpen[later.TxHash] {
		t.Fatalf("wrong rows closed: %v", stillOpen)
	}
	otherBlock := Keccak256([]byte("block b"))
	if paid, err := store.CreditedInAnotherBlock(ctx, ChainBSC, large.TxHash, otherBlock); err != nil || paid {
		t.Fatalf("not credited yet: %v %v", paid, err)
	}
	if err := store.MarkDepositCredited(ctx, largeRow, 9001, decimal.RequireFromString("6.65"), decimal.RequireFromString("6.65")); err != nil {
		t.Fatal(err)
	}
	if paid, err := store.CreditedInAnotherBlock(ctx, ChainBSC, large.TxHash, otherBlock); err != nil || !paid {
		t.Fatalf("credited in another block: %v %v", paid, err)
	}
	if paid, err := store.CreditedInAnotherBlock(ctx, ChainBSC, large.TxHash, large.BlockHash); err != nil || paid {
		t.Fatalf("a second transfer of the same transaction is not a duplicate: %v %v", paid, err)
	}

	if n, err := store.CountAddressesSince(ctx, time.Now().Add(-time.Hour)); err != nil || n < 1 {
		t.Fatalf("CountAddressesSince: %d %v", n, err)
	}
	if n, err := store.CountAddressesSince(ctx, time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("CountAddressesSince in the future: %d %v", n, err)
	}
}

// indexOf finds the derivation index of the deposit's address among rows.
func (d Deposit) indexOf(rows []*AddressRow) uint64 {
	for _, r := range rows {
		if r != nil && r.Address == d.To {
			return r.Index
		}
	}
	return 0
}

func big10(exp int64) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(exp), nil)
}

func depositsByStatus(ctx context.Context, s *PGStore, status string, limit int) ([]Deposit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+depositColumns+` FROM crypto_deposits d WHERE d.status = $1 ORDER BY d.id LIMIT $2`, status, limit)
	if err != nil {
		return nil, err
	}
	return collectDeposits(rows)
}
