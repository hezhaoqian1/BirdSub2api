package cryptodeposit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RPCError is an error object returned by a node (as opposed to a transport
// failure).
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

// isRangeLimit reports whether a node refused eth_getLogs because the block
// span (or result) is larger than its plan allows. Free nodes word this in
// many ways; measured examples: "ranges over 100 blocks are not supported on
// free plan", "eth_getLogs is limited to 0 - 50 blocks range", "exceed maximum
// block range 25", "limit exceeded".
func isRangeLimit(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) {
		return false
	}
	msg := strings.ToLower(re.Message)
	if isRateLimit(msg) {
		return false
	}
	for _, needle := range []string{"range", "limit exceeded", "too many results", "more than", "response size", "query returned"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// errTooLarge means that a question has a longer answer than we read. Asking
// the same again, here or elsewhere, gives the same.
var errTooLarge = errors.New("answer too large")

// errTooLargeForAll is errTooLarge from two different providers. Only that is
// reason enough to give up on a question; one of them may be wrong, or lying.
var errTooLargeForAll = fmt.Errorf("two providers agree: %w", errTooLarge)

// isResultLimit reports whether a node refused eth_getLogs because of how much
// there is to return, not because of how many blocks were asked for.
func isResultLimit(err error) bool {
	if errors.Is(err, errTooLarge) {
		return true
	}
	var re *RPCError
	if !errors.As(err, &re) {
		return false
	}
	msg := strings.ToLower(re.Message)
	for _, needle := range []string{"too many results", "response size", "query returned", "too large"} {
		if strings.Contains(msg, needle) {
			return !isRateLimit(msg)
		}
	}
	return false
}

// isRateLimit reports whether a (lower-cased) refusal is about how often the
// node is asked, not about what it was asked. "rate limit exceeded" must not
// be read as "that span is too wide": the span would be halved down to the
// minimum for nothing, and the node asked five times as often as before.
func isRateLimit(msg string) bool {
	for _, needle := range []string{
		"rate limit", "rate-limit", "ratelimit", "rate exceeded", "too many requests", "requests per",
		"request limit", "throttl", "quota", "compute units", "capacity",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// isRevert reports whether the node says the call itself would fail. That is
// an answer, not an outage: asking another node gives the same answer.
func isRevert(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) {
		return false
	}
	msg := strings.ToLower(re.Message)
	return re.Code == 3 || strings.Contains(msg, "revert") || strings.Contains(msg, "execution")
}

func isPrivateIPLiteral(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && !isPublicIP(ip)
}

func isPublicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	// 100.64.0.0/10 is carrier-grade NAT space; hosting platforms use it for
	// their internal network, and net.IP.IsPrivate does not cover it.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xC0 == 64 {
		return false
	}
	return true
}

// endpointState is the health bookkeeping of one endpoint.
type endpointState struct {
	url       string
	cooldown  time.Time // not used before this time
	failures  int
	lastError string
	lastOK    time.Time
	maxRange  uint64 // largest eth_getLogs span this endpoint is known to accept
	rangeCap  uint64 // span it is known to refuse; not tried again while the memory is fresh
	// rangeCapAt is when rangeCap was last confirmed. A refusal can be a busy
	// moment and not the node's limit, so it is forgotten after rangeCapTTL.
	rangeCapAt time.Time
	head       uint64    // the newest block this endpoint has reported
	finalized  uint64    // the newest finalized block this endpoint has reported
	chainOK    time.Time // last time the endpoint proved it serves the pool's chain
	logsServed int       // regular log queries answered since the last second look
}

// EndpointHealth is the admin-visible view of one endpoint.
type EndpointHealth struct {
	Host      string    `json:"host"`
	Healthy   bool      `json:"healthy"`
	Failures  int       `json:"failures"`
	LastError string    `json:"last_error,omitempty"`
	LastOK    time.Time `json:"last_ok,omitempty"`
	MaxRange  uint64    `json:"max_range"`
}

const (
	// initialLogRange is accepted by every free endpoint measured (the
	// strictest allows 25 blocks).
	initialLogRange = 25
	maxLogRange     = 800
	minLogRange     = 5
	rpcTimeout      = 12 * time.Second
	rpcMaxBody      = 8 << 20
	// logsMaxBody and receiptMaxBody are enough for some 3,000 transfers.
	// Anybody can make an answer longer than that, for next to nothing, so it
	// is not read to its end. A log query is asked again for fewer blocks (see
	// Service.readTransfers). oneBlockMaxBody is for a single block, and is
	// more than one can hold: 80M gas is about 14 MiB of transfers.
	logsMaxBody     = 2 << 20
	receiptMaxBody  = 2 << 20
	oneBlockMaxBody = 32 << 20
	// rpcUserAgent names the client. Without it Go sends "Go-http-client/…",
	// which some free endpoints refuse outright (measured: HTTP 403 from one
	// behind a CDN, 200 with any explicit client name).
	rpcUserAgent = "evm-rpc-client/1.0"
	// rangeCapTTL is how long a refused eth_getLogs span is remembered.
	rangeCapTTL = 30 * time.Minute
	// chainIDRecheck is how often an endpoint has to prove its chain again.
	chainIDRecheck = 10 * time.Minute
)

// RPCPool talks to one chain through several independent endpoints. A call
// goes to the healthiest endpoint and moves on only when that one fails.
type RPCPool struct {
	chainID      uint64
	allowPrivate bool
	client       *http.Client
	now          func() time.Time

	mu        sync.Mutex
	endpoints []*endpointState
}

// NewRPCPool builds a pool. allowPrivate is for tests that talk to a local
// stub; production code passes false, which makes the pool refuse to connect
// to anything but public addresses even if a host name resolves to one.
func NewRPCPool(chainID uint64, endpoints []string, allowPrivate bool) *RPCPool {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip == nil || !isPublicIP(ip) {
				return fmt.Errorf("refusing to connect to non-public address %s", host)
			}
			return nil
		}
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: rpcTimeout,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		Proxy:                 nil,
	}
	p := &RPCPool{
		chainID:      chainID,
		allowPrivate: allowPrivate,
		client: &http.Client{
			Transport: transport,
			Timeout:   rpcTimeout,
			// A node has no business redirecting a JSON-RPC POST.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
	p.SetEndpoints(endpoints)
	return p
}

// SetEndpoints replaces the endpoint list, keeping the health record of the
// ones that stay.
func (p *RPCPool) SetEndpoints(endpoints []string) (changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed = len(endpoints) != len(p.endpoints)
	old := map[string]*endpointState{}
	for i, e := range p.endpoints {
		old[e.url] = e
		if !changed && endpoints[i] != e.url {
			changed = true
		}
	}
	if !changed {
		return false
	}
	next := make([]*endpointState, 0, len(endpoints))
	for _, u := range endpoints {
		if st, ok := old[u]; ok {
			next = append(next, st)
			continue
		}
		next = append(next, &endpointState{url: u, maxRange: initialLogRange})
	}
	p.endpoints = next
	return true
}

// Endpoints returns the URLs in preference order: healthy ones first.
func (p *RPCPool) Endpoints() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	var ready, cooling []string
	for _, e := range p.endpoints {
		if now.Before(e.cooldown) {
			cooling = append(cooling, e.url)
		} else {
			ready = append(ready, e.url)
		}
	}
	return append(ready, cooling...)
}

