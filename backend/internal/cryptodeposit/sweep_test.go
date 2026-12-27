package cryptodeposit

import (
	"math/big"
	"strings"
	"testing"
	"time"
)

// creditedDeposit sets up a user with one credited deposit waiting to be
// forwarded.
func creditedDeposit(t *testing.T, h *harness, userID int64, amount string) Address {
	t.Helper()
	addr := h.address(userID)
	h.pay(addr, amount)
	h.confirm()
	return addr
}

func TestSweepForwardsTheWholeBalanceToTheTreasury(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.pay(addr, "0.5") // below the minimum: not credited, but still ours to collect
	h.confirm()
	if h.orders.balanceOf(7) != "66.50" {
		t.Fatalf("balance %s", h.orders.balanceOf(7))
	}
	gasBefore := new(big.Int).Set(h.chain.native[h.pins.Operator.Address()])

	h.later(sweepPlanInterval + time.Second) // signs and broadcasts
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d", h.broadcasts())
	}
	h.tick() // reads the receipt
	if got := h.treasuryBalance(); got != "10.5" {
		t.Fatalf("treasury holds %s", got)
	}
	if left := h.chain.tokenBalance(h.usdt.Contract, addr); left.Sign() != 0 {
		t.Fatalf("deposit address still holds %s", left)
	}
	sweeps := h.store.allSweeps()
	if len(sweeps) != 1 || sweeps[0].Status != SweepConfirmed || sweeps[0].Amount.String() != "10.5" || !sweeps[0].FeeNative.Valid {
		t.Fatalf("sweep row: %+v", sweeps)
	}
	for _, d := range h.store.allDeposits() {
		if !d.Swept || d.SweepID == nil || *d.SweepID != sweeps[0].ID {
			t.Fatalf("deposit not marked forwarded: %+v", d)
		}
	}
	if spent := new(big.Int).Sub(gasBefore, h.chain.native[h.pins.Operator.Address()]); spent.Sign() <= 0 {
		t.Fatal("the fake chain did not charge gas")
	}

	// The transaction a node accepted is exactly a sweepERC20 on the pinned
	// hub, signed by the operator, with zero value.
	tx, err := decodeSignedTx(h.chain.broadcast[0], 56)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Sender != h.pins.Operator.Address() || tx.To != h.pins.Hub || tx.Value.Sign() != 0 ||
		[4]byte(tx.Data[:4]) != selSweepERC20 || len(tx.Data) != 68 {
		t.Fatalf("unexpected transaction: %+v", tx)
	}

	// Nothing left to do: later passes sign nothing.
	for range 3 {
		h.later(time.Minute)
	}
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d after everything was forwarded", h.broadcasts())
	}
	st, err := h.svc.Status(h.ctx())
	if err != nil || st.Stats.SweptAmount != "10.5" || st.Stats.UnsweptAmount != "0" {
		t.Fatalf("status stats: %+v %v", st.Stats, err)
	}
}

func TestOneSweepInFlightAtATimeAndNoncesAreSequential(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	creditedDeposit(t, h, 8, "20")
	h.chain.mu.Lock()
	h.chain.holdTxs = true // the network is slow to include transactions
	h.chain.mu.Unlock()

	h.later(sweepPlanInterval + time.Second)
	h.later(time.Minute)
	h.later(time.Minute)
	if h.broadcasts() != 1 {
		t.Fatalf("signed %d transactions while one was still pending", h.broadcasts())
	}
	// Re-broadcasting the same bytes is fine; it is not a new transaction.
	h.later(sweepRebroadcast + time.Second)
	if h.broadcasts() != 1 {
		t.Fatalf("re-broadcast created a new transaction (%d)", h.broadcasts())
	}

	h.chain.minePending()
	h.tick() // settles the first
	h.chain.mu.Lock()
	h.chain.holdTxs = false
	h.chain.mu.Unlock()
	h.later(sweepPlanInterval + time.Second) // signs the second
	h.tick()
	if h.broadcasts() != 2 {
		t.Fatalf("broadcasts %d", h.broadcasts())
	}
	first, _ := decodeSignedTx(h.chain.broadcast[0], 56)
	second, _ := decodeSignedTx(h.chain.broadcast[1], 56)
	if first.Nonce != 0 || second.Nonce != 1 {
		t.Fatalf("nonces %d, %d", first.Nonce, second.Nonce)
	}
	if got := h.treasuryBalance(); got != "30" {
		t.Fatalf("treasury holds %s", got)
	}
	// Larger balance first.
	if sweeps := h.store.allSweeps(); sweeps[0].Amount.String() != "20" {
		t.Fatalf("first sweep moved %s", sweeps[0].Amount)
	}
}

