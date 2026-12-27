package cryptodeposit

import (
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// Attacks that cost next to nothing and used to stop deposits for everybody,
// and lies of a single provider that used to do lasting damage.

// onBothStores runs a test on the in-memory store and, if there is one, on a
// real database: most of these rules live in SQL.
func onBothStores(t *testing.T, test func(t *testing.T, h *harness)) {
	t.Run("memory", func(t *testing.T) { test(t, newHarness(t)) })
	t.Run("postgres", func(t *testing.T) { test(t, newHarnessOn(t, NewPGStore(openTestPG(t)), time.Now())) })
}

func wantBalance(t *testing.T, h *harness, userID int64, want string) {
	t.Helper()
	if got := h.orders.balanceOf(userID); got != want {
		t.Fatalf("balance of user %d is %s, want %s", userID, got, want)
	}
}

// flood puts n transfers to one address into one new block.
func (h *harness) flood(to Address, n int, amount *big.Int) {
	h.chain.mu.Lock()
	defer h.chain.mu.Unlock()
	h.chain.head++
	tx := Keccak256([]byte("flood"))
	for i := range n {
		h.chain.logs = append(h.chain.logs, transferLog(h.usdt.Contract, h.payer, to, amount, h.chain.head, h.chain.blockHash(h.chain.head), tx, i))
	}
}

// Whatever is sent to one deposit address, all others keep working, and so
// does that one.
func TestFloodOfTransfersDoesNotStopTheScanner(t *testing.T) {
	for name, amount := range map[string]*big.Int{"empty transfers": big.NewInt(0), "one unit each": big.NewInt(1)} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			victim, honest := h.address(7), h.address(8)
			h.tick()
			h.pay(victim, "10")
			h.flood(victim, 23_000, amount) // as much as fits in a block of 80M gas
			h.pay(honest, "100")
			h.run(time.Minute)
			wantBalance(t, h, 8, "665.00")
			wantBalance(t, h, 7, "66.50")
			if n := len(h.store.allDeposits()); n != 2 {
				t.Fatalf("%d rows for two deposits", n)
			}
			if a := h.alerts.find("address_flooded:"); a != nil {
				t.Fatalf("nothing had to be skipped: %+v", a)
			}
			if st := h.store.states[ChainBSC]; h.chain.head-st.Second > 400 {
				t.Fatalf("the second look is stuck at %d of %d", st.Second, h.chain.head)
			}
		})
	}
}

// If no node returns the flooded block, that address loses that block. Nobody
// else loses anything, and the operator is told.
func TestBlockNoNodeCanReturnIsSkippedForOneAddressOnly(t *testing.T) {
	h := newHarness(t)
	victim, honest := h.address(7), h.address(8)
	h.tick()
	for _, n := range []*fakeNode{h.a, h.b} {
		n.set(func(n *fakeNode) { n.maxResults = 1000 })
	}
	h.flood(victim, 1500, big.NewInt(0))
	h.pay(honest, "100")
	h.run(time.Minute)
	wantBalance(t, h, 8, "665.00")
	if a := h.alerts.find("address_flooded:"); a == nil || !a.Critical {
		t.Fatalf("a skipped block must be reported: %+v", a)
	}
}

// A full block of transfers spread over several addresses costs a handful of
// questions, not one per address.
func TestFloodCostsFewQuestions(t *testing.T) {
	h := newHarness(t)
	var flooded []Address
	for user := range int64(150) {
		if a := h.address(100 + user); user%20 == 0 {
			flooded = append(flooded, a)
		}
	}
	honest := h.address(8)
	h.run(time.Minute)
	asked := func() int { return h.a.count("eth_getLogs") + h.b.count("eth_getLogs") }
	before := asked()
	for _, a := range flooded {
		h.flood(a, 23_000/len(flooded), big.NewInt(0))
		h.chain.mu.Lock()
		h.chain.head-- // all of it in one block
		h.chain.mu.Unlock()
	}
	h.chain.mine(1)
	h.pay(honest, "100")
	h.confirm()
	wantBalance(t, h, 8, "665.00")
	if n := asked() - before; n > 60 {
		t.Fatalf("%d log queries for one flooded block", n)
	}
}