// Health reports every endpoint without exposing paths or keys.
func (p *RPCPool) Health() []EndpointHealth {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	out := make([]EndpointHealth, 0, len(p.endpoints))
	for _, e := range p.endpoints {
		out = append(out, EndpointHealth{
			Host: redactURL(e.url), Healthy: !now.Before(e.cooldown), Failures: e.failures,
			LastError: e.lastError, LastOK: e.lastOK, MaxRange: e.maxRange,
		})
	}
	return out
}

func (p *RPCPool) state(url string) *endpointState {
	for _, e := range p.endpoints {
		if e.url == url {
			return e
		}
	}
	return nil
}

func (p *RPCPool) markOK(url string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.state(url); e != nil {
		e.failures, e.lastError, e.lastOK, e.cooldown = 0, "", p.now(), time.Time{}
	}
}

func (p *RPCPool) markFailed(url string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.state(url)
	if e == nil {
		return
	}
	e.failures++
	e.lastError = truncate(err.Error(), 200)
	// 5s, 10s, 20s … capped at 2 minutes.
	backoff := 5 * time.Second << min(e.failures-1, 5)
	if backoff > 2*time.Minute {
		backoff = 2 * time.Minute
	}
	e.cooldown = p.now().Add(backoff)
}

// noteFailure is markFailed for a call made with ctx. A call that was cut off
// because the pass ran out of time says nothing about the node.
func (p *RPCPool) noteFailure(ctx context.Context, url string, err error) {
	if ctx.Err() == nil {
		p.markFailed(url, err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// CallOn sends one request to one endpoint.
func (p *RPCPool) CallOn(ctx context.Context, endpoint, method string, params any, out any) error {
	return p.callOn(ctx, endpoint, method, params, out, rpcMaxBody)
}

// callOn is CallOn that reads at most maxBody bytes of the answer.
func (p *RPCPool) callOn(ctx context.Context, endpoint, method string, params any, out any, maxBody int64) error {
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: 1, Method: method, Params: params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: bad request", redactURL(endpoint))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", rpcUserAgent)
	resp, err := p.client.Do(req)
	if err != nil {
		// url.Error embeds the full URL, which may carry a key.
		return fmt.Errorf("%s: %w", redactURL(endpoint), transportError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", redactURL(endpoint), transportError(err))
	}
	if int64(len(raw)) > maxBody {
		return fmt.Errorf("%s: %w", redactURL(endpoint), errTooLarge)
	}
	var parsed rpcResponse
	if jsonErr := json.Unmarshal(raw, &parsed); jsonErr != nil {
		return fmt.Errorf("%s: HTTP %d with a non-JSON body", redactURL(endpoint), resp.StatusCode)
	}
	if parsed.Error != nil {
		return parsed.Error
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", redactURL(endpoint), resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if len(parsed.Result) == 0 {
		return fmt.Errorf("%s: empty result", redactURL(endpoint))
	}
	return json.Unmarshal(parsed.Result, out)
}

var errTimeout = errors.New("timeout")

// transportError describes a failed request without the URL.
func transportError(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errTimeout
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("cancelled")
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		return errors.New(opErr.Op + ": " + opErr.Err.Error())
	}
	return errors.New("connection failed")
}

// Call tries endpoints in preference order and returns the first answer. A
// revert is an answer and is returned at once.
func (p *RPCPool) Call(ctx context.Context, method string, params any, out any) error {
	_, err := p.callAny(ctx, method, params, out)
	return err
}

func (p *RPCPool) callAny(ctx context.Context, method string, params any, out any) (string, error) {
	endpoints := p.Endpoints()
	if len(endpoints) == 0 {
		return "", errors.New("no RPC endpoint configured")
	}
	var last error
	for _, ep := range endpoints {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err := p.verifyChain(ctx, ep); err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		err := p.CallOn(ctx, ep, method, params, out)
		if err == nil {
			p.markOK(ep)
			return ep, nil
		}
		if isRevert(err) {
			p.markOK(ep)
			return ep, err
		}
		p.noteFailure(ctx, ep, err)
		last = err
	}
	return "", last
}

// ---------------------------------------------------------------------------
// Typed calls
// ---------------------------------------------------------------------------

// BlockNumber returns the chain head as seen by the first healthy endpoint.
func (p *RPCPool) BlockNumber(ctx context.Context) (uint64, error) {
	var hexN string
	ep, err := p.callAny(ctx, "eth_blockNumber", nil, &hexN)
	if err != nil {
		return 0, err
	}
	n, err := ParseHexUint64(hexN)
	if err != nil {
		return 0, err
	}
	p.noteHead(ep, n)
	return n, nil
}

// errNoSecondHead: fewer than two providers could say where the chain is.
var errNoSecondHead = errors.New("only one provider's node says where the chain is; a second one must agree before scanning moves on")

// maxHeadSpread is how far apart two providers' heads may be before a further
// provider is asked (about 27 s of BSC blocks; answers to a slow and a fast
// node are easily ten seconds apart). A node that has stopped syncing keeps
// answering with the same block, politely and for ever.
const maxHeadSpread = 60

// AgreedHead returns the newest block that the nodes of two different
// providers have both reached, which is at least `floor` (the scanner's
// cursor). The scanner treats every block up to the head as read, so the head
// must not be one node's word: a node that is wrong about it (misconfigured,
// faulty or hostile) would move the cursor past blocks that do not exist yet,
// and deposits mined into them later would never be looked at.
//
// Normally two answers settle it. When they are far apart, one of the two is
// wrong and there is no telling which, so further providers are asked and the
// second-highest answer counts: one node that is ahead cannot push it past
// the real head, and one that is stuck cannot hold it back.
//
// A node below `floor`, or far behind the agreed head, is put on cooldown.
// When every node that answers is below the floor, the highest head seen is
// returned and the caller waits. With a single provider at or above the floor
// the answer is errNoSecondHead: nothing can be credited on one provider's
// word either.
func (p *RPCPool) AgreedHead(ctx context.Context, floor uint64) (uint64, error) {
	endpoints := p.Endpoints()
	if len(endpoints) == 0 {
		return 0, errors.New("no RPC endpoint configured")
	}
	var (
		heads   = map[string]uint64{} // provider -> its head, for providers at or above the floor
		read    = map[string]uint64{} // endpoint -> the same
		lagBest uint64
		lagging bool
		last    error
	)
	ask := func(ep string) {
		n, err := uint64(0), p.verifyChain(ctx, ep)
		if err == nil {
			n, err = p.BlockNumberOn(ctx, ep)
		}
		switch {
		case err != nil:
			p.noteFailure(ctx, ep, err)
			last = err
		case n < floor:
			p.noteFailure(ctx, ep, fmt.Errorf("lagging: at block %d, scanner is at %d", n, floor))
			lagging = true
			lagBest = max(lagBest, n)
		default:
			operator := operatorFor(ep, p.allowPrivate)
			heads[operator] = max(heads[operator], n)
			read[ep] = n
		}
	}
	// One endpoint per provider first; a provider's other endpoints only if
	// that did not settle it.
	var spare []string
	asked := map[string]bool{}
	settled := false
	for i := 0; i < len(endpoints)+len(spare) && !settled; i++ {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		var ep string
		if i < len(endpoints) {
			ep = endpoints[i]
			if operator := operatorFor(ep, p.allowPrivate); asked[operator] {
				spare = append(spare, ep)
				continue
			} else {
				asked[operator] = true
			}
		} else {
			ep = spare[i-len(endpoints)]
		}
		ask(ep)
		if first, second := topTwo(heads); len(heads) >= 2 && first-second <= maxHeadSpread {
			settled = true
		}
	}
	switch {
	case len(heads) >= 2:
		_, agreed := topTwo(heads)
		for ep, n := range read {
			if n+maxHeadSpread < agreed {
				p.markFailed(ep, fmt.Errorf("lagging: at block %d, others are at %d", n, agreed))
			} else {
				p.markOK(ep)
			}
		}
		return agreed, nil
	case len(heads) == 1:
		for ep := range read {
			p.markOK(ep)
		}
		return 0, errNoSecondHead
	case lagging:
		return lagBest, nil
	}
	return 0, last
}

func topTwo(heads map[string]uint64) (first, second uint64) {
	for _, n := range heads {
		switch {
		case n > first:
			first, second = n, first
		case n > second:
			second = n
		}
	}
	return first, second
}

// BlockNumberOn returns the head as seen by one specific endpoint.
func (p *RPCPool) BlockNumberOn(ctx context.Context, endpoint string) (uint64, error) {
	var hexN string
	if err := p.CallOn(ctx, endpoint, "eth_blockNumber", nil, &hexN); err != nil {
		return 0, err
	}
	n, err := ParseHexUint64(hexN)
	if err != nil {
		return 0, err
	}
	p.noteHead(endpoint, n)
	return n, nil
}

func (p *RPCPool) noteHead(url string, n uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.state(url); e != nil {
		e.head = n
	}
}

func (p *RPCPool) headSeen(url string) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.state(url); e != nil {
		return e.head
	}
	return 0
}

// highestHeadSeen is the newest block any endpoint of this pool has reported.
// It is one node's word and must not decide what counts as scanned.
func (p *RPCPool) highestHeadSeen() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var best uint64
	for _, e := range p.endpoints {
		best = max(best, e.head)
	}
	return best
}

