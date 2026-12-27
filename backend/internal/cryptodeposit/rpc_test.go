package cryptodeposit

import (
	"context"
	"errors"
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

// A node that is asked too often says "rate limit exceeded". That is not a
// statement about how wide a span it accepts.
func TestRateLimitIsNotMistakenForARangeLimit(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 1)
	bsc, _ := LookupChain(ChainBSC)
	usdt, _ := bsc.Token("USDT")
	to := mustAddr(t, "0x00000000000000000000000000000000000000a1")
	start := chain.head + 1
	chain.mine(4000)
	pool := NewRPCPool(56, urls, true)
	if _, err := pool.TransferLogs(context.Background(), usdt.Contract, []Address{to}, start, chain.head); err != nil {
		t.Fatal(err)
	}
	learnt := pool.Health()[0].MaxRange
	if learnt != maxLogRange {
		t.Fatalf("test setup: the pool should have learnt the full span, has %d", learnt)
	}
	nodes[0].set(func(n *fakeNode) { n.logLimited = true; n.logSpans = nil })
	if _, err := pool.TransferLogs(context.Background(), usdt.Contract, []Address{to}, start, chain.head); err == nil {
		t.Fatal("want the rate limit reported")
	}
	if got := pool.Health()[0].MaxRange; got != learnt {
		t.Fatalf("a rate limit shrank the span from %d to %d", learnt, got)
	}
	nodes[0].mu.Lock()
	asked := len(nodes[0].logSpans)
	nodes[0].mu.Unlock()
	if asked != 1 {
		t.Fatalf("a rate-limited node was asked %d times in a row", asked)
	}
}

// What a node refused once is not held against it for ever.
func TestRefusedSpanIsTriedAgainLater(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 1)
	bsc, _ := LookupChain(ChainBSC)
	usdt, _ := bsc.Token("USDT")
	to := mustAddr(t, "0x00000000000000000000000000000000000000a1")
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	pool := NewRPCPool(56, urls, true)
	pool.now = clock.Now
	scan := func() uint64 {
		t.Helper()
		start := chain.head + 1
		chain.mine(4000)
		if _, err := pool.TransferLogs(context.Background(), usdt.Contract, []Address{to}, start, chain.head); err != nil {
			t.Fatal(err)
		}
		return pool.Health()[0].MaxRange
	}
	nodes[0].set(func(n *fakeNode) { n.maxRange = 100 })
	if got := scan(); got != 100 {
		t.Fatalf("with a 100-block limit the pool settled on %d", got)
	}
	// The node's limit is lifted, but the refusal is still fresh.
	nodes[0].set(func(n *fakeNode) { n.maxRange = 0 })
	if got := scan(); got != 100 {
		t.Fatalf("retried a span refused a moment ago: %d", got)
	}
	clock.Advance(rangeCapTTL + time.Minute)
	if got := scan(); got != maxLogRange {
		t.Fatalf("half an hour later the pool is still stuck at %d", got)
	}
}

func TestAgreedHeadNeedsTwoProviders(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 3)
	pool := NewRPCPool(56, urls, true)
	ctx := context.Background()

	// Two agree: the lower of the two is what both have reached.
	nodes[0].set(func(n *fakeNode) { n.ahead = 7 })
	if head, err := pool.AgreedHead(ctx, chain.head); err != nil || head != chain.head {
		t.Fatalf("head %d (chain %d), %v", head, chain.head, err)
	}
	// A node on another network is not asked for its block number at all.
	nodes[1].set(func(n *fakeNode) { n.down = true })
	fresh := NewRPCPool(56, urls, true)
	nodes[2].set(func(n *fakeNode) { n.chainID = 97; n.ahead = 1_000_000 })
	if _, err := fresh.AgreedHead(ctx, chain.head); !errors.Is(err, errNoSecondHead) {
		t.Fatalf("want errNoSecondHead with one usable provider, got %v", err)
	}
	if n := nodes[2].count("eth_blockNumber"); n != 0 {
		t.Fatalf("a node of another network was asked for the head %d times", n)
	}
	// Everyone behind the floor: report how far the best one is, as a head
	// the caller will see is too old.
	nodes[1].set(func(n *fakeNode) { n.down = false })
	nodes[2].set(func(n *fakeNode) { n.chainID = 0; n.ahead = 0 })
	nodes[0].set(func(n *fakeNode) { n.ahead = 0 })
	behind := NewRPCPool(56, urls, true)
	if head, err := behind.AgreedHead(ctx, chain.head+10); err != nil || head != chain.head {
		t.Fatalf("all behind: head %d, %v", head, err)
	}
}