func TestSweepThatRevertsOnChainIsRetriedLater(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.chain.mu.Lock()
	h.chain.holdTxs = true
	h.chain.mu.Unlock()
	h.later(sweepPlanInterval + time.Second)
	h.chain.mu.Lock()
	h.chain.revertSweeps = true // e.g. the owner paused the hub in between
	h.chain.mu.Unlock()
	h.chain.minePending()
	h.tick()
	sweeps := h.store.allSweeps()
	if len(sweeps) != 1 || sweeps[0].Status != SweepFailed {
		t.Fatalf("sweep row: %+v", sweeps)
	}
	if d := h.onlyDeposit(); d.Swept {
		t.Fatal("a reverted sweep marked the deposit as forwarded")
	}
	if h.alerts.find("sweep_reverted:") == nil {
		t.Fatal("a reverted sweep must be reported")
	}

	h.chain.mu.Lock()
	h.chain.revertSweeps, h.chain.holdTxs = false, false
	h.chain.mu.Unlock()
	h.later(10 * time.Minute)
	if h.broadcasts() != 1 {
		t.Fatal("retried before the back-off passed")
	}
	h.later(sweepFailureBackoff)
	h.tick()
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury holds %s after the retry", got)
	}
}

func TestSweepGuards(t *testing.T) {
	type guard struct {
		opts      []harnessOption
		before    func(h *harness)
		wantAlert string
	}
	cases := map[string]guard{
		"fee above the cap": {
			before:    func(h *harness) { h.chain.gasPrice = big.NewInt(5_000_000_000) }, // 5 gwei: ~0.003 BNB a sweep
			wantAlert: "sweep_fee_high:",
		},
		"gas wallet empty": {
			before:    func(h *harness) { h.chain.native[h.pins.Operator.Address()] = big.NewInt(1000) },
			wantAlert: "sweep_no_gas:",
		},
		"operator not authorised on the hub": {
			opts:      []harnessOption{withChain(func(c *fakeChain) { c.operators = map[Address]bool{} })},
			wantAlert: "sweep_paused:",
		},
		"token not allowed on the hub": {
			opts:      []harnessOption{withChain(func(c *fakeChain) { c.allowed = map[Address]bool{} })},
			wantAlert: "sweep_paused:",
		},
		"hub paused": {
			opts:      []harnessOption{withChain(func(c *fakeChain) { c.paused = true })},
			wantAlert: "hub_paused:",
		},
		"automatic forwarding switched off": {
			opts: []harnessOption{withConfig(func(c *Config) { c.Sweep.Auto = false })},
		},
		"no operator key": {
			opts: []harnessOption{withPins(func(p *Pins) { p.Operator = nil })},
		},
		"balance below the sweep minimum": {
			opts: []harnessOption{withConfig(func(c *Config) { c.Sweep.MinAmount = "50" })},
		},
	}
	for name, g := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, g.opts...)
			creditedDeposit(t, h, 7, "10")
			if h.orders.balanceOf(7) != "66.50" {
				t.Fatalf("crediting must not depend on forwarding; balance %s", h.orders.balanceOf(7))
			}
			if g.before != nil {
				h.chain.mu.Lock()
				g.before(h)
				h.chain.mu.Unlock()
			}
			for range 4 {
				h.later(time.Minute)
			}
			if h.broadcasts() != 0 {
				t.Fatalf("broadcast %d transactions", h.broadcasts())
			}
			if got := h.treasuryBalance(); got != "0" {
				t.Fatalf("treasury holds %s", got)
			}
			if g.wantAlert != "" && h.alerts.find(g.wantAlert) == nil {
				t.Fatalf("want alert %q, got %+v", g.wantAlert, h.alerts.alerts)
			}
		})
	}
}

