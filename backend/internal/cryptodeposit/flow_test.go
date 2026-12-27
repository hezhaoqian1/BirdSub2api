package cryptodeposit

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// --- test doubles -----------------------------------------------------------

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) GetValue(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key], nil
}

func (s *memSettings) Set(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = value
	return nil
}

// fakeOrders is the host's order book: idempotent on OutTradeNo, like the
// real adapter.
type fakeOrders struct {
	mu       sync.Mutex
	nextID   int64
	orders   map[string]CreditResult
	requests []CreditRequest
	balance  map[int64]decimal.Decimal
	failures int
}

func (o *fakeOrders) CreditDeposit(_ context.Context, req CreditRequest) (CreditResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failures > 0 {
		o.failures--
		return CreditResult{}, errors.New("database is restarting")
	}
	if existing, ok := o.orders[req.OutTradeNo]; ok {
		return existing, nil
	}
	o.nextID++
	res := CreditResult{OrderID: o.nextID, CreditAmount: req.CreditAmount}
	o.orders[req.OutTradeNo] = res
	o.requests = append(o.requests, req)
	o.balance[req.UserID] = o.balance[req.UserID].Add(req.CreditAmount)
	return res, nil
}

func (o *fakeOrders) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.requests)
}

func (o *fakeOrders) balanceOf(userID int64) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.balance[userID].StringFixed(2)
}

// fakeAlerter delivers each dedupe key once, like the alert outbox.
type fakeAlerter struct {
	mu     sync.Mutex
	alerts []Alert
	seen   map[string]bool
}

func (a *fakeAlerter) Alert(_ context.Context, alert Alert) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen[alert.DedupeKey] {
		return
	}
	a.seen[alert.DedupeKey] = true
	a.alerts = append(a.alerts, alert)
}

func (a *fakeAlerter) find(keyPart string) *Alert {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.alerts {
		if strings.Contains(a.alerts[i].DedupeKey, keyPart) {
			return &a.alerts[i]
		}
	}
	return nil
}

// --- harness ----------------------------------------------------------------

type harness struct {
	t        *testing.T
	clock    *fakeClock
	chain    *fakeChain
	a, b     *fakeNode
	store    *memStore // nil when the harness runs on another Store
	settings *memSettings
	orders   *fakeOrders
	alerts   *fakeAlerter
	svc      *Service
	pins     *Pins
	usdt     Token
	payer    Address
}

type harnessOption func(*Config, *fakeChain, *Pins)

func withConfig(f func(*Config)) harnessOption {
	return func(c *Config, _ *fakeChain, _ *Pins) { f(c) }
}

func withChain(f func(*fakeChain)) harnessOption {
	return func(_ *Config, c *fakeChain, _ *Pins) { f(c) }
}

func withPins(f func(*Pins)) harnessOption {
	return func(_ *Config, _ *fakeChain, p *Pins) { f(p) }
}

const testConfirmations = 5

func newHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()
	return newHarnessOn(t, nil, time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC), opts...)
}

// newHarnessOn runs the engine on the given store (the in-memory one when
// nil) with the clock starting at `start`.
func newHarnessOn(t *testing.T, store Store, start time.Time, opts ...harnessOption) *harness {
	t.Helper()
	v := loadCreate2Vectors(t)
	pins := &Pins{
		Hub: mustAddr(t, v.Hub), Treasury: mustAddr(t, v.Treasury), InitCodeHash: mustHash(t, v.InitCodeHash),
		Operator: testOperatorKey(t, "birdapi flow test operator"),
	}
	chain := newFakeChain(pins.Hub, pins.Treasury, mustAddr(t, v.Owner), pins.InitCodeHash)
	bsc, _ := LookupChain(ChainBSC)
	usdt, _ := bsc.Token("USDT")
	chain.operators[pins.Operator.Address()] = true
	chain.allowed[usdt.Contract] = true
	chain.native[pins.Operator.Address()] = big.NewInt(10_000_000_000_000_000) // 0.01 BNB

	cfg := DefaultConfig()
	cfg.Enabled = true
	for _, opt := range opts {
		opt(&cfg, chain, pins)
	}
	h := &harness{
		t: t, chain: chain, a: newFakeNode(t, chain), b: newFakeNode(t, chain), pins: pins, usdt: usdt,
		clock:    &fakeClock{t: start},
		settings: &memSettings{m: map[string]string{}},
		orders:   &fakeOrders{orders: map[string]CreditResult{}, balance: map[int64]decimal.Decimal{}},
		alerts:   &fakeAlerter{seen: map[string]bool{}},
		payer:    mustAddr(t, "0x00000000000000000000000000000000000fa7e2"),
	}
	cc := cfg.Chains[ChainBSC]
	cc.RPC, cc.Confirmations = []string{h.a.url(), h.b.url()}, testConfirmations
	cfg.Chains[ChainBSC] = cc
	raw, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	h.settings.m[SettingKeyConfig] = raw
	if store == nil {
		h.store = newMemStore(h.clock.Now)
		store = h.store
	}
	h.svc = New(Options{
		Store: store, Settings: h.settings, Alerter: h.alerts, Orders: h.orders, Pins: pins,
		Now: h.clock.Now, AllowPrivateRPC: true,
	})
	h.tick() // first pass: hub self-check, scan cursor placed at the head
	return h
}

func (h *harness) ctx() context.Context { return context.Background() }

// tick runs one background pass, as the loop does.
func (h *harness) tick() {
	h.t.Helper()
	cfg, err := h.svc.config(h.ctx())
	if err != nil {
		h.t.Fatalf("config: %v", err)
	}
	h.svc.RunOnce(h.ctx(), cfg)
}

// later moves the clock and runs a pass.
func (h *harness) later(d time.Duration) {
	h.t.Helper()
	h.clock.Advance(d)
	h.tick()
}

func (h *harness) address(userID int64) Address {
	h.t.Helper()
	raw, err := h.svc.EnsureAddress(h.ctx(), userID)
	if err != nil {
		h.t.Fatalf("EnsureAddress(%d): %v", userID, err)
	}
	return mustAddr(h.t, raw)
}

func tokens(t *testing.T, amount string) *big.Int {
	t.Helper()
	d, err := decimal.NewFromString(amount)
	if err != nil {
		t.Fatal(err)
	}
	return d.Shift(18).BigInt()
}

func (h *harness) pay(to Address, amount string) Hash {
	h.t.Helper()
	return h.chain.deposit(h.usdt.Contract, h.payer, to, tokens(h.t, amount))
}

// confirm mines enough blocks for the latest deposit and runs a pass.
func (h *harness) confirm() {
	h.t.Helper()
	h.chain.mine(testConfirmations)
	h.tick()
}

func (h *harness) onlyDeposit() Deposit {
	h.t.Helper()
	all := h.store.allDeposits()
	if len(all) != 1 {
		h.t.Fatalf("want exactly 1 deposit row, got %d", len(all))
	}
	return all[0]
}

func (h *harness) treasuryBalance() string {
	return decimal.NewFromBigInt(h.chain.tokenBalance(h.usdt.Contract, h.pins.Treasury), -18).String()
}

func (h *harness) broadcasts() int {
	h.chain.mu.Lock()
	defer h.chain.mu.Unlock()
	return len(h.chain.broadcast)
}

