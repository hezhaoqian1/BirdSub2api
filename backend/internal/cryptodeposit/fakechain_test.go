package cryptodeposit

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// fakeChain is a small EVM chain: blocks, an ERC-20 ledger, the deposit hub's
// read functions, and just enough transaction execution to run sweepERC20.
// Several fakeNodes serve the same chain, each with its own faults, which is
// how the tests model "one node lies" or "one node lags".
type fakeChain struct {
	mu sync.Mutex

	chainID      uint64
	head         uint64
	fork         map[uint64]int // block -> fork counter, changed by reorg()
	hub          Address
	hubDeployed  bool
	treasury     Address
	owner        Address
	initCodeHash Hash
	paused       bool
	operators    map[Address]bool
	enforce      bool
	allowed      map[Address]bool
	balances     map[Address]map[Address]*big.Int // token -> holder -> amount
	native       map[Address]*big.Int
	nonces       map[Address]uint64
	gasPrice     *big.Int
	gasEstimate  uint64
	logs         []RPCLog
	receipts     map[Hash]*RPCReceipt
	txSeq        int
	holdTxs      bool // broadcast transactions stay pending
	pending      [][]byte
	broadcast    [][]byte
	revertSweeps bool
}

func newFakeChain(hub, treasury, owner Address, initCodeHash Hash) *fakeChain {
	return &fakeChain{
		chainID: 56, head: 1000, fork: map[uint64]int{},
		hub: hub, hubDeployed: true, treasury: treasury, owner: owner, initCodeHash: initCodeHash,
		operators: map[Address]bool{}, enforce: true, allowed: map[Address]bool{},
		balances: map[Address]map[Address]*big.Int{}, native: map[Address]*big.Int{}, nonces: map[Address]uint64{},
		gasPrice: big.NewInt(50_000_000), gasEstimate: 433_767, // 0.05 gwei; measured first-sweep gas
		receipts: map[Hash]*RPCReceipt{},
	}
}

func (c *fakeChain) blockHash(n uint64) Hash {
	return Keccak256([]byte(fmt.Sprintf("block:%d:%d", n, c.fork[n])))
}

func (c *fakeChain) balance(token, holder Address) *big.Int {
	if c.balances[token] == nil {
		c.balances[token] = map[Address]*big.Int{}
	}
	if c.balances[token][holder] == nil {
		c.balances[token][holder] = new(big.Int)
	}
	return c.balances[token][holder]
}

func (c *fakeChain) tokenBalance(token, holder Address) *big.Int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return new(big.Int).Set(c.balance(token, holder))
}

func (c *fakeChain) mine(n uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.head += n
}

func transferLog(token, from, to Address, amount *big.Int, block uint64, blockHash, txHash Hash, logIndex int) RPCLog {
	var data Hash
	amount.FillBytes(data[:])
	return RPCLog{
		Address: token.Lower(), Topics: []string{topicTransfer.Hex(), AddressWord(from).Hex(), AddressWord(to).Hex()},
		Data: data.Hex(), BlockNumber: HexUint64(block), BlockHash: blockHash.Hex(), TxHash: txHash.Hex(),
		LogIndex: HexUint64(uint64(logIndex)),
	}
}

// deposit mines a block holding one token transfer and returns its hash.
func (c *fakeChain) deposit(token, from, to Address, amount *big.Int) Hash {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.txSeq++
	return c.depositTx(Keccak256([]byte("tx:"+strconv.Itoa(c.txSeq))), token, from, to, amount)
}

// redeposit mines the same transaction again (what happens after a reorg).
func (c *fakeChain) redeposit(txHash Hash, token, from, to Address, amount *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.depositTx(txHash, token, from, to, amount)
}

func (c *fakeChain) depositTx(txHash Hash, token, from, to Address, amount *big.Int) Hash {
	c.head++
	lg := transferLog(token, from, to, amount, c.head, c.blockHash(c.head), txHash, 3)
	c.logs = append(c.logs, lg)
	c.receipts[txHash] = &RPCReceipt{
		Status: "0x1", BlockNumber: lg.BlockNumber, BlockHash: lg.BlockHash, TxHash: txHash.Hex(),
		GasUsed: "0xc350", EffectiveGasPrice: HexUint64(c.gasPrice.Uint64()), Logs: []RPCLog{lg},
	}
	c.balance(token, to).Add(c.balance(token, to), amount)
	return txHash
}