func TestManualSweepRequestWorksWithAutoOff(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.Auto = false }))
	creditedDeposit(t, h, 7, "10")
	h.later(time.Minute)
	if h.broadcasts() != 0 {
		t.Fatal("swept although automatic forwarding is off")
	}
	if err := h.svc.RequestSweep(h.ctx()); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.tick()
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury holds %s", got)
	}
	// The request is closed once nothing is left: a later deposit waits for
	// the next request.
	h.tick()
	if raw := h.settings.m[SettingKeySweepRequest]; raw != "" {
		t.Fatalf("the request should be closed, still %q", raw)
	}
	creditedDeposit(t, h, 8, "10")
	h.later(time.Minute)
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d", h.broadcasts())
	}
}

// One transaction is in flight at a time, so "forward now" needs several
// passes. One click must still empty every address, not just the first.
func TestOneManualSweepRequestForwardsEveryAddress(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.Auto = false }))
	for user := int64(7); user <= 9; user++ {
		creditedDeposit(t, h, user, "10")
	}
	if err := h.svc.RequestSweep(h.ctx()); err != nil {
		t.Fatal(err)
	}
	// A restart in between must not lose the request: it is not in memory.
	h.svc = New(Options{
		Store: h.store, Settings: h.settings, Alerter: h.alerts, Orders: h.orders, Pins: h.pins,
		Now: h.clock.Now, AllowPrivateRPC: true,
	})
	for range 12 {
		h.later(5 * time.Second)
	}
	if got := h.treasuryBalance(); got != "30" {
		t.Fatalf("one request forwarded %s of 30", got)
	}
	if h.broadcasts() != 3 {
		t.Fatalf("broadcasts %d", h.broadcasts())
	}
	if raw := h.settings.m[SettingKeySweepRequest]; raw != "" {
		t.Fatalf("the request should be closed, still %q", raw)
	}
}

// A request nobody could act on does not come back to life much later.
func TestManualSweepRequestExpires(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.Auto = false }))
	h.a.set(func(n *fakeNode) { n.down = true })
	h.b.set(func(n *fakeNode) { n.down = true })
	if err := h.svc.RequestSweep(h.ctx()); err != nil {
		t.Fatal(err)
	}
	h.later(sweepRequestTTL + time.Minute)
	h.a.set(func(n *fakeNode) { n.down = false })
	h.b.set(func(n *fakeNode) { n.down = false })
	h.later(time.Minute) // nodes are back: the hub is checked again
	creditedDeposit(t, h, 7, "10")
	for range 4 {
		h.later(time.Minute)
	}
	if h.broadcasts() != 0 {
		t.Fatal("an expired request forwarded a later deposit")
	}
}

// Public endpoints are load balancers: the head can come from a current
// backend and the balance from one that has not seen the deposit yet. An
// empty answer from such a backend must not close the deposit as forwarded.
func TestStaleNodeStateDoesNotBookADepositAsForwarded(t *testing.T) {
	h := newHarness(t)
	addr := creditedDeposit(t, h, 7, "10")
	h.a.set(func(n *fakeNode) { n.stateLag = 50 })

	h.later(sweepPlanInterval + time.Second)
	if d := h.onlyDeposit(); d.Swept {
		t.Fatal("booked as forwarded while the money is still in the deposit address")
	}
	if h.broadcasts() != 1 {
		t.Fatalf("the other node knows the balance, so the sweep should go out: broadcasts %d", h.broadcasts())
	}
	h.tick()
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury holds %s", got)
	}
	if left := h.chain.tokenBalance(h.usdt.Contract, addr); left.Sign() != 0 {
		t.Fatalf("deposit address still holds %s", left)
	}
}

// When no node can answer for the block, nothing is decided this pass.
func TestBalanceNobodyCanVouchForDecidesNothing(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.a.set(func(n *fakeNode) { n.stateLag = 50 })
	h.b.set(func(n *fakeNode) { n.stateLag = 50 })
	h.later(sweepPlanInterval + time.Second)
	if d := h.onlyDeposit(); d.Swept || h.broadcasts() != 0 {
		t.Fatalf("decided on a stale view: swept=%v broadcasts=%d", d.Swept, h.broadcasts())
	}
	h.a.set(func(n *fakeNode) { n.stateLag = 0 })
	h.b.set(func(n *fakeNode) { n.stateLag = 0 })
	h.later(3 * time.Minute) // past the nodes' cooldown
	h.tick()
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury holds %s once the nodes caught up", got)
	}
}