// "Too much to return" is only believed when two providers say so.
func TestOneNodeCannotMakeTheScannerSkipBlocks(t *testing.T) {
	t.Run("while the other is away", func(t *testing.T) {
		h := newHarness(t)
		addr := h.address(7)
		h.addNode().set(func(n *fakeNode) { n.logsOff = true })
		h.tick()
		h.a.set(func(n *fakeNode) { n.tooMany = true })
		h.b.set(func(n *fakeNode) { n.down = true })
		h.pay(addr, "100")
		h.run(2 * time.Minute)
		h.b.set(func(n *fakeNode) { n.down = false })
		h.run(5 * time.Minute)
		wantBalance(t, h, 7, "665.00")
		if a := h.alerts.find("address_flooded:"); a != nil {
			t.Fatalf("false alarm: %+v", a)
		}
	})
	t.Run("while the other works", func(t *testing.T) {
		h := newHarness(t)
		addr := h.address(7)
		h.tick()
		h.a.set(func(n *fakeNode) { n.tooMany = true })
		h.pay(addr, "100")
		h.run(10 * time.Minute)
		wantBalance(t, h, 7, "665.00")
		if a := h.alerts.find("address_flooded:"); a != nil {
			t.Fatalf("false alarm: %+v", a)
		}
	})
}

// bloat appends logs to a transaction until no node's receipt can be read.
func (h *harness) bloat(tx Hash) {
	h.chain.mu.Lock()
	defer h.chain.mu.Unlock()
	r := h.chain.receipts[tx]
	junk := RPCLog{Address: h.payer.Lower(), Topics: []string{}, Data: "0x", BlockNumber: r.BlockNumber, BlockHash: r.BlockHash, TxHash: r.TxHash}
	for i := range 12_000 { // some 3 MiB
		junk.LogIndex = HexUint64(uint64(1000 + i))
		r.Logs = append(r.Logs, junk)
	}
}

// One transaction with 250 deposits and a receipt too large to read.
func TestUnreadableTransactionDoesNotHoldUpOthers(t *testing.T) {
	onBothStores(t, func(t *testing.T, h *harness) {
		attacker, honest := h.address(7), h.address(8)
		h.tick()
		tx := h.pay(attacker, "1")
		h.chain.mu.Lock()
		for i := range 249 {
			lg := h.chain.receipts[tx].Logs[0]
			lg.LogIndex = HexUint64(uint64(10 + i))
			h.chain.receipts[tx].Logs = append(h.chain.receipts[tx].Logs, lg)
			h.chain.logs = append(h.chain.logs, lg)
		}
		h.chain.mu.Unlock()
		h.bloat(tx)
		h.pay(honest, "100")
		h.confirm()
		wantBalance(t, h, 8, "665.00")
		if a := h.alerts.find("unreadable:"); a == nil || !a.Critical {
			t.Fatalf("money that cannot be credited must be reported: %+v", a)
		}
		if n := h.a.count("eth_getTransactionReceipt") + h.b.count("eth_getTransactionReceipt"); n > 6 {
			t.Fatalf("%d receipts fetched for two transactions", n)
		}
		h.run(2 * time.Minute)
		asked := h.a.count("eth_getTransactionReceipt") + h.b.count("eth_getTransactionReceipt")
		h.run(10 * time.Minute)
		if more := h.a.count("eth_getTransactionReceipt") + h.b.count("eth_getTransactionReceipt") - asked; more != 0 {
			t.Fatalf("the transaction is still fetched: %d times in ten minutes", more)
		}
		wantBalance(t, h, 7, "0.00")
	})
}

// Users take turns: many deposits of one do not delay the only one of another,
// and one that keeps failing comes after those that do not.
func TestUsersTakeTurnsWhenConfirming(t *testing.T) {
	onBothStores(t, func(t *testing.T, h *harness) {
		busy, other := h.address(7), h.address(8)
		h.tick()
		first := Keccak256([]byte{0})
		for i, to := range []Address{busy, busy, busy, busy, busy, other} {
			user := int64(7)
			if to == other {
				user = 8
			}
			if _, err := h.svc.store.UpsertDeposit(h.ctx(), Deposit{
				Chain: ChainBSC, TxHash: Keccak256([]byte{byte(i)}), BlockNumber: h.chain.head, TokenSymbol: "USDT",
				TokenContract: h.usdt.Contract, From: h.payer, To: to, UserID: user, AmountRaw: tokens(t, "1"), Amount: decimal.NewFromInt(1),
			}); err != nil {
				t.Fatal(err)
			}
		}
		order := func() (users []int64, rows []Deposit) {
			rows, err := h.svc.store.DepositsToConfirm(h.ctx(), ChainBSC, h.chain.head, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range rows {
				users = append(users, d.UserID)
			}
			return users, rows
		}
		users, rows := order()
		if !slices.Equal(users, []int64{7, 8, 7, 7, 7, 7}) || rows[0].TxHash != first {
			t.Fatalf("order %v", users)
		}
		id := rows[0].ID
		for range confirmTries - 1 {
			if err := h.svc.store.NoteDepositFailure(h.ctx(), id, "no"); err != nil {
				t.Fatal(err)
			}
		}
		if users, rows = order(); !slices.Equal(users, []int64{7, 8, 7, 7, 7, 7}) || rows[5].ID != id {
			t.Fatalf("a deposit that keeps failing must come last: %v %d", users, rows[5].ID)
		}
		if err := h.svc.store.NoteDepositFailure(h.ctx(), id, "no"); err != nil {
			t.Fatal(err)
		}
		if users, _ = order(); len(users) != 5 {
			t.Fatalf("checked again without a pause: %v", users)
		}
		if rows, err := h.svc.store.DepositsToConfirm(h.ctx(), ChainBSC, rows[0].BlockNumber-1, 200); err != nil || len(rows) != 0 {
			t.Fatalf("deposits that are too young: %d %v", len(rows), err)
		}
	})
}

// The first report of a transfer may be wrong. The right one replaces it.
func TestWrongFirstReportDoesNotBlockTheRealDeposit(t *testing.T) {
	for name, said := range map[string]string{"larger": "990", "smaller, but valid": "50", "below the minimum": "0.5"} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, h *harness) {
				addr := h.address(7)
				h.tick()
				h.addNode()
				h.a.set(func(n *fakeNode) {
					n.tamper = func(lg RPCLog) RPCLog {
						var w Hash
						tokens(t, said).FillBytes(w[:])
						lg.Data = w.Hex()
						return lg
					}
				})
				h.pay(addr, "100")
				h.confirm()
				wantBalance(t, h, 7, "0.00")
				h.a.set(func(n *fakeNode) { n.tamper = nil })
				h.run(3 * time.Minute)
				wantBalance(t, h, 7, "665.00")
				if h.orders.count() != 1 {
					t.Fatalf("%d orders", h.orders.count())
				}
			})
		})
	}
}

