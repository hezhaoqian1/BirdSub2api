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
	for _, needle := range []string{"range", "limit exceeded", "too many results", "more than", "response size", "query returned"} {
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
	rangeCap  uint64 // span it is known to refuse; never try this much again
	head      uint64 // the newest block this endpoint has reported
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
	// rpcUserAgent names the client. Without it Go sends "Go-http-client/…",
	// which some free endpoints refuse outright (measured: HTTP 403 from one
	// behind a CDN, 200 with any explicit client name).
	rpcUserAgent = "evm-rpc-client/1.0"
)

// RPCPool talks to one chain through several independent endpoints. A call
// goes to the healthiest endpoint and moves on only when that one fails.
type RPCPool struct {
	chainID uint64
	client  *http.Client
	now     func() time.Time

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
		chainID: chainID,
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
		return fmt.Errorf("%s: %s", redactURL(endpoint), transportMessage(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, rpcMaxBody+1))
	if err != nil {
		return fmt.Errorf("%s: read response: %s", redactURL(endpoint), transportMessage(err))
	}
	if len(raw) > rpcMaxBody {
		return fmt.Errorf("%s: response too large", redactURL(endpoint))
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

func transportMessage(err error) string {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		return opErr.Op + ": " + opErr.Err.Error()
	}
	return "connection failed"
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
		err := p.CallOn(ctx, ep, method, params, out)
		if err == nil {
			p.markOK(ep)
			return ep, nil
		}
		if isRevert(err) {
			p.markOK(ep)
			return ep, err
		}
		p.markFailed(ep, err)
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

// HeadAtLeast returns the chain head from the first endpoint that has reached
// block `floor` (the scanner's cursor). An endpoint that is behind it is a
// lagging node: it is put on cooldown and the next one is asked. When every
// endpoint is behind, the highest head seen is returned.
func (p *RPCPool) HeadAtLeast(ctx context.Context, floor uint64) (uint64, error) {
	endpoints := p.Endpoints()
	if len(endpoints) == 0 {
		return 0, errors.New("no RPC endpoint configured")
	}
	var (
		best     uint64
		answered bool
		last     error
	)
	for _, ep := range endpoints {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		n, err := p.BlockNumberOn(ctx, ep)
		if err != nil {
			p.markFailed(ep, err)
			last = err
			continue
		}
		if n >= floor {
			p.markOK(ep)
			return n, nil
		}
		p.markFailed(ep, fmt.Errorf("lagging: at block %d, scanner is at %d", n, floor))
		answered = true
		if n > best {
			best = n
		}
	}
	if answered {
		return best, nil
	}
	return 0, last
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
		logs, end, err := p.transferLogsChunk(ctx, token, topics, start, to)
		if err != nil {
			return nil, err
		}
		all = append(all, logs...)
		start = end + 1
	}
	return all, nil
}

func (p *RPCPool) transferLogsChunk(ctx context.Context, token Address, recipientTopics []string, start, to uint64) ([]RPCLog, uint64, error) {
	var last error
	for _, ep := range p.Endpoints() {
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
					p.markFailed(ep, err)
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
			var logs []RPCLog
			err := p.CallOn(ctx, ep, "eth_getLogs", []any{filter}, &logs)
			if err == nil {
				p.markOK(ep)
				p.noteRangeOK(ep, span, to-start+1 > span)
				return logs, end, nil
			}
			if isRangeLimit(err) && span > minLogRange {
				p.noteRangeRefused(ep, span)
				span = p.rangeFor(ep)
				continue
			}
			p.markFailed(ep, err)
			last = err
			break
		}
	}
	if last == nil {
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
	next := span / 2
	if next < minLogRange {
		next = minLogRange
	}
	e.maxRange = next
}

// ReceiptOn fetches a receipt from one endpoint. A nil receipt with a nil
// error means the endpoint does not know the transaction.
func (p *RPCPool) ReceiptOn(ctx context.Context, endpoint string, txHash Hash) (*RPCReceipt, error) {
	var raw json.RawMessage
	if err := p.CallOn(ctx, endpoint, "eth_getTransactionReceipt", []any{txHash.Hex()}, &raw); err != nil {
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

// Receipt fetches a receipt from the first endpoint that answers.
func (p *RPCPool) Receipt(ctx context.Context, txHash Hash) (*RPCReceipt, error) {
	var last error
	for _, ep := range p.Endpoints() {
		r, err := p.ReceiptOn(ctx, ep, txHash)
		if err == nil {
			p.markOK(ep)
			if r != nil {
				return r, nil
			}
			continue // this node may simply lag; ask the next one
		}
		p.markFailed(ep, err)
		last = err
	}
	return nil, last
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

// TokenBalance returns balanceOf(holder) of an ERC-20 token.
func (p *RPCPool) TokenBalance(ctx context.Context, token, holder Address) (*big.Int, error) {
	out, err := p.EthCall(ctx, token, EncodeCall(selBalanceOf, AddressWord(holder)))
	if err != nil {
		return nil, err
	}
	w, err := wordAt(out, 0)
	if err != nil {
		return nil, err
	}
	return wordBig(w), nil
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

// SendRaw broadcasts a signed transaction to every endpoint that will take it
// and succeeds if at least one accepted it (or already has it).
func (p *RPCPool) SendRaw(ctx context.Context, raw []byte) error {
	var last error
	accepted := false
	for _, ep := range p.Endpoints() {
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
			last = err
			continue
		}
		p.markFailed(ep, err)
		last = err
	}
	if accepted {
		return nil
	}
	if last == nil {
		last = errors.New("no RPC endpoint configured")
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