func (h *harness) updateConfig(f func(*Config)) {
	h.t.Helper()
	cfg, err := h.svc.config(h.ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	f(&cfg)
	if _, err := h.svc.UpdateConfig(h.ctx(), cfg); err != nil {
		h.t.Fatalf("UpdateConfig: %v", err)
	}
}

// --- crediting --------------------------------------------------------------

func TestDepositIsCreditedOnceAfterConfirmations(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	if again := h.address(7); again != addr {
		t.Fatalf("a user must keep one address: %s then %s", addr.Hex(), again.Hex())
	}
	if other := h.address(8); other == addr {
		t.Fatal("two users got the same address")
	}
	tx := h.pay(addr, "10")

	h.tick()
	d := h.onlyDeposit()
	if d.Status != StatusConfirming || d.UserID != 7 || d.TxHash != tx || d.Amount.String() != "10" {
		t.Fatalf("after first sight: %+v", d)
	}
	if h.orders.count() != 0 {
		t.Fatal("credited before any confirmation")
	}
	views, err := h.svc.Deposits(h.ctx(), 7, 20)
	if err != nil || len(views) != 1 || views[0].Confirmations != 1 || views[0].Required != testConfirmations {
		t.Fatalf("progress view: %+v, %v", views, err)
	}

	h.chain.mine(testConfirmations - 2) // one short
	h.tick()
	if h.orders.count() != 0 {
		t.Fatal("credited one confirmation early")
	}

	h.chain.mine(1)
	h.tick()
	if got := h.orders.balanceOf(7); got != "66.50" {
		t.Fatalf("10 USDT at 6.65 must credit 66.50, got %s", got)
	}
	d = h.onlyDeposit()
	if d.Status != StatusCredited || d.PaymentOrderID == nil || d.CreditAmount.Decimal.StringFixed(2) != "66.50" || d.CreditRate.Decimal.String() != "6.65" {
		t.Fatalf("after credit: %+v", d)
	}
	req := h.orders.requests[0]
	if req.OutTradeNo != depositIdentity(ChainBSC, tx, 3) || req.PaidAmount.String() != "10" ||
		req.TxHash != tx.Hex() || req.Snapshot["currency"] != "USD" || req.Snapshot["token"] != "USDT" {
		t.Fatalf("credit request: %+v", req)
	}
	if len(req.OutTradeNo) > 64 {
		t.Fatalf("order number too long for the schema: %q", req.OutTradeNo)
	}

	for range 5 { // more passes, more blocks: still exactly one credit
		h.chain.mine(3)
		h.tick()
	}
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("credited %d times, balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
	views, _ = h.svc.Deposits(h.ctx(), 7, 20)
	if views[0].Status != StatusCredited || views[0].CreditAmount != "66.50" || views[0].Confirmations != testConfirmations {
		t.Fatalf("credited view: %+v", views[0])
	}
}

func TestSeveralDepositsToOneAddressAreAllCredited(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.pay(addr, "3.5")
	h.pay(addr, "100.123456")
	h.confirm()
	// 66.50 + 23.28 (23.275 rounds half up) + 665.82 (665.8209824)
	if got := h.orders.balanceOf(7); got != "755.60" {
		t.Fatalf("balance %s", got)
	}
	if h.orders.count() != 3 {
		t.Fatalf("orders %d", h.orders.count())
	}
}

func TestBelowMinimumIsNotCredited(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "0.99")
	h.confirm()
	if d := h.onlyDeposit(); d.Status != StatusBelowMin {
		t.Fatalf("status %s", d.Status)
	}
	if h.orders.count() != 0 {
		t.Fatal("a deposit below the minimum was credited")
	}
	h.later(time.Minute)
	if h.broadcasts() != 0 {
		t.Fatal("dust below the sweep minimum must not cost gas")
	}
}

func TestOneLyingNodeCannotCredit(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	// Node A invents a million-token transfer; node B has never heard of it.
	forged := h.a.forge(h.usdt.Contract, h.payer, addr, tokens(t, "1000000"))
	h.tick()
	if d := h.onlyDeposit(); d.TxHash != forged || d.Status != StatusConfirming {
		t.Fatalf("the forged log should be recorded and wait: %+v", d)
	}
	for range 10 {
		h.chain.mine(20)
		h.later(3 * time.Minute)
	}
	if h.orders.count() != 0 {
		t.Fatal("a transfer only one node vouches for was credited")
	}
	if d := h.onlyDeposit(); d.Status == StatusCredited {
		t.Fatalf("status %s", d.Status)
	}
	if h.alerts.find("stuck:") == nil {
		t.Fatal("an unconfirmable deposit must raise an alert")
	}
}

func TestBothNodesLyingAboutDifferentThingsCannotCredit(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	// Each node forges its own transfer. Neither is confirmed by the other.
	h.a.forge(h.usdt.Contract, h.payer, addr, tokens(t, "500"))
	h.b.forge(h.usdt.Contract, h.payer, addr, tokens(t, "500"))
	for range 6 {
		h.chain.mine(20)
		h.later(time.Minute)
	}
	if h.orders.count() != 0 {
		t.Fatal("credited a forged transfer")
	}
}

func TestNodeOnAnotherChainIsNotAWitness(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.tick() // seen while both nodes were fine
	// B turns out to be a testnet node; what it proved earlier has run out.
	h.b.set(func(n *fakeNode) { n.chainID = 97 })
	h.clock.Advance(chainIDRecheck + time.Minute)
	h.confirm()
	h.later(time.Minute)
	if h.orders.count() != 0 {
		t.Fatal("a node serving another chain counted as a second witness")
	}
	h.b.set(func(n *fakeNode) { n.chainID = 0 })
	h.later(11 * time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after the node was fixed", h.orders.balanceOf(7))
	}
}

// A URL for another network in the node list answers everything plausibly,
// and such networks often have higher block numbers. Nothing it says may
// move the scanner.
func TestNodeOnAnotherChainCannotMoveTheScanner(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.clock.Advance(chainIDRecheck + time.Minute)
	h.a.set(func(n *fakeNode) { n.chainID = 204; n.ahead = 50_000 })
	before, _ := h.store.ChainState(h.ctx(), ChainBSC)
	asked := h.a.count("eth_getLogs") + h.a.count("eth_getTransactionReceipt") + h.a.count("eth_blockNumber")
	h.pay(addr, "10")
	h.confirm()
	h.later(time.Minute)
	after, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if after.Cursor != before.Cursor {
		t.Fatalf("cursor moved from %d to %d on the word of a node of another chain", before.Cursor, after.Cursor)
	}
	if now := h.a.count("eth_getLogs") + h.a.count("eth_getTransactionReceipt") + h.a.count("eth_blockNumber"); now != asked {
		t.Fatalf("the foreign node was still asked about blocks and deposits (%d calls)", now-asked)
	}
	bsc, _ := LookupChain(ChainBSC)
	cfg, _ := h.svc.config(h.ctx())
	found := false
	for _, ep := range h.svc.pool(bsc, cfg.Chains[ChainBSC].RPC).Health() {
		found = found || strings.Contains(ep.LastError, "chain 204")
	}
	if !found {
		t.Fatal("the node's health record should say it is on the wrong network")
	}
	h.a.set(func(n *fakeNode) { n.chainID = 0; n.ahead = 0 })
	h.later(3 * time.Minute)
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s once the node list was right again", h.orders.balanceOf(7))
	}
}

// One node on the right network that reports blocks which do not exist yet
// must not carry the scanner past them: a deposit mined there later would
// never be looked at.
func TestOneNodeAheadOfTheChainCannotMoveTheScannerPastRealBlocks(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.a.set(func(n *fakeNode) { n.ahead = 5000 })
	for range 3 {
		h.later(5 * time.Second)
	}
	state, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if state.Cursor > h.chain.head {
		t.Fatalf("cursor %d is past the real head %d", state.Cursor, h.chain.head)
	}
	// The deposit lands in a block the lying node claimed to have long ago.
	h.pay(addr, "10")
	h.confirm()
	h.a.set(func(n *fakeNode) { n.ahead = 0 })
	h.later(time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s: the deposit fell into blocks the scanner had skipped", h.orders.balanceOf(7))
	}
}

func TestSecondNodeOutageDelaysCreditAndRaisesAlert(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.tick() // seen
	h.b.set(func(n *fakeNode) { n.down = true })
	h.confirm()
	h.later(16 * time.Minute)
	if h.orders.count() != 0 {
		t.Fatal("credited on one node's word")
	}
	alert := h.alerts.find("stuck:")
	if alert == nil || !alert.Critical {
		t.Fatalf("want a critical alert, got %+v", alert)
	}
	h.b.set(func(n *fakeNode) { n.down = false })
	h.later(3 * time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after recovery", h.orders.balanceOf(7))
	}
}

// With a single provider left, nothing is read as "scanned": the cursor
// waits, the outage is reported, and the deposit is found when a second
// provider is back.
func TestOneProviderAloneDoesNotMoveTheScanner(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	before, _ := h.store.ChainState(h.ctx(), ChainBSC)
	h.b.set(func(n *fakeNode) { n.down = true })
	h.pay(addr, "10")
	h.confirm()
	h.later(11 * time.Minute)
	after, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if after.Cursor != before.Cursor || len(h.store.allDeposits()) != 0 {
		t.Fatalf("scanned on one provider's word: cursor %d -> %d, deposits %d", before.Cursor, after.Cursor, len(h.store.allDeposits()))
	}
	alert := h.alerts.find("scan_outage:")
	if alert == nil || !alert.Critical || !strings.Contains(strings.Join(alert.Lines, " "), "只有一家节点") {
		t.Fatalf("want the outage reported with its reason, got %+v", alert)
	}
	h.b.set(func(n *fakeNode) { n.down = false })
	h.later(3 * time.Minute)
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after the second provider came back", h.orders.balanceOf(7))
	}
}