// failedTx mines a reverted transaction (no logs, status 0).
func (c *fakeChain) failedTx() Hash {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.txSeq++
	c.head++
	txHash := Keccak256([]byte("tx:" + strconv.Itoa(c.txSeq)))
	c.receipts[txHash] = &RPCReceipt{
		Status: "0x0", BlockNumber: HexUint64(c.head), BlockHash: c.blockHash(c.head).Hex(), TxHash: txHash.Hex(),
		GasUsed: "0x5208", EffectiveGasPrice: HexUint64(c.gasPrice.Uint64()),
	}
	return txHash
}

// reorg replaces every block from `from` on: their hashes change and the
// transfers and receipts they held are gone. Ledger balances are rolled back.
func (c *fakeChain) reorg(from uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := from; n <= c.head; n++ {
		c.fork[n]++
	}
	kept := c.logs[:0]
	for _, lg := range c.logs {
		n, _ := ParseHexUint64(lg.BlockNumber)
		if n < from {
			kept = append(kept, lg)
			continue
		}
		token, _ := ParseAddress(lg.Address)
		toWord, _ := ParseHash(lg.Topics[2])
		to, _ := WordAddress(toWord)
		data, _ := ParseHexBytes(lg.Data)
		c.balance(token, to).Sub(c.balance(token, to), new(big.Int).SetBytes(data))
		txHash, _ := ParseHash(lg.TxHash)
		delete(c.receipts, txHash)
	}
	c.logs = kept
}

// minePending includes every held transaction.
func (c *fakeChain) minePending() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, raw := range c.pending {
		c.execute(raw)
	}
	c.pending = nil
}

// --- transaction decoding ---------------------------------------------------

func rlpDecodeList(b []byte) ([][]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("empty")
	}
	var payload []byte
	switch {
	case b[0] >= 0xf8:
		n := int(b[0] - 0xf7)
		if len(b) < 1+n {
			return nil, errors.New("short")
		}
		size := int(new(big.Int).SetBytes(b[1 : 1+n]).Int64())
		if len(b) != 1+n+size {
			return nil, errors.New("bad list length")
		}
		payload = b[1+n:]
	case b[0] >= 0xc0:
		if len(b) != 1+int(b[0]-0xc0) {
			return nil, errors.New("bad list length")
		}
		payload = b[1:]
	default:
		return nil, errors.New("not a list")
	}
	var items [][]byte
	for len(payload) > 0 {
		switch p := payload[0]; {
		case p < 0x80:
			items, payload = append(items, payload[:1]), payload[1:]
		case p <= 0xb7:
			n := int(p - 0x80)
			if len(payload) < 1+n {
				return nil, errors.New("short string")
			}
			items, payload = append(items, payload[1:1+n]), payload[1+n:]
		case p <= 0xbf:
			ln := int(p - 0xb7)
			if len(payload) < 1+ln {
				return nil, errors.New("short string")
			}
			n := int(new(big.Int).SetBytes(payload[1 : 1+ln]).Int64())
			if len(payload) < 1+ln+n {
				return nil, errors.New("short string")
			}
			items, payload = append(items, payload[1+ln:1+ln+n]), payload[1+ln+n:]
		default:
			return nil, errors.New("nested list")
		}
	}
	return items, nil
}

type decodedTx struct {
	LegacyTx
	Sender Address
	Hash   Hash
}

// decodeSignedTx parses a signed legacy transaction and recovers its sender
// from the signature, as a real node does.
func decodeSignedTx(raw []byte, chainID uint64) (decodedTx, error) {
	var out decodedTx
	items, err := rlpDecodeList(raw)
	if err != nil {
		return out, err
	}
	if len(items) != 9 || len(items[3]) != 20 {
		return out, errors.New("not a legacy transaction")
	}
	num := func(b []byte) *big.Int { return new(big.Int).SetBytes(b) }
	out.LegacyTx = LegacyTx{
		ChainID: chainID, Nonce: num(items[0]).Uint64(), GasPrice: num(items[1]), Gas: num(items[2]).Uint64(),
		Value: num(items[4]), Data: items[5],
	}
	copy(out.To[:], items[3])
	v := num(items[6]).Uint64()
	if v != chainID*2+35 && v != chainID*2+36 {
		return out, fmt.Errorf("invalid chain id for signer (v=%d)", v)
	}
	sig := make([]byte, 65)
	sig[0] = byte(27 + (v - (chainID*2 + 35)))
	num(items[7]).FillBytes(sig[1:33])
	num(items[8]).FillBytes(sig[33:65])
	digest := out.SigningHash()
	pub, _, err := ecdsa.RecoverCompact(sig, digest[:])
	if err != nil {
		return out, fmt.Errorf("invalid signature: %w", err)
	}
	out.Sender = pubKeyAddress(pub)
	out.Hash = Keccak256(raw)
	return out, nil
}