// verifyChain makes sure an endpoint serves this pool's chain before it is
// asked anything else, and remembers the answer for chainIDRecheck. A URL
// pasted for another network answers every question plausibly (a block
// number, an empty list of logs), so nothing it says may be used: its higher
// block number alone would carry the scanner past blocks nobody has read.
func (p *RPCPool) verifyChain(ctx context.Context, endpoint string) error {
	p.mu.Lock()
	e := p.state(endpoint)
	fresh := e != nil && !e.chainOK.IsZero() && p.now().Sub(e.chainOK) < chainIDRecheck
	p.mu.Unlock()
	if fresh {
		return nil
	}
	id, err := p.ChainIDOn(ctx, endpoint)
	if err != nil {
		return err
	}
	if id != p.chainID {
		return fmt.Errorf("%s answers for chain %d, not %d", redactURL(endpoint), id, p.chainID)
	}
	p.mu.Lock()
	if e := p.state(endpoint); e != nil {
		e.chainOK = p.now()
	}
	p.mu.Unlock()
	return nil
}

// ChainIDOn asks one endpoint which chain it serves.
func (p *RPCPool) ChainIDOn(ctx context.Context, endpoint string) (uint64, error) {
	var hexN string
	if err := p.CallOn(ctx, endpoint, "eth_chainId", nil, &hexN); err != nil {
		return 0, err
	}
	return ParseHexUint64(hexN)
}