func TestNodeThatHasNotSeenEnoughBlocksIsNotAWitnessYet(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.chain.mine(testConfirmations)
	// B knows the transaction but its head is 3 blocks behind: from where it
	// stands the deposit has too few confirmations.
	h.b.set(func(n *fakeNode) { n.lag = 3 })
	h.tick()
	if h.orders.count() != 0 {
		t.Fatal("counted a node that does not yet see enough confirmations")
	}
	h.chain.mine(3)
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

func TestReorgedDepositIsCreditedOnceInItsNewBlock(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	tx := h.pay(addr, "10")
	h.tick()
	first := h.onlyDeposit()

	// The block is replaced; the same transaction lands two blocks later.
	h.chain.reorg(first.BlockNumber)
	h.chain.mine(2)
	h.chain.redeposit(tx, h.usdt.Contract, h.payer, addr, tokens(t, "10"))
	h.tick()
	moved := h.onlyDeposit()
	if moved.BlockNumber == first.BlockNumber || moved.BlockHash == first.BlockHash || moved.Status != StatusConfirming {
		t.Fatalf("row did not follow the transaction to its new block: %+v", moved)
	}
	h.confirm()
	h.confirm()
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("orders %d balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
}

func TestDepositThatVanishesIsDroppedAndComesBackIfMinedAgain(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	tx := h.pay(addr, "10")
	h.tick()
	h.chain.reorg(h.onlyDeposit().BlockNumber) // gone, not re-mined
	h.chain.mine(testConfirmations + 5)
	h.tick()
	if h.orders.count() != 0 {
		t.Fatal("credited a transaction that is no longer on the chain")
	}
	if d := h.onlyDeposit(); d.Status != StatusConfirming {
		t.Fatalf("must wait before giving up, status %s", d.Status)
	}
	h.later(21 * time.Minute)
	if d := h.onlyDeposit(); d.Status != StatusDropped {
		t.Fatalf("status %s", d.Status)
	}
	if h.alerts.find("dropped:") == nil {
		t.Fatal("dropping a deposit must be reported")
	}
	if h.orders.count() != 0 {
		t.Fatal("credited a dropped deposit")
	}

	// The sender's wallet re-broadcasts and it is mined after all.
	h.chain.redeposit(tx, h.usdt.Contract, h.payer, addr, tokens(t, "10"))
	h.tick()
	h.confirm()
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("orders %d balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
}

func TestCreditFailureIsRetriedWithoutDoubleCredit(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.orders.failures = 3
	h.confirm()
	if d := h.onlyDeposit(); d.Status != StatusConfirming || d.FailCount != 1 {
		t.Fatalf("after a failed credit: %+v", d)
	}
	h.tick()
	h.tick()
	h.tick() // third failure was reported; this pass succeeds
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("orders %d balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
	if alert := h.alerts.find("credit_failed:"); alert == nil || !alert.Critical {
		t.Fatalf("repeated credit failures must page someone: %+v", alert)
	}
}

func TestOrderFromAnEarlierAttemptKeepsItsAmount(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	tx := h.pay(addr, "10")
	// An earlier attempt created the order at 6.65 and then crashed before
	// closing the deposit row. Meanwhile the admin changed the rate.
	if _, err := h.orders.CreditDeposit(h.ctx(), CreditRequest{
		UserID: 7, OutTradeNo: depositIdentity(ChainBSC, tx, 3),
		CreditAmount: decimal.RequireFromString("66.5"), PaidAmount: decimal.RequireFromString("10"),
	}); err != nil {
		t.Fatal(err)
	}
	h.updateConfig(func(c *Config) { c.CreditRate = "7" })
	h.confirm()
	d := h.onlyDeposit()
	if d.Status != StatusCredited || d.CreditAmount.Decimal.StringFixed(2) != "66.50" || d.CreditRate.Decimal.String() != "6.65" {
		t.Fatalf("the row must record what was really credited: %+v", d)
	}
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("orders %d balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
}

func TestRateChangeAppliesToLaterDeposits(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.confirm()
	h.updateConfig(func(c *Config) { c.CreditRate = "7.2" })
	h.pay(addr, "10")
	h.confirm()
	if got := h.orders.balanceOf(7); got != "138.50" {
		t.Fatalf("66.50 + 72.00 expected, got %s", got)
	}
}

func TestTransferOfAnotherTokenIsIgnored(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	bsc, _ := LookupChain(ChainBSC)
	usdc, _ := bsc.Token("USDC") // known, but not enabled by default
	h.chain.deposit(usdc.Contract, h.payer, addr, tokens(t, "50"))
	fake := mustAddr(t, "0x00000000000000000000000000000000deadbeef") // a look-alike "USDT"
	h.chain.deposit(fake, h.payer, addr, tokens(t, "50"))
	h.confirm()
	if n := len(h.store.allDeposits()); n != 0 {
		t.Fatalf("recorded %d deposits of tokens that are not enabled", n)
	}
	if res, err := h.svc.AdminLookupTx(h.ctx(), h.chain.deposit(fake, h.payer, addr, tokens(t, "50")).Hex()); err != nil || res.Status != LookupNoTransfer {
		t.Fatalf("a look-alike token must not be recorded by a manual lookup either: %+v %v", res, err)
	}
}

func TestSwitchedOffStillCreditsAddressesAlreadyIssued(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.updateConfig(func(c *Config) { c.Enabled = false })

	info, err := h.svc.Info(h.ctx(), 7)
	if err != nil || info.Available || info.Reason != ReasonDisabled || info.Address != "" {
		t.Fatalf("info while off: %+v %v", info, err)
	}
	if _, err := h.svc.EnsureAddress(h.ctx(), 9); !errors.Is(err, ErrDisabled) {
		t.Fatalf("want ErrDisabled, got %v", err)
	}
	// Someone still sends money to the address they saved yesterday.
	h.pay(addr, "10")
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("money sent to an issued address must still be credited, balance %s", h.orders.balanceOf(7))
	}
}

// --- hub verification -------------------------------------------------------

func TestInfoShowsNetworkAndAddress(t *testing.T) {
	h := newHarness(t)
	info, err := h.svc.Info(h.ctx(), 7)
	if err != nil || !info.Available || info.Address != "" || info.CreditRate != "6.65" || info.MinDeposit != "1" {
		t.Fatalf("info before an address exists: %+v %v", info, err)
	}
	if len(info.Networks) != 1 || info.Networks[0].Standard != "BEP20" || len(info.Networks[0].Tokens) != 1 ||
		info.Networks[0].Tokens[0].Symbol != "USDT" || info.Networks[0].Confirmations != testConfirmations {
		t.Fatalf("networks: %+v", info.Networks)
	}
	addr := h.address(7)
	info, _ = h.svc.Info(h.ctx(), 7)
	if info.Address != addr.Hex() {
		t.Fatalf("address %q, want %q", info.Address, addr.Hex())
	}
	// The address is exactly what the contract would compute for index 1.
	if want := DepositAddress(h.pins.Hub, h.pins.InitCodeHash, 1); addr != want {
		t.Fatalf("address %s, contract says %s", addr.Hex(), want.Hex())
	}
}

func TestHubThatDoesNotMatchThePinsDisablesDeposits(t *testing.T) {
	cases := map[string]func(*fakeChain){
		"another treasury":       func(c *fakeChain) { c.treasury = Address{0x99} },
		"another receiver code":  func(c *fakeChain) { c.initCodeHash = Hash{0x42} },
		"no contract at the hub": func(c *fakeChain) { c.hubDeployed = false },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, withChain(breakIt))
			info, err := h.svc.Info(h.ctx(), 7)
			if err != nil || info.Available || info.Reason != ReasonUnverified {
				t.Fatalf("info: %+v %v", info, err)
			}
			if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("want ErrUnavailable, got %v", err)
			}
			if alert := h.alerts.find("hub_mismatch:"); alert == nil || !alert.Critical {
				t.Fatalf("want a critical alert, got %+v", alert)
			}
		})
	}
}

func TestHubThatStopsMatchingLaterStopsSigning(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.confirm()
	// The next self-check finds a different treasury behind the hub address.
	h.chain.mu.Lock()
	h.chain.treasury = Address{0x99}
	h.chain.mu.Unlock()
	h.later(6 * time.Minute)
	h.later(time.Minute)
	if h.broadcasts() != 0 {
		t.Fatal("signed a sweep for a hub that failed verification")
	}
	if _, err := h.svc.EnsureAddress(h.ctx(), 8); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

func TestHubProblemIsRecheckedSoonSoAFixShowsUpQuickly(t *testing.T) {
	h := newHarness(t, withChain(func(c *fakeChain) { c.hubDeployed = false }))
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
	h.chain.mu.Lock()
	h.chain.hubDeployed = true
	h.chain.mu.Unlock()
	h.later(10 * time.Second)
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("re-checked on every pass: want ErrUnavailable, got %v", err)
	}
	h.later(hubRecheckInterval)
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); err != nil {
		t.Fatalf("a repaired hub must be picked up within %s, not %s: %v", hubRecheckInterval, hubCheckInterval, err)
	}
}