// One node that keeps failing must not freeze forwarding: the other one says
// the transaction is not mined, and that is enough to give up on it in time.
func TestBrokenNodeDoesNotFreezeAStuckSweep(t *testing.T) {
	h := newHarness(t, withChain(func(c *fakeChain) { c.holdTxs = true }))
	creditedDeposit(t, h, 7, "10")
	h.later(sweepPlanInterval + time.Second)
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d", h.broadcasts())
	}
	h.a.set(func(n *fakeNode) { n.down = true })
	h.later(sweepGiveUp + time.Minute)
	sweeps := h.store.allSweeps()
	if len(sweeps) != 1 || sweeps[0].Status != SweepFailed {
		t.Fatalf("the stuck sweep should have been given up: %+v", sweeps)
	}
	if h.alerts.find("sweep_nonce:") != nil {
		t.Fatal("a transaction that was never mined is not a foreign use of the key")
	}
}

// The nonce moved on and the only node that answers does not know our
// transaction. With another node silent, that is not proof that someone else
// used the key: the silent node may be the one that has the receipt.
func TestUsedNonceIsNotBlamedOnAStrangerWhileANodeIsSilent(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.later(sweepPlanInterval + time.Second) // broadcast and mined at once
	tx, err := decodeSignedTx(h.chain.broadcast[0], 56)
	if err != nil {
		t.Fatal(err)
	}
	h.a.set(func(n *fakeNode) { n.down = true })
	h.b.set(func(n *fakeNode) { n.hidden[tx.Hash] = true })
	h.later(sweepRebroadcast + time.Minute)
	if h.alerts.find("sweep_nonce:") != nil {
		t.Fatal("raised the stolen-key alert on one node's word")
	}
	if sweeps := h.store.allSweeps(); sweeps[0].Status != SweepSent {
		t.Fatalf("the sweep should still be waiting: %+v", sweeps[0])
	}
	// Both nodes answer and neither knows it: now it really is a stranger's.
	h.a.set(func(n *fakeNode) { n.down = false; n.hidden[tx.Hash] = true })
	h.later(3 * time.Minute)
	h.tick()
	if h.alerts.find("sweep_nonce:") == nil {
		t.Fatal("every node denies the transaction and the nonce is used: that must be reported")
	}
}

func TestDailySweepLimit(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.DailyTxLimit = 1 }))
	creditedDeposit(t, h, 7, "10")
	creditedDeposit(t, h, 8, "10")
	for range 4 {
		h.later(time.Minute)
	}
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d with a daily limit of 1", h.broadcasts())
	}
	if h.alerts.find("sweep_daily_limit:") == nil {
		t.Fatal("hitting the limit must be reported")
	}
	h.later(24 * time.Hour)
	h.tick()
	if got := h.treasuryBalance(); got != "20" {
		t.Fatalf("treasury holds %s a day later", got)
	}
}

func TestAddressEmptiedFromTheColdWalletIsNotSweptAgain(t *testing.T) {
	h := newHarness(t)
	addr := creditedDeposit(t, h, 7, "10")
	// The owner rescued the funds by hand before the sweeper got to it.
	h.chain.mu.Lock()
	h.chain.balance(h.usdt.Contract, addr).SetInt64(0)
	h.chain.mu.Unlock()
	for range 3 {
		h.later(time.Minute)
	}
	if h.broadcasts() != 0 {
		t.Fatal("paid gas to sweep an empty address")
	}
	if d := h.onlyDeposit(); !d.Swept {
		t.Fatal("the deposit should be closed as forwarded")
	}
}

func TestLowGasAlert(t *testing.T) {
	h := newHarness(t)
	h.chain.mu.Lock()
	h.chain.native[h.pins.Operator.Address()] = big.NewInt(1_000_000_000_000_000) // 0.001 BNB < 0.002
	h.chain.mu.Unlock()
	h.later(hubCheckInterval + time.Second)
	alert := h.alerts.find("low_gas:")
	if alert == nil {
		t.Fatal("no low-gas alert")
	}
	st, err := h.svc.Status(h.ctx())
	if err != nil || len(st.Chains) != 1 || !st.Chains[0].LowGas || st.Chains[0].OperatorBalance != "0.001" {
		t.Fatalf("status: %+v %v", st.Chains, err)
	}
}