// RPCLog is one event log as returned by eth_getLogs or inside a receipt.
type RPCLog struct {
	Address     string   `json:"address"`
	Topics      []string `json:"topics"`
	Data        string   `json:"data"`
	BlockNumber string   `json:"blockNumber"`
	BlockHash   string   `json:"blockHash"`
	TxHash      string   `json:"transactionHash"`
	LogIndex    string   `json:"logIndex"`
	Removed     bool     `json:"removed"`
}

// RPCReceipt is the part of a transaction receipt this package reads.
type RPCReceipt struct {
	Status            string   `json:"status"`
	BlockNumber       string   `json:"blockNumber"`
	BlockHash         string   `json:"blockHash"`
	TxHash            string   `json:"transactionHash"`
	GasUsed           string   `json:"gasUsed"`
	EffectiveGasPrice string   `json:"effectiveGasPrice"`
	Logs              []RPCLog `json:"logs"`
}

type logFilter struct {
	FromBlock string `json:"fromBlock"`
	ToBlock   string `json:"toBlock"`
	Address   string `json:"address"`
	Topics    []any  `json:"topics"`
}

// TransferLogs returns the token's Transfer logs in [from, to] whose recipient
// is one of the given addresses. It splits the span to fit what the endpoint
// accepts and learns each endpoint's limit as it goes.
func (p *RPCPool) TransferLogs(ctx context.Context, token Address, recipients []Address, from, to uint64) ([]RPCLog, error) {
	return p.transferLogs(ctx, false, token, recipients, from, to)
}

