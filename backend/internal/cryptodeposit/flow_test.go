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
	wantNo, wantCode := depositIdentity(ChainBSC, tx, 3)
	if req.OutTradeNo != wantNo || req.RechargeCode != wantCode || req.PaidAmount.String() != "10" ||
		req.TxHash != tx.Hex() || req.Snapshot["currency"] != "USD" || req.Snapshot["token"] != "USDT" {
		t.Fatalf("credit request: %+v", req)
	}
	if len(req.OutTradeNo) > 64 || len(req.RechargeCode) > 32 {
		t.Fatalf("order identity too long for the schema: %q %q", req.OutTradeNo, req.RechargeCode)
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
	h.b.set(func(n *fakeNode) { n.chainID = 97 }) // a testnet node in the list
	h.pay(addr, "10")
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

func TestSecondNodeOutageDelaysCreditAndRaisesAlert(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.b.set(func(n *fakeNode) { n.down = true })
	h.pay(addr, "10")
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
	outTradeNo, code := depositIdentity(ChainBSC, tx, 3)
	if _, err := h.orders.CreditDeposit(h.ctx(), CreditRequest{
		UserID: 7, OutTradeNo: outTradeNo, RechargeCode: code,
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
	h.tick()
	// A (asked first) falls 60 blocks behind and would answer eth_getLogs
	// with an incomplete list.
	h.a.set(func(n *fakeNode) { n.lag = 60 })
	h.pay(addr, "10")
	h.chain.mine(30)
	h.tick()
	if len(h.store.allDeposits()) != 1 {
		t.Fatal("the deposit was missed while one node lagged")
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
	// Pretend the scanner went past the block without seeing the transfer.
	if err := h.store.SaveScanProgress(h.ctx(), ChainBSC, h.chain.head, h.chain.head); err != nil {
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