// execute mines one transaction. Only sweepERC20 on the hub does anything.
func (c *fakeChain) execute(raw []byte) {
	tx, err := decodeSignedTx(raw, c.chainID)
	if err != nil {
		return
	}
	c.head++
	c.nonces[tx.Sender]++
	gasUsed := uint64(55_712)
	receipt := &RPCReceipt{
		Status: "0x0", BlockNumber: HexUint64(c.head), BlockHash: c.blockHash(c.head).Hex(), TxHash: tx.Hash.Hex(),
		EffectiveGasPrice: HexUint64(tx.GasPrice.Uint64()),
	}
	if c.sweepAllowed(tx) {
		var salt Hash
		copy(salt[:], tx.Data[4:36])
		tokenWord, _ := wordAt(tx.Data[4:], 1)
		token, _ := WordAddress(tokenWord)
		depositAddr := Create2Address(c.hub, salt, c.initCodeHash)
		amount := new(big.Int).Set(c.balance(token, depositAddr))
		receipt.Status = "0x1"
		if amount.Sign() > 0 {
			gasUsed = c.gasEstimate
			c.balance(token, depositAddr).SetInt64(0)
			c.balance(token, c.treasury).Add(c.balance(token, c.treasury), amount)
			var amountWord Hash
			amount.FillBytes(amountWord[:])
			treasuryWord := AddressWord(c.treasury)
			receipt.Logs = []RPCLog{
				transferLog(token, depositAddr, c.treasury, amount, c.head, c.blockHash(c.head), tx.Hash, 0),
				{
					Address: c.hub.Lower(),
					Topics:  []string{topicDepositSwept.Hex(), salt.Hex(), AddressWord(depositAddr).Hex(), AddressWord(token).Hex()},
					Data:    HexBytes(append(treasuryWord[:], amountWord[:]...)), BlockNumber: receipt.BlockNumber,
					BlockHash: receipt.BlockHash, TxHash: tx.Hash.Hex(), LogIndex: "0x1",
				},
			}
		}
	}
	receipt.GasUsed = HexUint64(gasUsed)
	fee := new(big.Int).Mul(tx.GasPrice, new(big.Int).SetUint64(gasUsed))
	if c.native[tx.Sender] != nil {
		c.native[tx.Sender].Sub(c.native[tx.Sender], fee)
	}
	c.receipts[tx.Hash] = receipt
}

func (c *fakeChain) sweepAllowed(tx decodedTx) bool {
	if c.revertSweeps || !c.hubDeployed || tx.To != c.hub || len(tx.Data) != 68 || [4]byte(tx.Data[:4]) != selSweepERC20 {
		return false
	}
	if !c.operators[tx.Sender] || c.paused {
		return false
	}
	tokenWord, _ := wordAt(tx.Data[4:], 1)
	token, err := WordAddress(tokenWord)
	return err == nil && (!c.enforce || c.allowed[token])
}

// --- nodes ------------------------------------------------------------------

// fakeNode is one RPC endpoint in front of the chain.
type fakeNode struct {
	chain  *fakeChain
	server *httptest.Server

	mu       sync.Mutex
	down     bool
	lag      uint64 // how many blocks behind the real head this node is
	maxRange uint64 // refuse eth_getLogs spans wider than this (0 = no limit)
	// maxRecipients / logsOff reproduce what free nodes do: cap the address
	// list of one eth_getLogs, or refuse the method altogether.
	maxRecipients int
	logsOff       bool
	chainID       uint64 // answer eth_chainId with this instead of the real one
	// forged logs and receipts exist only on this node.
	forgedLogs     []RPCLog
	forgedReceipts map[Hash]*RPCReceipt
	hidden         map[Hash]bool // transactions this node claims not to know
	calls          map[string]int
	logSpans       []uint64
	userAgents     map[string]bool // every User-Agent this node was sent
}