var errNoOtherProvider = errors.New("no node of another provider is configured")

// SecondTransferLogs is TransferLogs answered by another provider than the one
// the regular scan has been relying on: asking the same node twice would only
// repeat its mistake.
func (p *RPCPool) SecondTransferLogs(ctx context.Context, token Address, recipients []Address, from, to uint64) ([]RPCLog, error) {
	return p.transferLogs(ctx, true, token, recipients, from, to)
}

// otherProviders lists the endpoints, in preference order, without those of
// the provider that has answered most of the regular log queries lately. If
// this instance has not made any, that is the preferred one.
func (p *RPCPool) otherProviders() []string {
	endpoints := p.Endpoints()
	if len(endpoints) == 0 {
		return nil
	}
	p.mu.Lock()
	served := map[string]int{}
	for _, e := range p.endpoints {
		served[operatorFor(e.url, p.allowPrivate)] += e.logsServed
	}
	p.mu.Unlock()
	regular := operatorFor(endpoints[0], p.allowPrivate)
	for _, ep := range endpoints {
		if operator := operatorFor(ep, p.allowPrivate); served[operator] > served[regular] {
			regular = operator
		}
	}
	var others []string
	for _, ep := range endpoints {
		if operatorFor(ep, p.allowPrivate) != regular {
			others = append(others, ep)
		}
	}
	return others
}

// secondLookDone starts the count for the next second look.
func (p *RPCPool) secondLookDone() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.endpoints {
		e.logsServed = 0
	}
}

func (p *RPCPool) transferLogs(ctx context.Context, second bool, token Address, recipients []Address, from, to uint64) ([]RPCLog, error) {
	if len(recipients) == 0 || from > to {
		return nil, nil
	}
	topics := make([]string, len(recipients))
	for i, r := range recipients {
		topics[i] = AddressWord(r).Hex()
	}
	var all []RPCLog
	for start := from; start <= to; {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		logs, end, err := p.transferLogsChunk(ctx, second, token, topics, start, to)
		if err != nil {
			return nil, err
		}
		all = append(all, logs...)
		start = end + 1
	}
	return all, nil
}

// logRefusal is an endpoint that called the answer up to block `end` too large.
type logRefusal struct {
	endpoint string
	end      uint64
}