// Numbers no chain has: they cannot be stored, and must not be tried.
func TestImpossibleNumbersFromOneNodeAreIgnored(t *testing.T) {
	onBothStores(t, func(t *testing.T, h *harness) {
		victim, honest := h.address(7), h.address(8)
		h.tick()
		h.addNode()
		h.chain.mine(5)
		h.a.forge(h.usdt.Contract, h.payer, victim, new(big.Int).Lsh(big.NewInt(1), 255))
		tx := h.a.forge(h.usdt.Contract, h.payer, victim, tokens(t, "5"))
		h.a.set(func(n *fakeNode) {
			n.forgedLogs = n.forgedLogs[:1]
			n.forgedReceipts[tx].BlockNumber = "0x8000000000000000"
			n.forgedReceipts[tx].Logs[0].BlockNumber = "0x8000000000000000"
		})
		if res, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex()); err != nil || res.Status != LookupNoTransfer {
			t.Fatalf("lookup: %+v %v", res, err)
		}
		h.pay(honest, "100")
		h.run(time.Minute)
		h.pay(honest, "100")
		h.run(time.Minute)
		wantBalance(t, h, 8, "1330.00")
		if _, _, err := h.svc.AdminDeposits(h.ctx(), DepositFilter{}, 1, 20); err != nil {
			t.Fatalf("the admin list is broken: %v", err)
		}
	})
}

// A provider vouches for its own forgeries for ever. The others outvote it.
func TestForgedDepositsAreClosed(t *testing.T) {
	h := newHarness(t)
	attacker, honest := h.address(7), h.address(8)
	h.addNode()
	h.tick()
	h.chain.mine(3)
	for range 30 {
		h.a.forge(h.usdt.Contract, h.payer, attacker, tokens(t, "5"))
	}
	h.chain.mine(6)
	h.tick()
	h.pay(honest, "100")
	h.run(time.Minute)
	wantBalance(t, h, 8, "665.00")
	h.run(25 * time.Minute)
	for _, d := range h.store.allDeposits() {
		if d.UserID == 7 && d.Status != StatusDropped {
			t.Fatalf("still %s after 25 minutes: %s", d.Status, d.LastError)
		}
	}
	wantBalance(t, h, 7, "0.00")
}

// After some days most nodes no longer know a transaction. That must not close
// a real deposit that is found late.
func TestOldDepositIsNotOutvotedByForgetfulNodes(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	c := h.addNode()
	h.tick()
	tx := h.pay(addr, "100")
	for _, n := range []*fakeNode{h.b, c} {
		n.set(func(n *fakeNode) { n.hidden[tx] = true })
	}
	h.chain.mine(receiptsKept + 100)
	if _, err := h.svc.LookupTx(h.ctx(), 7, tx.Hex()); err != nil {
		t.Fatal(err)
	}
	h.run(30 * time.Minute)
	if d := h.onlyDeposit(); d.Status != StatusConfirming {
		t.Fatalf("%s: %s", d.Status, d.LastError)
	}
	if h.alerts.find("stuck:") == nil {
		t.Fatal("somebody has to look at it")
	}
}