func TestChangingTheNodeListChecksTheHubAgainAtOnce(t *testing.T) {
	h := newHarness(t)
	h.tick()
	calls := func() int { return h.a.count("eth_getCode") + h.b.count("eth_getCode") }
	before := calls()
	h.later(10 * time.Second)
	if calls() != before {
		t.Fatal("the hub is checked on every pass")
	}
	h.updateConfig(func(c *Config) {
		cc := c.Chains[ChainBSC]
		cc.RPC = []string{cc.RPC[1], cc.RPC[0]}
		c.Chains[ChainBSC] = cc
	})
	h.later(configCacheTTL + time.Second)
	if calls() == before {
		t.Fatal("a new node list must trigger a hub check right away")
	}
}

func TestStaleSelfCheckStopsIssuingAddresses(t *testing.T) {
	h := newHarness(t)
	h.clock.Advance(hubFreshFor + time.Minute) // no pass ran for a long time
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
	h.tick()
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); err != nil {
		t.Fatalf("after a fresh check: %v", err)
	}
}

func TestNotConfiguredDoesNothing(t *testing.T) {
	store := newMemStore(time.Now)
	svc := New(Options{Store: store, Settings: &memSettings{m: map[string]string{}}, PinsErr: ErrNotConfigured})
	if svc.Configured() {
		t.Fatal("configured without pins")
	}
	svc.Start() // must not start a loop or touch the network
	svc.Stop()
	info, err := svc.Info(context.Background(), 1)
	if err != nil || info.Available || info.Reason != ReasonNotConfigured {
		t.Fatalf("info: %+v %v", info, err)
	}
	if _, err := svc.EnsureAddress(context.Background(), 1); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want ErrNotConfigured, got %v", err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := svc.UpdateConfig(context.Background(), cfg); err == nil {
		t.Fatal("switching on without pins must be refused")
	}
	st, err := svc.Status(context.Background())
	if err != nil || st.Configured {
		t.Fatalf("status: %+v %v", st, err)
	}
}

// --- scanning ---------------------------------------------------------------

func TestLaggingNodeDoesNotMakeTheScannerSkipBlocks(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	// A third provider, so that two remain when one falls behind.
	c := newFakeNode(t, h.chain)
	h.updateConfig(func(cfg *Config) {
		cc := cfg.Chains[ChainBSC]
		cc.RPC = append(cc.RPC, c.url())
		cfg.Chains[ChainBSC] = cc
	})
	h.tick()
	// A (asked first) falls 60 blocks behind and would answer eth_getLogs
	// with an incomplete list.
	h.a.set(func(n *fakeNode) { n.lag = 60 })
	asked := h.a.count("eth_getLogs")
	h.pay(addr, "10")
	h.chain.mine(30)
	h.tick()
	if len(h.store.allDeposits()) != 1 {
		t.Fatal("the deposit was missed while one node lagged")
	}
	if h.a.count("eth_getLogs") != asked {
		t.Fatal("asked the lagging node for logs")
	}
	state, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if state.Cursor != h.chain.head {
		t.Fatalf("cursor %d, head %d", state.Cursor, h.chain.head)
	}
	h.a.set(func(n *fakeNode) { n.lag = 0 })
	h.later(3 * time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

func TestAllNodesBehindTheCursorWaits(t *testing.T) {
	h := newHarness(t)
	before, _ := h.store.ChainState(h.ctx(), ChainBSC)
	h.a.set(func(n *fakeNode) { n.lag = 100 })
	h.b.set(func(n *fakeNode) { n.lag = 100 })
	h.tick()
	after, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if after.Cursor != before.Cursor {
		t.Fatalf("cursor moved from %d to %d on a stale view", before.Cursor, after.Cursor)
	}
}

func TestScannerCatchesUpAfterDowntime(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.pay(addr, "10")
	h.chain.mine(9000) // the service was down for over an hour
	h.a.set(func(n *fakeNode) { n.maxRange = 25 })
	for range 4 {
		h.tick()
	}
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after catching up", h.orders.balanceOf(7))
	}
	h.a.mu.Lock()
	defer h.a.mu.Unlock()
	accepted := 0
	for _, span := range h.a.logSpans {
		if span <= 25 {
			accepted++
		}
	}
	if accepted == 0 {
		t.Fatal("never fitted the node's 25-block limit")
	}
}

func TestNodeOutageRaisesAlertAndRecovers(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.a.set(func(n *fakeNode) { n.down = true })
	h.b.set(func(n *fakeNode) { n.down = true })
	h.pay(addr, "10")
	h.tick()
	h.later(11 * time.Minute)
	if alert := h.alerts.find("scan_outage:"); alert == nil || !alert.Critical {
		t.Fatalf("want a critical outage alert, got %+v", alert)
	}
	h.a.set(func(n *fakeNode) { n.down = false })
	h.b.set(func(n *fakeNode) { n.down = false })
	h.chain.mine(testConfirmations)
	h.later(3 * time.Minute)
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("the deposit made during the outage was lost, balance %s", h.orders.balanceOf(7))
	}
}

func TestRescanFindsADepositTheScannerPassed(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.pay(addr, "10")
	h.chain.mine(500)
	// Pretend the scanner went past the block without seeing the transfer,
	// and so did the second look.
	if err := h.store.SaveScanProgress(h.ctx(), ChainBSC, h.chain.head, h.chain.head); err != nil {
		t.Fatal(err)
	}
	st, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if err := h.store.SaveSecondLook(h.ctx(), ChainBSC, st.Second, h.chain.head); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if len(h.store.allDeposits()) != 0 {
		t.Fatal("test setup: the deposit should have been passed")
	}
	target, err := h.svc.Rescan(h.ctx(), ChainBSC, 1000)
	if err != nil || target == 0 {
		t.Fatalf("Rescan: %d %v", target, err)
	}
	h.tick()
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after rescan", h.orders.balanceOf(7))
	}
	if _, err := h.svc.Rescan(h.ctx(), ChainBSC, maxRescanBlocks+1); err == nil {
		t.Fatal("an unbounded rescan must be refused")
	}
	if _, err := h.svc.Rescan(h.ctx(), "tron", 10); !errors.Is(err, ErrUnknownChain) {
		t.Fatalf("want ErrUnknownChain, got %v", err)
	}
}

// A rescan is a queue of its own: the cursor stays where it is, so a deposit
// made while an old range is being re-read shows up as fast as ever.
func TestRescanDoesNotHoldUpNewDeposits(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.chain.mine(5000)
	h.tick()
	before, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if before.Cursor != h.chain.head {
		t.Fatalf("test setup: cursor %d, head %d", before.Cursor, h.chain.head)
	}
	from, err := h.svc.Rescan(h.ctx(), ChainBSC, 5000)
	if err != nil || from != before.Cursor-5000 {
		t.Fatalf("Rescan: %d %v", from, err)
	}
	queued, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if queued.Cursor != before.Cursor || queued.RescanFrom != from || queued.RescanTo != before.Cursor {
		t.Fatalf("a rescan must leave the cursor alone: %+v", queued)
	}

	h.pay(addr, "10")
	h.tick()
	if len(h.store.allDeposits()) != 1 {
		t.Fatal("a new deposit had to wait for the rescan")
	}
	st, err := h.svc.Status(h.ctx())
	if err != nil {
		t.Fatal(err)
	}
	var remaining uint64
	for _, c := range st.Chains {
		if c.Chain == ChainBSC {
			remaining = c.RescanRemaining
		}
	}
	if remaining == 0 || remaining >= 5001 {
		t.Fatalf("the admin page should show the rescan under way, remaining %d", remaining)
	}
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s while the rescan is running", h.orders.balanceOf(7))
	}
	for range 3 {
		h.tick()
	}
	done, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if done.RescanTo != 0 || done.RescanFrom != 0 || done.Cursor != h.chain.head {
		t.Fatalf("after the rescan: %+v (head %d)", done, h.chain.head)
	}
	if h.orders.count() != 1 {
		t.Fatalf("the rescan credited again: %d orders", h.orders.count())
	}
}

func TestRescanCanBeCancelled(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	h.tick()
	h.chain.mine(5000)
	h.tick()
	if _, err := h.svc.Rescan(h.ctx(), ChainBSC, 5000); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.CancelRescan(h.ctx(), ChainBSC); err != nil {
		t.Fatal(err)
	}
	if state, _ := h.store.ChainState(h.ctx(), ChainBSC); state.RescanTo != 0 || state.RescanFrom != 0 {
		t.Fatalf("still queued: %+v", state)
	}
	if err := h.svc.CancelRescan(h.ctx(), "tron"); !errors.Is(err, ErrUnknownChain) {
		t.Fatalf("want ErrUnknownChain, got %v", err)
	}
}