func (p *RPCPool) transferLogsChunk(ctx context.Context, second bool, token Address, recipientTopics []string, start, to uint64) ([]RPCLog, uint64, error) {
	var last error
	var tooLarge []logRefusal
	endpoints := p.Endpoints()
	if second {
		if endpoints = p.otherProviders(); len(endpoints) == 0 {
			return nil, 0, errNoOtherProvider
		}
	}
	for _, ep := range endpoints {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		if err := p.verifyChain(ctx, ep); err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		span := p.rangeFor(ep)
		for {
			end := start + span - 1
			if end > to {
				end = to
			}
			// An endpoint that has not reached `end` yet would answer with
			// fewer logs than exist, and the scanner would move past blocks
			// nobody looked at. Only ask endpoints known to be that far.
			if p.headSeen(ep) < end {
				if _, err := p.BlockNumberOn(ctx, ep); err != nil {
					p.noteFailure(ctx, ep, err)
					last = err
					break
				}
				if p.headSeen(ep) < end {
					last = fmt.Errorf("%s has not reached block %d yet", redactURL(ep), end)
					break
				}
			}
			filter := logFilter{
				FromBlock: HexUint64(start), ToBlock: HexUint64(end), Address: token.Lower(),
				Topics: []any{topicTransfer.Hex(), nil, recipientTopics},
			}
			maxBody := int64(logsMaxBody)
			if start == end {
				maxBody = oneBlockMaxBody
			}
			var logs []RPCLog
			err := p.callOn(ctx, ep, "eth_getLogs", []any{filter}, &logs, maxBody)
			if err == nil {
				for _, r := range tooLarge {
					if r.end <= end {
						p.noteFailure(ctx, r.endpoint, errTooLarge) // it was not
					}
				}
				p.markOK(ep)
				p.noteRangeOK(ep, span, to-start+1 > span)
				if !second {
					p.noteLogsServed(ep)
				}
				return logs, end, nil
			}
			if isRangeLimit(err) && span > minLogRange {
				p.noteRangeRefused(ep, span)
				span = p.rangeFor(ep)
				continue
			}
			// Some nodes do not refuse a span that is too long for them, they
			// just never finish. Ask them for less next time, or every
			// further query would time out the same way.
			if asked := end - start + 1; errors.Is(err, errTimeout) && ctx.Err() == nil && asked > initialLogRange {
				p.noteRangeRefused(ep, asked)
			}
			if isResultLimit(err) {
				// No reason to avoid this node: it may be right.
				for _, r := range tooLarge {
					if operatorFor(r.endpoint, p.allowPrivate) != operatorFor(ep, p.allowPrivate) {
						return nil, 0, errTooLargeForAll
					}
				}
				tooLarge = append(tooLarge, logRefusal{ep, end})
				break
			}
			p.noteFailure(ctx, ep, err)
			last = err
			break
		}
	}
	switch {
	case len(tooLarge) > 0:
		return nil, 0, errTooLarge // whatever failed elsewhere, asking for less may work
	case last == nil:
		last = errors.New("no RPC endpoint configured")
	}
	return nil, 0, last
}

// probeLogSpan is the block span of a probe query: what one scanner pass
// covers on a chain with sub-second blocks.
const probeLogSpan = 12

// ProbeLogsOn asks one endpoint the kind of question the scanner asks: the
// token's transfers to `recipients` addresses over the last few blocks. Free
// endpoints differ a lot here (some switch eth_getLogs off, some cap the
// address list), and an endpoint that cannot answer this can confirm deposits
// but cannot find them. It does not touch the endpoint's health record.
func (p *RPCPool) ProbeLogsOn(ctx context.Context, endpoint string, token Address, recipients int, head uint64) error {
	topics := make([]string, recipients)
	for i := range topics {
		var a Address
		digest := Keccak256([]byte(fmt.Sprintf("cryptodeposit:probe:%d", i)))
		copy(a[:], digest[12:])
		topics[i] = AddressWord(a).Hex()
	}
	// Stay a couple of blocks behind the head: load-balanced endpoints answer
	// from nodes that are not all equally far along.
	to := head
	if to > 2 {
		to -= 2
	}
	from := uint64(0)
	if to >= probeLogSpan {
		from = to - probeLogSpan + 1
	}
	filter := logFilter{
		FromBlock: HexUint64(from), ToBlock: HexUint64(to), Address: token.Lower(),
		Topics: []any{topicTransfer.Hex(), nil, topics},
	}
	var logs []RPCLog
	return p.CallOn(ctx, endpoint, "eth_getLogs", []any{filter}, &logs)
}

func (p *RPCPool) rangeFor(url string) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.state(url); e != nil && e.maxRange >= minLogRange {
		return e.maxRange
	}
	return initialLogRange
}

func (p *RPCPool) noteLogsServed(url string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.state(url); e != nil {
		e.logsServed++
	}
}