// A forwarding transaction in a block that can still be replaced is not done.
func TestSweepIsBookedOnlyOnceFinal(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.a.set(func(n *fakeNode) { n.finalityLag = 3 })
	h.b.set(func(n *fakeNode) { n.finalityLag = 3 })
	h.later(sweepPlanInterval + time.Second)
	h.tick()
	if s := h.store.allSweeps()[0]; s.Status != SweepSent || h.onlyDeposit().Swept {
		t.Fatalf("booked as forwarded before the block was final: %q swept=%v", s.Status, h.onlyDeposit().Swept)
	}
	h.chain.mine(3)
	h.tick()
	if s := h.store.allSweeps()[0]; s.Status != SweepConfirmed || !h.onlyDeposit().Swept {
		t.Fatalf("still open after finality: %q swept=%v", s.Status, h.onlyDeposit().Swept)
	}
}

// A successful transaction without the contract's own event moved nothing.
// Here the receipts are made up; the money is still at the address. One node
// alone settles nothing at all.
func TestSweepWithoutProofIsNotBookedAsForwarded(t *testing.T) {
	h := newHarness(t, withChain(func(c *fakeChain) { c.holdTxs = true }))
	creditedDeposit(t, h, 7, "10")
	h.later(sweepPlanInterval + time.Second)
	tx, err := decodeSignedTx(h.chain.broadcast[0], 56)
	if err != nil {
		t.Fatal(err)
	}
	empty := &RPCReceipt{
		Status: "0x1", BlockNumber: HexUint64(h.chain.head), BlockHash: h.chain.blockHash(h.chain.head).Hex(),
		TxHash: tx.Hash.Hex(), GasUsed: "0xd9a0", EffectiveGasPrice: "0x2faf080",
	}
	h.a.set(func(n *fakeNode) { n.forgedReceipts[tx.Hash] = empty })
	h.tick()
	if s := h.store.allSweeps()[0]; s.Status != SweepSent {
		t.Fatalf("status %q on the word of one node", s.Status)
	}
	h.b.set(func(n *fakeNode) { n.forgedReceipts[tx.Hash] = empty })
	h.tick()
	if s := h.store.allSweeps()[0]; s.Status != SweepFailed {
		t.Fatalf("status %q", s.Status)
	}
	if h.onlyDeposit().Swept {
		t.Fatal("booked as forwarded although nothing moved")
	}
}

// One node's finalized block has stopped. It says "not yet" for ever, which
// must not keep every later forward waiting while others know better.
func TestStuckFinalityOfOneNodeDoesNotStopForwarding(t *testing.T) {
	h := newHarness(t)
	h.a.set(func(n *fakeNode) { n.finalStoppedAt = h.chain.head })
	h.addNode()
	first, second := h.address(7), h.address(8)
	h.pay(first, "10")
	h.pay(second, "20")
	h.run(5 * time.Minute)
	if got := h.treasuryBalance(); got != "30" {
		t.Fatalf("treasury %s", got)
	}
}

func TestSweepNobodyCallsFinalIsReported(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.a.set(func(n *fakeNode) { n.finalStoppedAt = h.chain.head - 1 })
	h.b.set(func(n *fakeNode) { n.finalStoppedAt = h.chain.head - 1 })
	h.run(10 * time.Minute)
	if h.alerts.find("sweep_unsettled:") != nil {
		t.Fatal("too early")
	}
	h.run(10 * time.Minute)
	if h.store.allSweeps()[0].Status != SweepSent {
		t.Fatalf("status %q", h.store.allSweeps()[0].Status)
	}
	if h.alerts.find("sweep_unsettled:") == nil {
		t.Fatal("every later forward is waiting and nobody is told")
	}
}

