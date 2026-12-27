package cryptodeposit

import (
	"math/big"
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
			wantAlert: "sweep_paused:",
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
	// One request, one round: a later deposit waits for the next request.
	creditedDeposit(t, h, 8, "10")
	h.later(time.Minute)
	if h.broadcasts() != 1 {
		t.Fatalf("broadcasts %d", h.broadcasts())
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