// Free nodes often keep only recent logs. A rescan they cannot serve must
// not look like a scanner outage, and must not get in the way of deposits.
func TestRescanTheNodesCannotServeIsReportedAndHarmless(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.chain.mine(5000)
	h.tick()
	h.a.set(func(n *fakeNode) { n.logHistory = 1000 })
	h.b.set(func(n *fakeNode) { n.logHistory = 1000 })
	if _, err := h.svc.Rescan(h.ctx(), ChainBSC, 5000); err != nil {
		t.Fatal(err)
	}
	h.pay(addr, "10")
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s: a failing rescan held a deposit up", h.orders.balanceOf(7))
	}
	for range 4 {
		h.later(5 * time.Minute)
	}
	if h.alerts.find("scan_outage:") != nil {
		t.Fatal("a failing rescan was reported as a scanner outage")
	}
	if alert := h.alerts.find("rescan_stuck:"); alert == nil || alert.Critical {
		t.Fatalf("want a plain notice that the rescan is stuck, got %+v", alert)
	}
	if state, _ := h.store.ChainState(h.ctx(), ChainBSC); state.RescanTo == 0 || state.Cursor != h.chain.head {
		t.Fatalf("state: %+v (head %d)", state, h.chain.head)
	}
}

// After downtime the scanner has thousands of blocks to read. A node that
// gives up half-way must not cost what was already read, and must not keep
// deposits that were found from being confirmed.
func TestCatchUpKeepsItsProgressWhenTheNodesGiveUp(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.chain.mine(3000) // the pool learns that these nodes accept long spans
	h.tick()
	start, _ := h.store.ChainState(h.ctx(), ChainBSC)
	h.pay(addr, "10") // early in the gap
	h.chain.mine(3000)
	// Both nodes stop answering eth_getLogs part-way through the gap. The
	// scanner reads a whole step per request, so two steps get through.
	h.a.set(func(n *fakeNode) { n.logLimited = true; n.logOKLeft = 2 })
	h.b.set(func(n *fakeNode) { n.logLimited = true })

	h.tick()
	mid, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if mid.Cursor <= start.Cursor || mid.Cursor >= h.chain.head {
		t.Fatalf("want part of the gap kept: cursor %d -> %d, head %d", start.Cursor, mid.Cursor, h.chain.head)
	}
	if want := start.Cursor + 2*scanStep.max; mid.Cursor != want {
		t.Fatalf("two steps were read, so the cursor should be at %d, not %d", want, mid.Cursor)
	}
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s: the deposit was found, so a failing scan must not keep it from being credited", h.orders.balanceOf(7))
	}
	h.a.set(func(n *fakeNode) { n.logLimited = false })
	h.b.set(func(n *fakeNode) { n.logLimited = false })
	h.later(3 * time.Minute)
	h.tick()
	if end, _ := h.store.ChainState(h.ctx(), ChainBSC); end.Cursor != h.chain.head {
		t.Fatalf("cursor %d, head %d", end.Cursor, h.chain.head)
	}
	if h.orders.count() != 1 {
		t.Fatalf("orders %d", h.orders.count())
	}
}

// Enough confirmations are not enough: until two providers call the block
// final it could still be replaced.
func TestDepositWaitsUntilItsBlockIsFinal(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.a.set(func(n *fakeNode) { n.finalityLag = 100 })
	h.b.set(func(n *fakeNode) { n.finalityLag = 100 })
	h.pay(addr, "10")
	h.confirm()
	if h.orders.count() != 0 {
		t.Fatal("credited a deposit in a block that is not final")
	}
	if d := h.onlyDeposit(); d.Status != StatusConfirming || !strings.Contains(d.LastError, "final") {
		t.Fatalf("the row should say what it is waiting for: %q %q", d.Status, d.LastError)
	}
	h.a.set(func(n *fakeNode) { n.finalityLag = 2 })
	h.tick()
	if h.orders.count() != 0 {
		t.Fatal("one provider calling the block final is one provider's word")
	}
	// A node that does not know the tag cannot vouch either.
	h.b.set(func(n *fakeNode) { n.noFinality = true })
	h.tick()
	if h.orders.count() != 0 {
		t.Fatal("a node without finality counted as a second witness")
	}
	h.b.set(func(n *fakeNode) { n.noFinality = false; n.finalityLag = 2 })
	h.tick()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s once both call it final", h.orders.balanceOf(7))
	}
}

// The chain is rewritten after a deposit was credited and the same
// transaction lands in another block at another position. To the database that
// is a new transfer; to the user it is the same money.
func TestSameTransactionInAnotherBlockIsNotCreditedAgain(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	tx := h.pay(addr, "10")
	h.confirm()
	if h.orders.count() != 1 {
		t.Fatalf("setup: orders %d", h.orders.count())
	}
	h.chain.reorg(h.onlyDeposit().BlockNumber)
	h.chain.redeposit(tx, h.usdt.Contract, h.payer, addr, tokens(t, "10"))
	h.chain.mu.Lock()
	moved := &h.chain.logs[len(h.chain.logs)-1]
	moved.LogIndex = "0x9"
	h.chain.receipts[tx].Logs[0].LogIndex = "0x9"
	h.chain.mu.Unlock()
	h.confirm()
	h.later(time.Minute)
	if h.orders.count() != 1 || h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("credited twice: %d orders, balance %s", h.orders.count(), h.orders.balanceOf(7))
	}
	if alert := h.alerts.find("credited_elsewhere:"); alert == nil || !alert.Critical {
		t.Fatalf("a chain rewritten after crediting must be reported, got %+v", alert)
	}
}

// Thousands of transfers below the minimum cost their sender next to nothing.
// They must not push other people's deposits back or use up node requests.
func TestTinyTransfersDoNotDelayOtherDeposits(t *testing.T) {
	h := newHarness(t)
	noisy, honest := h.address(7), h.address(8)
	for range 450 {
		h.pay(noisy, "0.0001")
	}
	h.pay(honest, "10")
	h.confirm()
	if h.orders.balanceOf(8) != "66.50" {
		t.Fatalf("balance %s: an honest deposit had to queue behind dust", h.orders.balanceOf(8))
	}
	if calls := h.a.count("eth_getTransactionReceipt") + h.b.count("eth_getTransactionReceipt"); calls > 4 {
		t.Fatalf("%d receipt lookups for one creditable deposit", calls)
	}
	for _, d := range h.store.allDeposits() {
		if d.UserID == 7 && d.Status != StatusBelowMin {
			t.Fatalf("dust left as %q", d.Status)
		}
	}
	if h.orders.count() != 1 {
		t.Fatalf("orders %d", h.orders.count())
	}
}