// "Forward now" outlives a moment of high fees.
func TestManualSweepRequestSurvivesATemporaryObstacle(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.Auto = false }))
	creditedDeposit(t, h, 7, "10")
	setPrice := func(p *big.Int) *big.Int {
		h.chain.mu.Lock()
		defer h.chain.mu.Unlock()
		old := h.chain.gasPrice
		h.chain.gasPrice = p
		return old
	}
	normal := setPrice(tokens(t, "0.000000005")) // 5 gwei
	if err := h.svc.RequestSweep(h.ctx()); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if h.broadcasts() != 0 {
		t.Fatal("test setup: the fee should have been too high")
	}
	before := h.a.count("eth_estimateGas") + h.b.count("eth_estimateGas")
	for range 5 {
		h.later(5 * time.Second)
	}
	if n := h.a.count("eth_estimateGas") + h.b.count("eth_estimateGas") - before; n > 1 {
		t.Fatalf("asked %d times in 25 seconds while waiting for the fee to fall", n)
	}
	setPrice(normal)
	h.later(time.Minute)
	h.later(time.Minute)
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury %s: the request was dropped", got)
	}
	h.later(time.Minute)
	if raw := h.settings.m[SettingKeySweepRequest]; raw != "" {
		t.Fatalf("nothing is left to forward, but the request is still open: %q", raw)
	}
}

// The nodes refuse a broadcast (say, a nonce read from a lagging one). It is
// tried again minutes later, and "forward now" stays in force until then.
func TestManualSweepRequestSurvivesARefusedBroadcast(t *testing.T) {
	h := newHarness(t, withConfig(func(c *Config) { c.Sweep.Auto = false }))
	creditedDeposit(t, h, 7, "10")
	refuse := func(v bool) {
		h.chain.mu.Lock()
		h.chain.refuseSends = v
		h.chain.mu.Unlock()
	}
	refuse(true)
	if err := h.svc.RequestSweep(h.ctx()); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if all := h.store.allSweeps(); len(all) != 1 || all[0].Status != SweepFailed {
		t.Fatalf("test setup: %+v", all)
	}
	refuse(false)
	h.run(4 * time.Minute)
	if h.broadcasts() != 0 {
		t.Fatal("tried again without a pause")
	}
	h.run(3 * time.Minute)
	if got := h.treasuryBalance(); got != "10" {
		t.Fatalf("treasury %s", got)
	}
	if raw := h.settings.m[SettingKeySweepRequest]; raw != "" {
		t.Fatalf("done, but the request is still open: %q", raw)
	}
}

// Every node takes the transaction and none of the answers arrives. It is on
// its way: calling it failed would send a second one.
func TestUnacknowledgedBroadcastIsFollowedUp(t *testing.T) {
	h := newHarness(t)
	creditedDeposit(t, h, 7, "10")
	h.a.set(func(n *fakeNode) { n.losesAnswers = true })
	h.b.set(func(n *fakeNode) { n.losesAnswers = true })
	h.run(2 * time.Minute)
	all := h.store.allSweeps()
	if len(all) != 1 || all[0].Status != SweepConfirmed || h.treasuryBalance() != "10" {
		t.Fatalf("sweeps %+v, treasury %s", all, h.treasuryBalance())
	}
	if h.broadcasts() != 1 {
		t.Fatalf("%d transactions for one deposit", h.broadcasts())
	}
}

// A transaction that waited long to be mined is not "unsettled" the moment it
// is: the clock starts with the receipt.
func TestLateMinedSweepRaisesNoAlert(t *testing.T) {
	h := newHarness(t, withChain(func(c *fakeChain) { c.holdTxs = true }))
	creditedDeposit(t, h, 7, "10")
	h.run(20 * time.Minute)
	if len(h.store.allSweeps()) != 1 || h.store.allSweeps()[0].Status != SweepSent {
		t.Fatalf("test setup: %+v", h.store.allSweeps())
	}
	h.a.set(func(n *fakeNode) { n.finalityLag = 5 })
	h.b.set(func(n *fakeNode) { n.finalityLag = 5 })
	h.chain.minePending()
	h.tick()
	if a := h.alerts.find("sweep_unsettled:"); a != nil {
		t.Fatalf("mined a second ago: %+v", a)
	}
	h.run(time.Minute)
	if h.store.allSweeps()[0].Status != SweepConfirmed {
		t.Fatalf("status %q", h.store.allSweeps()[0].Status)
	}
}