// Far apart answers mean one of them is wrong: a third provider decides, and
// neither a node that is stuck nor one that is ahead gets its way.
func TestAgreedHeadWithOneNodeFarOff(t *testing.T) {
	ctx := context.Background()
	for name, setUp := range map[string]func(*fakeNode){
		"stuck": func(n *fakeNode) { n.stoppedAt = 900 },
		"ahead": func(n *fakeNode) { n.ahead = 5000 },
	} {
		for odd := range 3 {
			chain, nodes, urls := testChainAndNodes(t, 3)
			nodes[odd].set(setUp)
			pool := NewRPCPool(56, urls, true)
			head, err := pool.AgreedHead(ctx, 800)
			if err != nil || head != chain.head {
				t.Fatalf("%s node at position %d: head %d of %d, %v", name, odd, head, chain.head, err)
			}
			before := nodes[odd].count("eth_blockNumber")
			if _, err := pool.AgreedHead(ctx, 800); err != nil {
				t.Fatal(err)
			}
			if name == "stuck" && nodes[odd].count("eth_blockNumber") != before {
				t.Fatalf("position %d: the stuck node was asked again at once", odd)
			}
		}
	}
	// In the normal case two answers are enough.
	_, nodes, urls := testChainAndNodes(t, 3)
	nodes[1].set(func(n *fakeNode) { n.lag = 9 })
	if _, err := NewRPCPool(56, urls, true).AgreedHead(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if n := nodes[2].count("eth_blockNumber"); n != 0 {
		t.Fatalf("a third provider was asked %d times for no reason", n)
	}
}

// A node that never finishes long queries is asked for shorter ones, and is
// not tried with a long one again on every occasion.
func TestTransferLogsLearnsFromTimeouts(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 1)
	nodes[0].set(func(n *fakeNode) { n.chokesAbove = 200 })
	pool := NewRPCPool(56, urls, true)
	pool.client.Timeout = 150 * time.Millisecond
	read := func() error {
		_, err := pool.TransferLogs(context.Background(), chain.hub, []Address{chain.owner}, 1, 1000)
		return err
	}
	if err := read(); !errors.Is(err, errTimeout) {
		t.Fatalf("test setup: want a timeout on the first long query, got %v", err)
	}
	for range 5 {
		if err := read(); err != nil {
			t.Fatal(err)
		}
	}
	long := 0
	for _, span := range nodes[0].logSpans {
		if span > 200 {
			long++
		}
	}
	if long != 1 {
		t.Fatalf("%d queries over more blocks than the node can do: %v", long, nodes[0].logSpans)
	}
}

// Our own time limit says nothing about the node that was being asked.
func TestRunningOutOfTimeIsNotTheNodesFault(t *testing.T) {
	chain, nodes, urls := testChainAndNodes(t, 1)
	nodes[0].set(func(n *fakeNode) { n.delay = 200 * time.Millisecond })
	pool := NewRPCPool(56, urls, true)
	if _, err := pool.AgreedHead(context.Background(), 0); !errors.Is(err, errNoSecondHead) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := pool.TransferLogs(ctx, chain.hub, []Address{chain.owner}, 990, 1000); err == nil {
		t.Fatal("test setup: the query should have been cut off")
	}
	if h := pool.Health()[0]; !h.Healthy || h.Failures != 0 {
		t.Fatalf("the node was blamed: %+v", h)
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
	for _, msg := range []string{
		"rate limit exceeded",
		"Rate limit exceeded, retry in 10s",
		"Too Many Requests",
		"daily request limit exceeded for this key",
		"more than 25 requests per second",
		"Your app has exceeded its compute units per second capacity",
		"request throttled",
		"monthly quota exceeded",
	} {
		if isRangeLimit(&RPCError{Code: -32005, Message: msg}) {
			t.Errorf("a rate limit was taken for a range limit: %q", msg)
		}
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