// noteRangeOK widens an endpoint's span while the scanner is behind, so
// catching up after downtime does not crawl at 25 blocks per request.
func (p *RPCPool) noteRangeOK(url string, span uint64, behind bool) {
	if !behind {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.state(url)
	if e == nil || e.maxRange != span {
		return
	}
	next := span * 2
	if next > maxLogRange {
		next = maxLogRange
	}
	if e.rangeCap > 0 && p.now().Sub(e.rangeCapAt) > rangeCapTTL {
		e.rangeCap = 0 // long enough ago: find out again what the node accepts
	}
	if e.rangeCap > 0 && next >= e.rangeCap {
		return
	}
	e.maxRange = next
}

func (p *RPCPool) noteRangeRefused(url string, span uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.state(url)
	if e == nil {
		return
	}
	if e.rangeCap == 0 || span < e.rangeCap {
		e.rangeCap = span
	}
	e.rangeCapAt = p.now()
	next := span / 2
	if next < minLogRange {
		next = minLogRange
	}
	e.maxRange = next
}

// FinalOn reports whether one endpoint considers `block` finalized: voted for
// by two thirds of the validators and therefore not replaceable any more. A
// number of confirmations alone does not say that. One BSC validator produces
// eight blocks in a row, so 15 confirmations can be the work of two.
func (p *RPCPool) FinalOn(ctx context.Context, endpoint string, block uint64) (bool, error) {
	p.mu.Lock()
	e := p.state(endpoint)
	known := e != nil && e.finalized >= block
	p.mu.Unlock()
	if known {
		return true, nil
	}
	var header struct {
		Number string `json:"number"`
	}
	if err := p.CallOn(ctx, endpoint, "eth_getBlockByNumber", []any{"finalized", false}, &header); err != nil {
		return false, err
	}
	n, err := ParseHexUint64(header.Number)
	if err != nil {
		return false, fmt.Errorf("%s: no finalized block: %w", redactURL(endpoint), err)
	}
	p.mu.Lock()
	if e := p.state(endpoint); e != nil {
		e.finalized = max(e.finalized, n)
	}
	p.mu.Unlock()
	return n >= block, nil
}

// ReceiptOn fetches a receipt from one endpoint. A nil receipt with a nil
// error means the endpoint does not know the transaction.
func (p *RPCPool) ReceiptOn(ctx context.Context, endpoint string, txHash Hash) (*RPCReceipt, error) {
	var raw json.RawMessage
	if err := p.callOn(ctx, endpoint, "eth_getTransactionReceipt", []any{txHash.Hex()}, &raw, receiptMaxBody); err != nil {
		if strings.Contains(err.Error(), "empty result") {
			return nil, nil
		}
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var r RPCReceipt
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: malformed receipt", redactURL(endpoint))
	}
	return &r, nil
}

// Receipt fetches a receipt from the first endpoint that has it. A nil
// receipt with a nil error means at least one endpoint answered and none of
// those that answered knows the transaction. It is an error only when no
// endpoint answered at all: one broken node must not turn "not found" into
// "cannot tell".
func (p *RPCPool) Receipt(ctx context.Context, txHash Hash) (*RPCReceipt, error) {
	r, _, err := p.receiptFromAll(ctx, txHash)
	return r, err
}

// receiptFromAll is Receipt plus unknownEverywhere: true when every endpoint
// answered and none of them knows the transaction.
func (p *RPCPool) receiptFromAll(ctx context.Context, txHash Hash) (r *RPCReceipt, unknownEverywhere bool, err error) {
	var last error
	asked, answered := 0, 0
	for _, ep := range p.Endpoints() {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		asked++
		if err := p.verifyChain(ctx, ep); err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		got, err := p.ReceiptOn(ctx, ep, txHash)
		if err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		p.markOK(ep)
		if got != nil {
			return got, false, nil
		}
		answered++ // this node may simply lag; ask the next one
	}
	if answered == 0 {
		if last == nil {
			last = errors.New("no RPC endpoint configured")
		}
		return nil, false, last
	}
	return nil, answered == asked, nil
}

type callMsg struct {
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	Data string `json:"data"`
}

// EthCall runs a read-only contract call.
func (p *RPCPool) EthCall(ctx context.Context, to Address, data []byte) ([]byte, error) {
	var out string
	if err := p.Call(ctx, "eth_call", []any{callMsg{To: to.Lower(), Data: HexBytes(data)}, "latest"}, &out); err != nil {
		return nil, err
	}
	return ParseHexBytes(out)
}

// CodeSize returns the size of the code at an address.
func (p *RPCPool) CodeSize(ctx context.Context, addr Address) (int, error) {
	var out string
	if err := p.Call(ctx, "eth_getCode", []any{addr.Lower(), "latest"}, &out); err != nil {
		return 0, err
	}
	b, err := ParseHexBytes(out)
	return len(b), err
}

// AgreedWord reads one word from a contract and returns it once two different
// providers have given the same answer. It is for answers that lead to an
// alarm, or to money being booked as moved: one lagging or lying node must not
// be enough for either.
func (p *RPCPool) AgreedWord(ctx context.Context, to Address, data []byte, block string) (Hash, error) {
	msg := callMsg{To: to.Lower(), Data: HexBytes(data)}
	saidBy := map[Hash]map[string]bool{}
	var last error
	for _, ep := range p.Endpoints() {
		if ctx.Err() != nil {
			return Hash{}, ctx.Err()
		}
		var out string
		err := p.verifyChain(ctx, ep)
		if err == nil {
			err = p.CallOn(ctx, ep, "eth_call", []any{msg, block}, &out)
		}
		var w Hash
		if err == nil {
			var raw []byte
			if raw, err = ParseHexBytes(out); err == nil {
				w, err = wordAt(raw, 0)
			}
		}
		if err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		p.markOK(ep)
		if saidBy[w] == nil {
			saidBy[w] = map[string]bool{}
		}
		saidBy[w][operatorFor(ep, p.allowPrivate)] = true
		if len(saidBy[w]) >= 2 {
			return w, nil
		}
	}
	if last == nil {
		last = errors.New("no two providers agree")
	}
	return Hash{}, last
}

// TokenBalanceAt returns balanceOf(holder) as of one specific block. An
// endpoint that has not reached that block (or has already dropped its
// state) cannot answer and is skipped, so the result is never a stale view
// from a lagging node.
func (p *RPCPool) TokenBalanceAt(ctx context.Context, token, holder Address, block uint64) (*big.Int, error) {
	msg := callMsg{To: token.Lower(), Data: HexBytes(EncodeCall(selBalanceOf, AddressWord(holder)))}
	var last error
	for _, ep := range p.Endpoints() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var out string
		err := p.verifyChain(ctx, ep)
		if err == nil {
			err = p.CallOn(ctx, ep, "eth_call", []any{msg, HexUint64(block)}, &out)
		}
		if err == nil {
			var raw []byte
			if raw, err = ParseHexBytes(out); err == nil {
				var w Hash
				if w, err = wordAt(raw, 0); err == nil {
					p.markOK(ep)
					return wordBig(w), nil
				}
			}
			err = fmt.Errorf("%s: no balance for block %d", redactURL(ep), block)
		}
		p.noteFailure(ctx, ep, err)
		last = err
	}
	if last == nil {
		last = errors.New("no RPC endpoint configured")
	}
	return nil, last
}