// eth_blockNumber and eth_getLogs of one URL can be answered by different
// machines. If the second is far behind, its short answer looks complete and
// the scanner moves on. With nobody else to ask, the same provider is asked
// again some minutes later, when its backends have caught up.
func TestDepositMissedByAStaleBackendIsFoundByItself(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.b.set(func(n *fakeNode) { n.logsOff = true })
	h.a.set(func(n *fakeNode) { n.logLag = 200 })
	h.pay(addr, "10")
	h.run(90 * time.Second)
	h.a.set(func(n *fakeNode) { n.logLag = 0 })
	h.run(time.Minute)
	if len(h.store.allDeposits()) != 0 {
		t.Fatal("test setup: the deposit should be out of reach of the regular overlap")
	}
	h.run(7 * time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
	if h.alerts.find("scan_outage:") != nil {
		t.Fatal("no outage happened")
	}
}

// Someone who can write to the database swaps a user's deposit address for
// their own. The page must not show it, on the first visit or on any later one.
func TestEditedAddressRowIsNeverShownOrWatched(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	thief := mustAddr(t, "0x000000000000000000000000000000000000dEaD")
	h.store.mu.Lock()
	h.store.addresses[0].Address = thief
	h.store.mu.Unlock()

	info, err := h.svc.Info(h.ctx(), 7)
	if err != nil || info.Available || info.Address != "" {
		t.Fatalf("the page showed an edited address: %+v %v", info, err)
	}
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
	if alert := h.alerts.find("address_mismatch:"); alert == nil || !alert.Critical {
		t.Fatalf("want a critical alert, got %+v", alert)
	}

	// After a restart the row is not watched: money sent to an arbitrary
	// address must not turn into this user's balance.
	h.svc = New(Options{
		Store: h.store, Settings: h.settings, Alerter: h.alerts, Orders: h.orders, Pins: h.pins,
		Now: h.clock.Now, AllowPrivateRPC: true,
	})
	h.tick()
	h.pay(thief, "10")
	h.confirm()
	if len(h.store.allDeposits()) != 0 || h.orders.count() != 0 {
		t.Fatalf("credited a transfer into a foreign address: %d deposits, %d orders", len(h.store.allDeposits()), h.orders.count())
	}
}

// --- nodes that misbehave politely ------------------------------------------

// addNode appends another provider to the node list.
func (h *harness) addNode() *fakeNode {
	h.t.Helper()
	n := newFakeNode(h.t, h.chain)
	h.updateConfig(func(cfg *Config) {
		cc := cfg.Chains[ChainBSC]
		cc.RPC = append(cc.RPC, n.url())
		cfg.Chains[ChainBSC] = cc
	})
	return n
}

// run lets the chain produce blocks at its real pace while the scanner makes
// a pass every five seconds.
func (h *harness) run(d time.Duration) {
	h.t.Helper()
	for range int(d / (5 * time.Second)) {
		h.chain.mine(11)
		h.later(5 * time.Second)
	}
}

// A node that has stopped syncing still answers every question, with the same
// block for ever. It must neither hold the scanner at that block nor go
// unnoticed when there is nobody to replace it.
func TestNodeThatStoppedSyncingDoesNotStopDeposits(t *testing.T) {
	for _, which := range []string{"first", "second"} {
		t.Run(which, func(t *testing.T) {
			h := newHarness(t)
			addr := h.address(7)
			h.addNode()
			h.tick()
			stuck := h.b
			if which == "first" {
				stuck = h.a
			}
			stuck.set(func(n *fakeNode) { n.stoppedAt = h.chain.head })
			h.pay(addr, "10")
			h.run(time.Minute)
			if h.orders.balanceOf(7) != "66.50" {
				t.Fatalf("balance %s a minute later, with two healthy nodes", h.orders.balanceOf(7))
			}
			h.run(20 * time.Minute)
			if a := h.alerts.find("scan_outage:"); a != nil {
				t.Fatalf("two healthy nodes are left, nothing is out: %+v", a)
			}
		})
	}
}

func TestStuckHeadWithNobodyToReplaceItIsReported(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.b.set(func(n *fakeNode) { n.stoppedAt = h.chain.head })
	h.pay(addr, "10")
	h.run(5 * time.Minute)
	st, err := h.svc.Status(h.ctx())
	if err != nil || !st.Chains[0].ScanStale {
		t.Fatalf("the admin page still calls the scanner up to date: %+v %v", st.Chains, err)
	}
	h.run(10 * time.Minute)
	if h.orders.count() != 0 {
		t.Fatal("credited with a single provider that has the block")
	}
	alert := h.alerts.find("scan_outage:")
	if alert == nil || !alert.Critical || !strings.Contains(strings.Join(alert.Lines, " "), "没有变化") {
		t.Fatalf("a head that does not move must be reported, got %+v", alert)
	}
	h.b.set(func(n *fakeNode) { n.stoppedAt = 0 })
	h.run(time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s after the node recovered", h.orders.balanceOf(7))
	}
	if st, err = h.svc.Status(h.ctx()); err != nil || st.Chains[0].ScanStale {
		t.Fatalf("still stale after recovery: %+v %v", st.Chains, err)
	}
}

// Nodes that keep recent logs only cannot serve the look back for a new
// address. That is that address's (small) problem, not everybody else's.
func TestNewAddressCannotStopTheScanForOthers(t *testing.T) {
	h := newHarness(t)
	old := h.address(7)
	h.chain.mine(3000)
	h.tick()
	h.a.set(func(n *fakeNode) { n.logHistory = 250 })
	h.b.set(func(n *fakeNode) { n.logHistory = 250 })
	newcomer := h.address(8)
	h.pay(old, "10")
	h.run(time.Minute)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s: somebody else asking for an address stopped the scan", h.orders.balanceOf(7))
	}
	h.pay(newcomer, "10")
	h.run(15 * time.Minute)
	if h.orders.balanceOf(8) != "66.50" {
		t.Fatalf("newcomer's balance %s", h.orders.balanceOf(8))
	}
	if a := h.alerts.find("scan_outage:"); a != nil {
		t.Fatalf("the scan was fine all along: %+v", a)
	}
}

// An address is issued, and paid, while a pass that does not know it is
// running. The deposit must not be passed over.
func TestDepositIntoAnAddressIssuedDuringAPass(t *testing.T) {
	h := newHarness(t)
	h.address(6)
	h.tick()
	h.store.afterAddressLoad = func() {
		h.pay(h.address(7), "10")
		h.chain.mine(60)
	}
	h.tick()
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

// Two instances issue addresses at the same moment, and the row with the
// lower id becomes visible after the other one.
func TestAddressRowThatBecomesVisibleLate(t *testing.T) {
	h := newHarness(t)
	early, late := h.address(7), h.address(8)
	h.store.mu.Lock()
	rows := h.store.addresses
	h.store.addresses = rows[1:]
	h.store.mu.Unlock()
	h.tick()
	h.store.mu.Lock()
	h.store.addresses = rows
	h.store.mu.Unlock()
	h.tick()
	h.pay(early, "10")
	h.pay(late, "20")
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" || h.orders.balanceOf(8) != "133.00" {
		t.Fatalf("balances %s and %s", h.orders.balanceOf(7), h.orders.balanceOf(8))
	}
}

// The preferred node's log index has stopped while its block number moves on:
// its short answers look complete. Asking it again would not help, so the
// second look goes to somebody else. The others are what the default list has
// to offer: short history, no logs at all, few addresses per query.
func TestSecondLookAsksAnotherProvider(t *testing.T) {
	h := newHarness(t)
	var addr Address
	for user := int64(1); user <= 60; user++ {
		addr = h.address(user)
	}
	h.b.set(func(n *fakeNode) { n.logHistory = 250 })
	h.addNode().set(func(n *fakeNode) { n.logsOff = true })
	h.addNode().set(func(n *fakeNode) { n.maxRecipients = 10 })
	h.run(3 * time.Minute)
	h.a.set(func(n *fakeNode) { n.logsStoppedAt = h.chain.head })
	h.pay(addr, "10")
	h.run(30 * time.Second)
	if len(h.store.allDeposits()) != 0 {
		t.Fatal("test setup: the preferred node should have hidden the deposit")
	}
	h.run(75 * time.Second)
	if h.orders.balanceOf(60) != "66.50" {
		t.Fatalf("balance %s: the second look did not find it", h.orders.balanceOf(60))
	}
}