func newFakeNode(t *testing.T, chain *fakeChain) *fakeNode {
	t.Helper()
	n := &fakeNode{chain: chain, forgedReceipts: map[Hash]*RPCReceipt{}, hidden: map[Hash]bool{}, calls: map[string]int{}, userAgents: map[string]bool{}}
	n.server = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(n.server.Close)
	return n
}

func (n *fakeNode) url() string { return n.server.URL }

func (n *fakeNode) set(f func(*fakeNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f(n)
}

func (n *fakeNode) count(method string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls[method]
}

type fakeRPCError struct {
	code int
	msg  string
}

func (e *fakeRPCError) Error() string { return e.msg }

func (n *fakeNode) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage   `json:"id"`
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	n.calls[req.Method]++
	n.userAgents[r.UserAgent()] = true
	down := n.down
	n.mu.Unlock()
	if down {
		http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		return
	}
	result, err := n.handle(req.Method, req.Params)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		code := -32000
		var fe *fakeRPCError
		if errors.As(err, &fe) {
			code = fe.code
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{"code": code, "message": err.Error()}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
}

func word(h Hash) string { return h.Hex() }

func boolWord(b bool) string {
	var h Hash
	if b {
		h[31] = 1
	}
	return h.Hex()
}

func (n *fakeNode) handle(method string, params []json.RawMessage) (any, error) {
	c := n.chain
	c.mu.Lock()
	defer c.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	head := saturatingSub(c.head, n.lag)

	str := func(i int) string {
		var s string
		if i < len(params) {
			_ = json.Unmarshal(params[i], &s)
		}
		return s
	}
	switch method {
	case "eth_chainId":
		if n.chainID != 0 {
			return HexUint64(n.chainID), nil
		}
		return HexUint64(c.chainID), nil
	case "eth_blockNumber":
		return HexUint64(head), nil
	case "eth_gasPrice":
		return HexUint64(c.gasPrice.Uint64()), nil
	case "eth_getBalance":
		addr, _ := ParseAddress(str(0))
		if c.native[addr] == nil {
			return "0x0", nil
		}
		return "0x" + c.native[addr].Text(16), nil
	case "eth_getTransactionCount":
		addr, _ := ParseAddress(str(0))
		return HexUint64(c.nonces[addr]), nil
	case "eth_getCode":
		addr, _ := ParseAddress(str(0))
		if addr == c.hub && c.hubDeployed {
			return "0x6080604052", nil
		}
		return "0x", nil
	case "eth_getLogs":
		return n.getLogs(params, head)
	case "eth_getTransactionReceipt":
		txHash, err := ParseHash(str(0))
		if err != nil {
			return nil, err
		}
		if r, ok := n.forgedReceipts[txHash]; ok {
			return r, nil
		}
		r, ok := c.receipts[txHash]
		if !ok || n.hidden[txHash] {
			return nil, nil
		}
		if block, _ := ParseHexUint64(r.BlockNumber); block > head {
			return nil, nil
		}
		return r, nil
	case "eth_call", "eth_estimateGas":
		var msg struct{ From, To, Data string }
		if len(params) > 0 {
			_ = json.Unmarshal(params[0], &msg)
		}
		to, _ := ParseAddress(msg.To)
		data, _ := ParseHexBytes(msg.Data)
		if method == "eth_estimateGas" {
			from, _ := ParseAddress(msg.From)
			tx := decodedTx{LegacyTx: LegacyTx{To: to, Data: data}, Sender: from}
			if !c.sweepAllowed(tx) {
				return nil, &fakeRPCError{code: 3, msg: "execution reverted"}
			}
			return HexUint64(c.gasEstimate), nil
		}
		return n.ethCall(to, data)
	case "eth_sendRawTransaction":
		raw, err := ParseHexBytes(str(0))
		if err != nil {
			return nil, err
		}
		tx, err := decodeSignedTx(raw, c.chainID)
		if err != nil {
			return nil, err
		}
		for _, p := range c.broadcast {
			if string(p) == string(raw) {
				if _, mined := c.receipts[tx.Hash]; mined {
					return nil, errors.New("nonce too low")
				}
				return nil, errors.New("already known")
			}
		}
		if tx.Nonce != c.nonces[tx.Sender] {
			return nil, errors.New("nonce too low")
		}
		cost := new(big.Int).Mul(tx.GasPrice, new(big.Int).SetUint64(tx.Gas))
		if c.native[tx.Sender] == nil || c.native[tx.Sender].Cmp(cost) < 0 {
			return nil, errors.New("insufficient funds for gas * price + value")
		}
		c.broadcast = append(c.broadcast, raw)
		if c.holdTxs {
			c.pending = append(c.pending, raw)
		} else {
			c.execute(raw)
		}
		return tx.Hash.Hex(), nil
	}
	return nil, &fakeRPCError{code: -32601, msg: "the method " + method + " does not exist"}
}

func (n *fakeNode) ethCall(to Address, data []byte) (any, error) {
	c := n.chain
	if len(data) < 4 {
		return "0x", nil
	}
	sel := [4]byte(data[:4])
	arg := func() Hash { h, _ := wordAt(data[4:], 0); return h }
	if to == c.hub && c.hubDeployed {
		switch sel {
		case selTreasury:
			return word(AddressWord(c.treasury)), nil
		case selInitCodeHash:
			return word(c.initCodeHash), nil
		case selOwner:
			return word(AddressWord(c.owner)), nil
		case selPaused:
			return boolWord(c.paused), nil
		case selEnforceTokenAllowlist:
			return boolWord(c.enforce), nil
		case selIsOperator:
			a, _ := WordAddress(arg())
			return boolWord(c.operators[a]), nil
		case selIsTokenAllowed:
			a, _ := WordAddress(arg())
			return boolWord(c.allowed[a]), nil
		case selPredictDepositAddress:
			return word(AddressWord(Create2Address(c.hub, arg(), c.initCodeHash))), nil
		}
		return nil, &fakeRPCError{code: 3, msg: "execution reverted"}
	}
	if sel == selBalanceOf {
		holder, _ := WordAddress(arg())
		var out Hash
		c.balance(to, holder).FillBytes(out[:])
		return word(out), nil
	}
	return "0x", nil
}

func (n *fakeNode) getLogs(params []json.RawMessage, head uint64) (any, error) {
	c := n.chain
	var f struct {
		FromBlock, ToBlock, Address string
		Topics                      []json.RawMessage
	}
	if len(params) == 0 || json.Unmarshal(params[0], &f) != nil {
		return nil, errors.New("invalid filter")
	}
	from, err1 := ParseHexUint64(f.FromBlock)
	to, err2 := ParseHexUint64(f.ToBlock)
	if err1 != nil || err2 != nil || to < from {
		return nil, errors.New("invalid block range")
	}
	span := to - from + 1
	n.logSpans = append(n.logSpans, span)
	if n.logsOff {
		return nil, errors.New("limit exceeded")
	}
	if n.maxRange > 0 && span > n.maxRange {
		return nil, fmt.Errorf("exceed maximum block range %d", n.maxRange)
	}
	var topic0 string
	var recipients []string
	if len(f.Topics) == 3 {
		_ = json.Unmarshal(f.Topics[0], &topic0)
		_ = json.Unmarshal(f.Topics[2], &recipients)
	}
	if n.maxRecipients > 0 && len(recipients) > n.maxRecipients {
		return nil, errors.New("exceed max addresses or topics per search position")
	}
	wanted := map[string]bool{}
	for _, r := range recipients {
		wanted[r] = true
	}
	out := []RPCLog{}
	// A lagging node silently answers with what it has: the dangerous case.
	for _, lg := range append(append([]RPCLog(nil), c.logs...), n.forgedLogs...) {
		block, _ := ParseHexUint64(lg.BlockNumber)
		if block < from || block > to || block > head || lg.Address != f.Address {
			continue
		}
		if len(lg.Topics) != 3 || lg.Topics[0] != topic0 || !wanted[lg.Topics[2]] {
			continue
		}
		out = append(out, lg)
	}
	return out, nil
}

// forge makes this node (and only this node) report a transfer that never
// happened, with a matching receipt.
func (n *fakeNode) forge(token, from, to Address, amount *big.Int) Hash {
	c := n.chain
	c.mu.Lock()
	defer c.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	c.txSeq++
	txHash := Keccak256([]byte("forged:" + strconv.Itoa(c.txSeq)))
	lg := transferLog(token, from, to, amount, c.head, c.blockHash(c.head), txHash, 0)
	n.forgedLogs = append(n.forgedLogs, lg)
	n.forgedReceipts[txHash] = &RPCReceipt{
		Status: "0x1", BlockNumber: lg.BlockNumber, BlockHash: lg.BlockHash, TxHash: txHash.Hex(),
		GasUsed: "0xc350", EffectiveGasPrice: "0x1", Logs: []RPCLog{lg},
	}
	return txHash
}