// Whoever owns the hub can stop forwarding and lock us out. A change of owner
// must be noticed, however it comes about, and a single node must not be able
// to cause a false alarm.
func TestChangeOfHubOwnerIsReported(t *testing.T) {
	thief := mustAddr(t, "0x000000000000000000000000000000000000bad0")
	if selPendingOwner != [4]byte{0xe3, 0x0c, 0x39, 0x78} { // cast sig "pendingOwner()"
		t.Fatalf("selector %x", selPendingOwner)
	}
	set := func(h *harness, f func(c *fakeChain)) {
		h.chain.mu.Lock()
		f(h.chain)
		h.chain.mu.Unlock()
	}
	t.Run("taken over", func(t *testing.T) {
		h := newHarness(t)
		h.run(6 * time.Minute)
		if h.alerts.find("hub_owner:") != nil || h.alerts.find("hub_pending_owner:") != nil {
			t.Fatalf("nothing has changed: %+v", h.alerts.alerts)
		}
		set(h, func(c *fakeChain) { c.pendingOwner = thief })
		h.run(6 * time.Minute)
		if a := h.alerts.find("hub_pending_owner:"); a == nil || !a.Critical || !strings.Contains(strings.Join(a.Lines, " "), thief.Hex()) {
			t.Fatalf("the offer went unnoticed: %+v", a)
		}
		old := h.chain.owner
		set(h, func(c *fakeChain) { c.owner, c.pendingOwner = thief, Address{} })
		h.run(6 * time.Minute)
		a := h.alerts.find("hub_owner:")
		if a == nil || !a.Critical {
			t.Fatalf("the takeover went unnoticed: %+v", a)
		}
		if text := strings.Join(a.Lines, " "); !strings.Contains(text, thief.Hex()) || !strings.Contains(text, old.Hex()) {
			t.Fatalf("the alert must name both owners: %q", text)
		}
	})
	t.Run("offer withdrawn", func(t *testing.T) {
		h := newHarness(t, withChain(func(c *fakeChain) { c.pendingOwner = mustAddr(t, "0x00000000000000000000000000000000000000a1") }))
		h.run(6 * time.Minute)
		set(h, func(c *fakeChain) { c.pendingOwner = Address{} })
		h.run(6 * time.Minute)
		if a := h.alerts.find("hub_pending_owner:"); a == nil || !strings.Contains(a.Title, "撤回") {
			t.Fatalf("the withdrawal went unnoticed: %+v", a)
		}
	})
	t.Run("offer accepted", func(t *testing.T) {
		mine := mustAddr(t, "0x00000000000000000000000000000000000000a1")
		h := newHarness(t, withChain(func(c *fakeChain) { c.pendingOwner = mine }))
		h.run(6 * time.Minute)
		set(h, func(c *fakeChain) { c.owner, c.pendingOwner = mine, Address{} })
		h.run(6 * time.Minute)
		if h.alerts.find("hub_owner:") == nil || h.alerts.find("hub_pending_owner:") != nil {
			t.Fatalf("one alert about the new owner is enough: %+v", h.alerts.alerts)
		}
	})
	t.Run("after a check that saw no contract", func(t *testing.T) {
		h := newHarness(t)
		h.run(6 * time.Minute)
		set(h, func(c *fakeChain) { c.hubDeployed = false })
		h.run(6 * time.Minute)
		set(h, func(c *fakeChain) { c.hubDeployed, c.owner = true, thief })
		h.run(6 * time.Minute)
		if h.alerts.find("hub_owner:") == nil {
			t.Fatal("the previous owner was forgotten")
		}
	})
	t.Run("while only one node answers", func(t *testing.T) {
		h := newHarness(t)
		h.run(6 * time.Minute)
		h.b.set(func(n *fakeNode) { n.down = true })
		set(h, func(c *fakeChain) { c.owner = thief })
		h.run(11 * time.Minute)
		if h.alerts.find("hub_owner:") != nil {
			t.Fatal("one node is not enough for this alarm")
		}
		h.b.set(func(n *fakeNode) { n.down = false })
		h.run(11 * time.Minute)
		if h.alerts.find("hub_owner:") == nil {
			t.Fatal("the change was forgotten while the second node was away")
		}
	})
	t.Run("one node lies", func(t *testing.T) {
		h := newHarness(t)
		h.addNode()
		h.run(6 * time.Minute)
		h.a.set(func(n *fakeNode) { n.ownerSays = thief })
		h.run(11 * time.Minute)
		if a := h.alerts.find("hub_owner:"); a != nil {
			t.Fatalf("false alarm: %+v", a)
		}
	})
}