// A second look that fails is taken a little later instead of leaving a hole.
func TestSecondLookIsRetried(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.tick()
	h.a.set(func(n *fakeNode) { n.logsStoppedAt = h.chain.head })
	h.b.set(func(n *fakeNode) { n.logsOff = true })
	h.pay(addr, "10")
	h.run(3 * time.Minute)
	if len(h.store.allDeposits()) != 0 {
		t.Fatal("test setup: found too early")
	}
	if n := h.b.count("eth_getLogs"); n > 6 {
		t.Fatalf("a node that cannot help was asked %d times in three minutes", n)
	}
	h.b.set(func(n *fakeNode) { n.logsOff = false })
	h.run(secondLookRetry + 10*time.Second)
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

// The second look reads every block once, in batches, and nothing more.
func TestSecondLookCostsLittle(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	h.run(time.Minute)
	before, head := h.b.count("eth_getLogs"), h.chain.head
	h.run(10 * time.Minute)
	queries, blocks := h.b.count("eth_getLogs")-before, h.chain.head-head
	if most := int(blocks/secondLookBatch) + 5; queries == 0 || queries > most {
		t.Fatalf("%d queries for %d blocks, want at most %d", queries, blocks, most)
	}
	st, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if behind := h.chain.head - st.Second; behind > secondLookDelay+secondLookBatch+22 {
		t.Fatalf("the second look is %d blocks behind", behind)
	}
}

// After hours of downtime the second look does not work through all of it.
func TestSecondLookSkipsOldBlocks(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	h.run(time.Minute)
	read := func() (blocks uint64) {
		for _, n := range []*fakeNode{h.a, h.b} {
			n.set(func(n *fakeNode) {
				for _, span := range n.logSpans {
					blocks += span
				}
			})
		}
		return blocks
	}
	before := read()
	h.chain.mine(5500)
	for range 3 {
		h.later(5 * time.Second)
	}
	if st, _ := h.store.ChainState(h.ctx(), ChainBSC); h.chain.head-st.Second > secondLookDelay+secondLookBatch {
		t.Fatalf("second look at %d, head %d", st.Second, h.chain.head)
	}
	if n := read() - before; n > 5500+2*secondLookAnyone {
		t.Fatalf("read %d blocks to catch up with 5500", n)
	}
}

// A node that never finishes a query over many blocks, instead of refusing
// it, is asked for fewer. With the others gone it has to carry a catch-up.
func TestCatchUpWithANodeThatChokesOnLongSpans(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.run(time.Minute)
	h.a.set(func(n *fakeNode) { n.logsOff = true })
	h.b.set(func(n *fakeNode) { n.chokesAbove = 200 })
	h.svc.mu.Lock()
	h.svc.pools[ChainBSC].client.Timeout = 150 * time.Millisecond
	h.svc.mu.Unlock()
	h.chain.mine(2000)
	h.pay(addr, "10")
	h.chain.mine(2000)
	h.run(2 * time.Minute)
	if st, _ := h.store.ChainState(h.ctx(), ChainBSC); h.chain.head-st.Cursor > maxHeadSpread {
		t.Fatalf("still at block %d of %d", st.Cursor, h.chain.head)
	}
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

// A scanner that works but cannot keep up is as bad for users as one that
// has stopped, and has to be reported like one.
func TestScannerThatCannotKeepUpIsReported(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	h.tick()
	for range 13 {
		h.chain.mine(maxBlocksPerTick + 500)
		h.later(time.Minute)
	}
	alert := h.alerts.find("scan_outage:")
	if alert == nil || !strings.Contains(strings.Join(alert.Lines, " "), "落后") {
		t.Fatalf("want an alert about the lag, got %+v", alert)
	}
	if st, err := h.svc.Status(h.ctx()); err != nil || !st.Chains[0].ScanStale {
		t.Fatalf("the admin page calls this up to date: %+v %v", st.Chains, err)
	}
}

// The contract check passes on one node's answer; scanning takes two. An
// address must not be handed out before the scanner knows where it stands.
func TestNoAddressBeforeTheScannerHasAPosition(t *testing.T) {
	h := newHarness(t)
	h.store = newMemStore(h.clock.Now)
	h.svc = New(Options{
		Store: h.store, Settings: h.settings, Alerter: h.alerts, Orders: h.orders, Pins: h.pins,
		Now: h.clock.Now, AllowPrivateRPC: true,
	})
	h.b.set(func(n *fakeNode) { n.down = true })
	h.tick()
	if st, _ := h.store.ChainState(h.ctx(), ChainBSC); st == nil || !parseHubStatus(st.HubStatus).Verified {
		t.Fatal("test setup: the contract check should have passed")
	}
	if _, err := h.svc.EnsureAddress(h.ctx(), 7); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("handed out an address nobody watches yet: %v", err)
	}
	h.b.set(func(n *fakeNode) { n.down = false })
	h.later(time.Minute)
	h.pay(h.address(7), "10")
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

// With slow nodes and short spans one full segment can take longer than a
// pass. The scanner takes smaller steps then, and deposits already found are
// credited meanwhile.
func TestScannerTakesSmallerStepsWhenASegmentDoesNotFit(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.tick()
	if len(h.store.allDeposits()) != 1 || h.orders.count() != 0 {
		t.Fatal("test setup: the deposit should be known and unconfirmed")
	}
	h.chain.mine(700)
	last := h.pay(addr, "20")
	slow := func(n *fakeNode) { n.maxRange, n.delay = 25, 30*time.Millisecond }
	h.a.set(slow)
	h.b.set(slow)
	pass := func() {
		h.clock.Advance(5 * time.Second)
		// 200 ms for reading blocks: seven queries of 25 blocks at best.
		ctx, cancel := context.WithTimeout(context.Background(), scanReserve+200*time.Millisecond)
		defer cancel()
		cfg, _ := h.svc.config(ctx)
		h.svc.RunOnce(ctx, cfg)
	}
	pass()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s: a catch-up kept a known deposit waiting", h.orders.balanceOf(7))
	}
	if st, _ := h.store.ChainState(h.ctx(), ChainBSC); st.Cursor == h.chain.head {
		t.Fatal("the catch-up ran into the time reserved for confirming and forwarding")
	}
	for range 40 {
		pass()
	}
	h.a.set(func(n *fakeNode) { n.delay = 0 })
	h.b.set(func(n *fakeNode) { n.delay = 0 })
	st, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if st.Cursor != h.chain.head {
		t.Fatalf("still at block %d of %d", st.Cursor, h.chain.head)
	}
	h.confirm()
	if h.orders.balanceOf(7) != "199.50" {
		t.Fatalf("balance %s, tx %s not credited", h.orders.balanceOf(7), last.Hex())
	}
}

// A rescan that gets on, if slowly, is not stuck.
func TestSlowRescanIsNotReportedAsStuck(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	for range 12 {
		h.chain.mine(5000)
		h.tick()
	}
	if _, err := h.svc.Rescan(h.ctx(), ChainBSC, 60_000); err != nil {
		t.Fatal(err)
	}
	h.b.set(func(n *fakeNode) { n.logsOff = true })
	for range 25 {
		h.a.set(func(n *fakeNode) { n.logLimited, n.logOKLeft = true, 3 })
		h.chain.mine(1)
		h.later(time.Minute)
	}
	st, _ := h.store.ChainState(h.ctx(), ChainBSC)
	if st.RescanTo == 0 || st.RescanFrom >= st.RescanTo {
		t.Fatal("test setup: the rescan should still be running")
	}
	if a := h.alerts.find("rescan_stuck:"); a != nil {
		t.Fatalf("it moved on every pass: %+v", a)
	}
}

// The lookup by hash must not accept an edited address row either.
func TestLookupDoesNotAcceptAnEditedAddressRow(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	thief := mustAddr(t, "0x000000000000000000000000000000000000dEaD")
	h.store.mu.Lock()
	h.store.addresses[0].Address = thief
	h.store.mu.Unlock()
	tx := h.pay(thief, "10")
	if _, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("user lookup: %v", err)
	}
	if res, err := h.svc.AdminLookupTx(h.ctx(), tx.Hex()); err != nil || res.Status != LookupNoTransfer {
		t.Fatalf("admin lookup: %+v %v", res, err)
	}
	h.confirm()
	if len(h.store.allDeposits()) != 0 || h.orders.count() != 0 {
		t.Fatal("a transfer to an address that is not ours was recorded")
	}
}

// --- issuing addresses ------------------------------------------------------

func TestNewAddressesAreCappedPerDay(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.AddressDailyLimit = 3 }))
	first := h.address(1)
	h.address(2)
	h.address(3)
	if _, err := h.svc.EnsureAddress(h.ctx(), 4); !errors.Is(err, ErrAddressLimit) {
		t.Fatalf("want ErrAddressLimit for the fourth new address of the day, got %v", err)
	}
	if alert := h.alerts.find("address_limit:"); alert == nil || !alert.Critical {
		t.Fatalf("hitting the cap must be reported, got %+v", alert)
	}
	// Someone who has an address keeps getting it.
	if again := h.address(1); again != first {
		t.Fatalf("address of user 1 changed from %s to %s", first.Hex(), again.Hex())
	}
	if total := len(h.store.addresses); total != 3 {
		t.Fatalf("%d addresses issued with a cap of 3", total)
	}
	h.later(24*time.Hour + time.Minute) // the pass repeats the hub self-check
	if _, err := h.svc.EnsureAddress(h.ctx(), 4); err != nil {
		t.Fatalf("a day later: %v", err)
	}
}

// --- looking a transaction up -----------------------------------------------

func TestLookupTxRecordsOnlyTheCallersOwnDeposit(t *testing.T) {
	h := newHarness(t)
	mine, theirs := h.address(7), h.address(9)
	_ = theirs
	tx := h.pay(mine, "10")
	// The scanner has not run. The user pastes the hash.

	if res, err := h.svc.LookupTx(h.ctx(), 9, tx.Hex()); err != nil || res.Status != LookupNoTransfer || len(res.Deposits) != 0 {
		t.Fatalf("another user's transaction: %+v %v", res, err)
	}
	if res, err := h.svc.LookupTx(h.ctx(), 55, tx.Hex()); err != nil || res.Status != LookupNoTransfer {
		t.Fatalf("a user without an address: %+v %v", res, err)
	}
	if len(h.store.allDeposits()) != 0 {
		t.Fatal("a lookup by the wrong user recorded a deposit")
	}

	res, err := h.svc.LookupTx(h.ctx(), 7, "  "+strings.ToUpper(tx.Hex()[2:])+" ")
	if err != nil || res.Status != LookupFound || len(res.Deposits) != 1 || res.Deposits[0].Status != StatusConfirming {
		t.Fatalf("own transaction: %+v %v", res, err)
	}
	if d := h.onlyDeposit(); d.UserID != 7 {
		t.Fatalf("recorded for user %d", d.UserID)
	}
	if h.orders.count() != 0 {
		t.Fatal("a lookup must not credit by itself")
	}
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" || h.orders.balanceOf(9) != "0.00" {
		t.Fatalf("balances %s / %s", h.orders.balanceOf(7), h.orders.balanceOf(9))
	}
	// Looking it up again changes nothing.
	if res, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex()); err != nil || res.Status != LookupFound || res.Deposits[0].Status != StatusCredited {
		t.Fatalf("second lookup: %+v %v", res, err)
	}
	if h.orders.count() != 1 {
		t.Fatalf("orders %d", h.orders.count())
	}
}

