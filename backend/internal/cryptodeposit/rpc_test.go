package cryptodeposit

import (
	"context"
	"math/big"
	"strings"
	"testing"
	"time"
)

func testChainAndNodes(t *testing.T, n int) (*fakeChain, []*fakeNode, []string) {
	t.Helper()
	v := loadCreate2Vectors(t)
	chain := newFakeChain(mustAddr(t, v.Hub), mustAddr(t, v.Treasury), mustAddr(t, v.Owner), mustHash(t, v.InitCodeHash))
	nodes := make([]*fakeNode, n)
	urls := make([]string, n)
	for i := range nodes {
		nodes[i] = newFakeNode(t, chain)
		urls[i] = nodes[i].url()
	}
	return chain, nodes, urls
}

func TestPoolFailsOverAndRestsTheBrokenNode(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 2)
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	pool := NewRPCPool(56, urls, true)
	pool.now = clock.Now
	nodes[0].set(func(n *fakeNode) { n.down = true })

	head, err := pool.BlockNumber(context.Background())
	if err != nil || head != chain.head {
		t.Fatalf("head %d, %v", head, err)
	}
	if got := pool.Endpoints(); got[0] != urls[1] {
		t.Fatalf("the failed node should be asked last: %v", got)
	}
	before := nodes[0].count("eth_blockNumber")
	for range 5 {
		if _, err := pool.BlockNumber(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if nodes[0].count("eth_blockNumber") != before {
		t.Fatal("kept hammering a node that is on cooldown")
	}
	health := pool.Health()
	if health[0].Healthy || health[0].Failures != 1 || !health[1].Healthy {
		t.Fatalf("health: %+v", health)
	}

	nodes[0].set(func(n *fakeNode) { n.down = false })
	clock.Advance(10 * time.Second)
	if got := pool.Endpoints(); got[0] != urls[0] {
		t.Fatalf("after the cooldown the node is tried again first: %v", got)
	}
}

func TestPoolReportsWhenEveryNodeIsDown(t *testing.T) {
	_, nodes, urls := testChainAndNodes(t, 2)
	for _, n := range nodes {
		n.set(func(n *fakeNode) { n.down = true })
	}
	pool := NewRPCPool(56, urls, true)
	if _, err := pool.BlockNumber(context.Background()); err == nil {
		t.Fatal("no error although every node is down")
	}
}

func TestPoolRefusesPrivateAddressesInProduction(t *testing.T) {
	_, nodes, urls := testChainAndNodes(t, 1)
	pool := NewRPCPool(56, urls, false) // production mode; the stub is on 127.0.0.1
	_, err := pool.BlockNumber(context.Background())
	if err == nil {
		t.Fatal("connected to a loopback address")
	}
	if nodes[0].count("eth_blockNumber") != 0 {
		t.Fatal("the request reached the private address")
	}
}

func TestTransferLogsLearnsEachNodesRangeLimit(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 1)
	bsc, _ := LookupChain(ChainBSC)
	usdt, _ := bsc.Token("USDT")
	to := mustAddr(t, "0x00000000000000000000000000000000000000a1")
	other := mustAddr(t, "0x00000000000000000000000000000000000000b2")
	start := chain.head + 1
	var want int
	for i := range 40 {
		chain.mine(50)
		chain.deposit(usdt.Contract, other, to, big.NewInt(int64(i+1)))
		chain.deposit(usdt.Contract, to, other, big.NewInt(1)) // not to a watched address
		want++
	}
	pool := NewRPCPool(56, urls, true)
	if _, err := pool.BlockNumber(context.Background()); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		logs, err := pool.TransferLogs(context.Background(), usdt.Contract, []Address{to}, start, chain.head)
		if err != nil {
			t.Fatal(err)
		}
		return len(logs)
	}

	// No limit: the span grows while there is a backlog.
	if got := count(); got != want {
		t.Fatalf("got %d logs, want %d", got, want)
	}
	nodes[0].mu.Lock()
	var widest uint64
	for _, s := range nodes[0].logSpans {
		widest = max(widest, s)
	}
	nodes[0].logSpans = nil
	nodes[0].mu.Unlock()
	if widest <= initialLogRange || widest > maxLogRange {
		t.Fatalf("widest span %d: should grow beyond %d and stay within %d", widest, initialLogRange, maxLogRange)
	}

	// The node now allows only 10 blocks: every log is still returned.
	nodes[0].set(func(n *fakeNode) { n.maxRange = 10 })
	if got := count(); got != want {
		t.Fatalf("with a 10-block limit got %d logs, want %d", got, want)
	}
	nodes[0].mu.Lock()
	refused := 0
	for _, s := range nodes[0].logSpans {
		if s > 10 {
			refused++
		}
	}
	nodes[0].mu.Unlock()
	if refused > 12 {
		t.Fatalf("%d requests over the limit: the pool keeps retrying spans the node already refused", refused)
	}
}

func TestTransferLogsSkipsANodeThatIsBehind(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 2)
	bsc, _ := LookupChain(ChainBSC)
	usdt, _ := bsc.Token("USDT")
	to := mustAddr(t, "0x00000000000000000000000000000000000000a1")
	nodes[0].set(func(n *fakeNode) { n.lag = 30 })
	chain.mine(10)
	chain.deposit(usdt.Contract, to, to, big.NewInt(5))
	pool := NewRPCPool(56, urls, true)
	logs, err := pool.TransferLogs(context.Background(), usdt.Contract, []Address{to}, chain.head-5, chain.head)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs %d, %v", len(logs), err)
	}
	if nodes[0].count("eth_getLogs") != 0 {
		t.Fatal("asked a lagging node for logs it cannot have")
	}
	// With only the lagging node there is no honest answer: report it.
	lonely := NewRPCPool(56, urls[:1], true)
	if _, err := lonely.TransferLogs(context.Background(), usdt.Contract, []Address{to}, chain.head-5, chain.head); err == nil {
		t.Fatal("returned an incomplete log list without an error")
	}
}

func TestErrorClassification(t *testing.T) {
	for _, msg := range []string{
		"ranges over 100 blocks are not supported on free plan",
		"eth_getLogs is limited to 0 - 50 blocks range",
		"exceed maximum block range 25",
		"limit exceeded",
		"query returned more than 10000 results",
	} {
		if !isRangeLimit(&RPCError{Code: -32000, Message: msg}) {
			t.Errorf("not recognised as a range limit: %q", msg)
		}
	}
	if isRangeLimit(&RPCError{Code: -32000, Message: "header not found"}) {
		t.Error("an unrelated error was taken for a range limit")
	}
	if !isRevert(&RPCError{Code: 3, Message: "execution reverted"}) || isRevert(&RPCError{Code: -32005, Message: "rate limited"}) {
		t.Error("revert classification is wrong")
	}
	if !isAlreadyKnown(&RPCError{Code: -32000, Message: "already known"}) {
		t.Error("'already known' must count as accepted")
	}
}

func TestCallErrorsDoNotLeakThePath(t *testing.T) {
	_, nodes, urls := testChainAndNodes(t, 1)
	nodes[0].set(func(n *fakeNode) { n.down = true })
	const secret = "SECRET-NODE-KEY"
	pool := NewRPCPool(56, []string{urls[0] + "/v3/" + secret}, true)
	_, err := pool.BlockNumber(context.Background())
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the path or was nil: %v", err)
	}
	for _, h := range pool.Health() {
		if strings.Contains(h.Host, secret) || strings.Contains(h.LastError, secret) {
			t.Fatalf("health leaked the path: %+v", h)
		}
	}
}