// --- forwarding ---------------------------------------------------------------

func TestOneNodeCannotDeclareAnAddressEmpty(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.addNode()
	h.a.set(func(n *fakeNode) { n.zeroBalances = true })
	h.pay(addr, "5000")
	h.confirm()
	h.run(5 * time.Minute)
	if got := h.treasuryBalance(); got != "5000" {
		t.Fatalf("treasury holds %s", got)
	}
	if d := h.onlyDeposit(); !d.Swept || d.SweepID == nil {
		t.Fatalf("%+v", d)
	}
}

func TestOneNodeCannotDeclareAForwardingDone(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.confirm()
	for i := 0; i < 20 && h.broadcasts() == 0; i++ {
		h.later(30 * time.Second)
	}
	sweeps := h.store.sweeps
	if len(sweeps) != 1 {
		t.Fatalf("%d sweeps", len(sweeps))
	}
	// In truth it was reverted; only the first node claims that it worked.
	h.chain.mu.Lock()
	real := h.chain.receipts[sweeps[0].TxHash]
	claim := *real
	failed := *real
	failed.Status, failed.Logs = "0x0", nil
	h.chain.receipts[sweeps[0].TxHash] = &failed
	h.chain.mu.Unlock()
	h.a.set(func(n *fakeNode) { n.forgedReceipts[sweeps[0].TxHash] = &claim })
	h.run(2 * time.Minute)
	if d := h.onlyDeposit(); d.Swept {
		t.Fatal("booked as forwarded on the word of one node")
	}
	h.addNode()
	h.run(time.Minute)
	if h.alerts.find("sweep_reverted:") == nil {
		t.Fatal("two nodes agree that it failed: that settles it")
	}
}

// A transfer in the sweep's own block may have come after it.
func TestDepositInTheBlockOfTheSweepIsForwardedToo(t *testing.T) {
	h := newHarness(t)
	addr := h.address(7)
	h.pay(addr, "10")
	h.confirm()
	for i := 0; i < 20 && h.broadcasts() == 0; i++ {
		h.later(30 * time.Second)
	}
	h.chain.mu.Lock()
	h.chain.head-- // depositTx mines a block: make it the sweep's
	h.chain.depositTx(Keccak256([]byte("same block")), h.usdt.Contract, h.payer, addr, tokens(t, "700"))
	h.chain.mu.Unlock()
	h.chain.mine(40)
	h.later(20 * time.Second) // credited in the same pass that settles the sweep
	h.run(30 * time.Minute)
	if got := h.treasuryBalance(); got != "710" {
		t.Fatalf("treasury holds %s, the rest was forgotten", got)
	}
}

// If only one node ever shows the outcome of a forwarding, the others go on
// after a while, and the balance decides what became of this one.
func TestUnsettledForwardingDoesNotBlockTheNext(t *testing.T) {
	h := newHarness(t, withChain(func(c *fakeChain) { c.holdTxs = true }))
	h.addNode()
	creditedDeposit(t, h, 7, "10")
	h.later(sweepPlanInterval + time.Second)
	tx, err := decodeSignedTx(h.chain.broadcast[0], 56)
	if err != nil {
		t.Fatal(err)
	}
	h.a.set(func(n *fakeNode) {
		n.forgedReceipts[tx.Hash] = &RPCReceipt{
			Status: "0x1", BlockNumber: HexUint64(h.chain.head), BlockHash: h.chain.blockHash(h.chain.head).Hex(),
			TxHash: tx.Hash.Hex(), GasUsed: "0xd9a0", EffectiveGasPrice: "0x2faf080",
		}
	})
	h.run(40 * time.Minute)
	if s := h.store.allSweeps(); len(s) != 1 || s[0].Status != SweepSent {
		t.Fatalf("given up too early: %+v", s)
	}
	if h.alerts.find("sweep_unsettled:") == nil {
		t.Fatal("nobody was told")
	}
	h.run(10 * time.Minute)
	if s := h.store.allSweeps(); len(s) != 1 || s[0].Status != SweepFailed || h.onlyDeposit().Swept {
		t.Fatalf("still waiting: %+v", s)
	}
	// In truth it went through later. The balance shows that.
	h.chain.mu.Lock()
	h.chain.holdTxs = false
	h.chain.mu.Unlock()
	h.chain.minePending()
	h.pay(h.address(8), "20")
	h.run(40 * time.Minute)
	if got := h.treasuryBalance(); got != "30" {
		t.Fatalf("treasury holds %s", got)
	}
	for _, d := range h.store.allDeposits() {
		if !d.Swept {
			t.Fatalf("deposit of user %d is not booked as forwarded", d.UserID)
		}
	}
}