func TestLookupTxOutcomesAndRateLimit(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	for _, bad := range []string{"", "0x1234", "hello", strings.Repeat("a", 65), strings.Repeat("z", 64)} {
		if _, err := h.svc.LookupTx(h.ctx(), 7, bad); !errors.Is(err, ErrBadTxHash) {
			t.Fatalf("%q: want ErrBadTxHash, got %v", bad, err)
		}
	}
	// A pasted explorer link works too (and does not count as a bad hash).
	if h, err := parseUserTxHash("https://bscscan.com/tx/0x" + strings.Repeat("ab", 32) + "?utm=1"); err != nil || h[0] != 0xab {
		t.Fatalf("explorer link: %v", err)
	}
	if res, err := h.svc.LookupTx(h.ctx(), 7, Hash{0xaa}.Hex()); err != nil || res.Status != LookupNotFound {
		t.Fatalf("unknown hash: %+v %v", res, err)
	}
	if res, err := h.svc.LookupTx(h.ctx(), 7, h.chain.failedTx().Hex()); err != nil || res.Status != LookupFailed {
		t.Fatalf("reverted transaction: %+v %v", res, err)
	}
	for i := 2; i < verifyPerMinute; i++ {
		if _, err := h.svc.LookupTx(h.ctx(), 7, Hash{0xaa}.Hex()); err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
	}
	if _, err := h.svc.LookupTx(h.ctx(), 7, Hash{0xaa}.Hex()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
	if _, err := h.svc.LookupTx(h.ctx(), 8, Hash{0xaa}.Hex()); errors.Is(err, ErrRateLimited) {
		t.Fatal("one user's lookups limited another user")
	}
	h.clock.Advance(61 * time.Second)
	if _, err := h.svc.LookupTx(h.ctx(), 7, Hash{0xaa}.Hex()); err != nil {
		t.Fatalf("after a minute: %v", err)
	}
}

func TestAdminLookupTxFindsAnyUsersDeposit(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	tx := h.pay(addr, "25")
	res, err := h.svc.AdminLookupTx(h.ctx(), tx.Hex())
	if err != nil || res.Status != LookupFound || len(res.Deposits) != 1 || res.Deposits[0].UserID != 7 {
		t.Fatalf("admin lookup: %+v %v", res, err)
	}
	h.confirm()
	if h.orders.balanceOf(7) != "166.25" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
}

// Lookups share the free nodes with the scanner, so many accounts together
// are limited as well as each one.
func TestLookupsAreLimitedAcrossUsers(t *testing.T) {
	h := newHarness(t)
	hash := Keccak256([]byte("nothing")).Hex()
	served := 0
	for user := int64(100); user < 100+2*verifyPerMinuteAll; user++ {
		if _, err := h.svc.LookupTx(h.ctx(), user, hash); err == nil {
			served++
		} else if !errors.Is(err, ErrRateLimited) {
			t.Fatal(err)
		}
	}
	if served != verifyPerMinuteAll {
		t.Fatalf("served %d lookups in a minute, want %d", served, verifyPerMinuteAll)
	}
	h.clock.Advance(time.Minute + time.Second)
	if _, err := h.svc.LookupTx(h.ctx(), 500, hash); err != nil {
		t.Fatalf("a minute later: %v", err)
	}
}

func TestLookupTxSaysSoWhenNoNodeAnswers(t *testing.T) {
	h := newHarness(t)
	h.address(7)
	tx := h.chain.deposit(h.usdt.Contract, h.payer, h.address(7), tokens(t, "10"))
	h.a.set(func(n *fakeNode) { n.down = true })
	h.b.set(func(n *fakeNode) { n.down = true })
	if _, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex()); !errors.Is(err, ErrNodesBusy) {
		t.Fatalf("want ErrNodesBusy, got %v", err)
	}
	if _, err := h.svc.AdminLookupTx(h.ctx(), tx.Hex()); !errors.Is(err, ErrNodesBusy) {
		t.Fatalf("admin: want ErrNodesBusy, got %v", err)
	}
	// One node back is enough to look the transaction up again.
	h.a.set(func(n *fakeNode) { n.down = false })
	res, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex())
	if err != nil || res.Status != LookupFound || len(res.Deposits) != 1 {
		t.Fatalf("after a node came back: %+v %v", res, err)
	}
	// And one working node saying "never heard of it" is an answer: the user
	// pasted a hash from another network and should be told so, not told to
	// try again later.
	unknown := Keccak256([]byte("a hash from some other chain"))
	res, err = h.svc.LookupTx(h.ctx(), 7, unknown.Hex())
	if err != nil || res.Status != LookupNotFound {
		t.Fatalf("unknown hash with one node down: %+v %v", res, err)
	}
}

// Free nodes differ in what they will answer: measured on BSC, one switches
// eth_getLogs off entirely and one accepts at most ten addresses per query.
// Such a node can still confirm a deposit, so the node test must say "works,
// but cannot scan" rather than "works" or "broken".
func TestProbeEndpointsTellsScannersFromConfirmOnlyNodes(t *testing.T) {
	h := newHarness(t)
	capped := newFakeNode(t, h.chain)
	capped.set(func(n *fakeNode) { n.maxRecipients = 10 })
	noLogs := newFakeNode(t, h.chain)
	noLogs.set(func(n *fakeNode) { n.logsOff = true })
	wrongChain := newFakeNode(t, h.chain)
	wrongChain.set(func(n *fakeNode) { n.chainID = 1 })
	dead := newFakeNode(t, h.chain)
	dead.set(func(n *fakeNode) { n.down = true })

	probes, err := h.svc.ProbeEndpoints(h.ctx(), ChainBSC, []string{h.a.url(), capped.url(), noLogs.url(), wrongChain.url(), dead.url()})
	if err != nil || len(probes) != 5 {
		t.Fatalf("probe: %v %+v", err, probes)
	}
	full, cap10, off, wrong, down := probes[0], probes[1], probes[2], probes[3], probes[4]
	if !full.OK || !full.CanScan || full.ScanError != "" {
		t.Fatalf("a full node must be able to scan: %+v", full)
	}
	if !cap10.OK || cap10.CanScan || !strings.Contains(cap10.ScanError, "max addresses") {
		t.Fatalf("a node that caps the address list works but cannot scan: %+v", cap10)
	}
	if !off.OK || off.CanScan || off.ScanError == "" {
		t.Fatalf("a node without eth_getLogs works but cannot scan: %+v", off)
	}
	if wrong.OK || wrong.CanScan || down.OK || down.CanScan {
		t.Fatalf("a wrong-chain or dead node is neither: %+v %+v", wrong, down)
	}
	// The probe asks exactly what the scanner asks: one query, a full batch of
	// recipients, one pass worth of blocks.
	if got := h.a.count("eth_getLogs"); got != 1 {
		t.Fatalf("want 1 log query on the full node, got %d", got)
	}
	h.a.mu.Lock()
	span := h.a.logSpans[len(h.a.logSpans)-1]
	h.a.mu.Unlock()
	if span != probeLogSpan {
		t.Fatalf("probe span = %d, want %d", span, probeLogSpan)
	}
	if got := wrongChain.count("eth_getLogs") + dead.count("eth_getLogs"); got != 0 {
		t.Fatalf("no log query should go to a node that failed the basic checks, got %d", got)
	}
}

// Measured on a free BSC endpoint: Go's default client name is answered with
// HTTP 403, any explicit name with 200. Every request must carry ours, through
// a whole deposit and sweep, not only on the first call.
func TestEveryNodeRequestNamesTheClient(t *testing.T) {
	h := newHarness(t)
	h.pay(h.address(7), "10")
	h.tick()
	h.confirm()
	if d := h.onlyDeposit(); d.Status != StatusCredited {
		t.Fatalf("deposit not credited: %+v", d)
	}
	h.later(time.Minute) // a sweep pass, which reads state and sends a transaction
	for _, node := range []*fakeNode{h.a, h.b} {
		node.mu.Lock()
		seen := make([]string, 0, len(node.userAgents))
		for ua := range node.userAgents {
			seen = append(seen, ua)
		}
		node.mu.Unlock()
		if len(seen) != 1 || seen[0] != rpcUserAgent {
			t.Fatalf("node saw client names %q, want only %q", seen, rpcUserAgent)
		}
	}
	if strings.Contains(strings.ToLower(rpcUserAgent), "go-http-client") || rpcUserAgent == "" {
		t.Fatalf("client name %q is the one that gets refused", rpcUserAgent)
	}
}