// NativeBalance returns an account's native-coin balance in wei.
func (p *RPCPool) NativeBalance(ctx context.Context, addr Address) (*big.Int, error) {
	var out string
	if err := p.Call(ctx, "eth_getBalance", []any{addr.Lower(), "latest"}, &out); err != nil {
		return nil, err
	}
	return ParseHexBig(out)
}

// GasPrice returns the node's suggested gas price in wei.
func (p *RPCPool) GasPrice(ctx context.Context) (*big.Int, error) {
	var out string
	if err := p.Call(ctx, "eth_gasPrice", nil, &out); err != nil {
		return nil, err
	}
	return ParseHexBig(out)
}

// EstimateGas estimates a transaction; a revert comes back as an RPCError.
func (p *RPCPool) EstimateGas(ctx context.Context, from, to Address, data []byte) (uint64, error) {
	var out string
	msg := callMsg{From: from.Lower(), To: to.Lower(), Data: HexBytes(data)}
	if err := p.Call(ctx, "eth_estimateGas", []any{msg}, &out); err != nil {
		return 0, err
	}
	return ParseHexUint64(out)
}

// Nonce returns the account's transaction count for a block tag ("latest" or
// "pending").
func (p *RPCPool) Nonce(ctx context.Context, addr Address, tag string) (uint64, error) {
	var out string
	if err := p.Call(ctx, "eth_getTransactionCount", []any{addr.Lower(), tag}, &out); err != nil {
		return 0, err
	}
	return ParseHexUint64(out)
}

// errBroadcastUnknown: no node said yes and none said no either.
var errBroadcastUnknown = errors.New("no node answered the broadcast")

// SendRaw broadcasts a signed transaction to every endpoint that will take it
// and succeeds if at least one accepted it (or already has it). When none of
// them answered at all, the transaction may be on its way nevertheless; the
// error is errBroadcastUnknown then.
func (p *RPCPool) SendRaw(ctx context.Context, raw []byte) error {
	var last error
	accepted, refused := false, false
	for _, ep := range p.Endpoints() {
		if err := p.verifyChain(ctx, ep); err != nil {
			p.noteFailure(ctx, ep, err)
			last = err
			continue
		}
		var out string
		err := p.CallOn(ctx, ep, "eth_sendRawTransaction", []any{HexBytes(raw)}, &out)
		if err == nil || isAlreadyKnown(err) {
			accepted = true
			p.markOK(ep)
			continue
		}
		var re *RPCError
		if errors.As(err, &re) {
			// The node understood and refused; that is not an endpoint outage.
			last, refused = err, true
			continue
		}
		p.noteFailure(ctx, ep, err)
		last = err
	}
	if accepted {
		return nil
	}
	if last == nil {
		last = errors.New("no RPC endpoint configured")
	}
	if !refused {
		return fmt.Errorf("%w: %v", errBroadcastUnknown, last)
	}
	return last
}

func isAlreadyKnown(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) {
		return false
	}
	msg := strings.ToLower(re.Message)
	return strings.Contains(msg, "already known") || strings.Contains(msg, "known transaction") ||
		strings.Contains(msg, "already imported")
}
