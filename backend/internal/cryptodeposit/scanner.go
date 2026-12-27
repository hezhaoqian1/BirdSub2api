package cryptodeposit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// ---------------------------------------------------------------------------
// Hub self-check
// ---------------------------------------------------------------------------

// Hub problem codes. The first four mean the contract on-chain is not the one
// the environment pins describe: deposit addresses must not be issued and
// nothing may be signed until that is resolved.
const (
	HubNoCode              = "no_code"
	HubTreasuryMismatch    = "treasury_mismatch"
	HubInitHashMismatch    = "init_code_hash_mismatch"
	HubDerivationMismatch  = "derivation_mismatch"
	HubOperatorUnauthorize = "operator_not_authorized"
	HubTokenNotAllowed     = "token_not_allowed"
	HubPaused              = "paused"
	HubUnreachable         = "rpc_unavailable"
)

// HubStatus is the result of comparing the on-chain hub with the pins.
type HubStatus struct {
	CheckedAt time.Time `json:"checked_at"`
	// Verified is true only when the on-chain treasury, init code hash and
	// address derivation all match the pins.
	Verified           bool     `json:"verified"`
	Problems           []string `json:"problems"`
	Treasury           string   `json:"treasury,omitempty"`
	Owner              string   `json:"owner,omitempty"`
	Paused             bool     `json:"paused"`
	OperatorAuthorized bool     `json:"operator_authorized"`
	// Sweepable is true when the operator may forward every enabled token now.
	Sweepable bool `json:"sweepable"`
}

func parseHubStatus(raw string) HubStatus {
	var h HubStatus
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &h)
	}
	return h
}

func (s *Service) dueHubCheck(chain string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, ok := s.hubChecked[chain]
	if !ok {
		return true
	}
	interval := hubCheckInterval
	if s.hubTrouble[chain] {
		interval = hubRecheckInterval
	}
	return s.now().Sub(last) >= interval
}

func (s *Service) callWord(ctx context.Context, pool *RPCPool, to Address, data []byte) (Hash, error) {
	out, err := pool.EthCall(ctx, to, data)
	if err != nil {
		return Hash{}, err
	}
	return wordAt(out, 0)
}

// checkHub compares the deployed hub with the pins and stores the verdict for
// every instance to read. A check that cannot reach the chain leaves the
// previous verdict in place.
func (s *Service) checkHub(ctx context.Context, cfg Config, chain Chain, pool *RPCPool) {
	hub := s.pins.Hub
	st := HubStatus{CheckedAt: s.now().UTC()}
	fail := func(err error) {
		slog.Warn("[CryptoDeposit] hub self-check could not reach the chain", "chain", chain.Key, "error", err)
	}

	size, err := pool.CodeSize(ctx, hub)
	if err != nil {
		fail(err)
		return
	}
	if size == 0 {
		st.Problems = append(st.Problems, HubNoCode)
		s.storeHubStatus(ctx, chain, pool, st)
		return
	}

	w, err := s.callWord(ctx, pool, hub, EncodeCall(selTreasury))
	if err != nil {
		fail(err)
		return
	}
	treasury, err := WordAddress(w)
	if err != nil || treasury != s.pins.Treasury {
		st.Problems = append(st.Problems, HubTreasuryMismatch)
	}
	st.Treasury = treasury.Hex()

	initHash, err := s.callWord(ctx, pool, hub, EncodeCall(selInitCodeHash))
	if err != nil {
		fail(err)
		return
	}
	if initHash != s.pins.InitCodeHash {
		st.Problems = append(st.Problems, HubInitHashMismatch)
	}

	// Ask the contract where it would put index 1 and compare with our own
	// arithmetic. This catches a salt-domain or hashing difference before a
	// single address is handed out.
	w, err = s.callWord(ctx, pool, hub, EncodeCall(selPredictDepositAddress, DepositSalt(1)))
	if err != nil {
		fail(err)
		return
	}
	predicted, err := WordAddress(w)
	if err != nil || predicted != DepositAddress(hub, s.pins.InitCodeHash, 1) {
		st.Problems = append(st.Problems, HubDerivationMismatch)
	}
	st.Verified = len(st.Problems) == 0

	if w, err = s.callWord(ctx, pool, hub, EncodeCall(selOwner)); err == nil {
		if owner, err := WordAddress(w); err == nil {
			st.Owner = owner.Hex()
		}
	}
	if w, err = s.callWord(ctx, pool, hub, EncodeCall(selPaused)); err == nil {
		st.Paused, _ = wordBool(w)
	}
	if st.Paused {
		st.Problems = append(st.Problems, HubPaused)
	}

	sweepable := st.Verified && !st.Paused
	if s.pins.Operator != nil {
		if w, err = s.callWord(ctx, pool, hub, EncodeCall(selIsOperator, AddressWord(s.pins.Operator.Address()))); err == nil {
			st.OperatorAuthorized, _ = wordBool(w)
		}
		if !st.OperatorAuthorized {
			st.Problems = append(st.Problems, HubOperatorUnauthorize)
			sweepable = false
		}
	} else {
		sweepable = false
	}
	enforced := true
	if w, err = s.callWord(ctx, pool, hub, EncodeCall(selEnforceTokenAllowlist)); err == nil {
		enforced, _ = wordBool(w)
	}
	if enforced {
		for _, symbol := range cfg.Chains[chain.Key].Tokens {
			token, _ := chain.Token(symbol)
			allowed := false
			if w, err = s.callWord(ctx, pool, hub, EncodeCall(selIsTokenAllowed, AddressWord(token.Contract))); err == nil {
				allowed, _ = wordBool(w)
			}
			if !allowed {
				st.Problems = append(st.Problems, HubTokenNotAllowed+":"+symbol)
				sweepable = false
			}
		}
	}
	st.Sweepable = sweepable
	s.storeHubStatus(ctx, chain, pool, st)
}

func (s *Service) storeHubStatus(ctx context.Context, chain Chain, pool *RPCPool, st HubStatus) {
	balance := decimal.NullDecimal{}
	if s.pins.Operator != nil {
		if wei, err := pool.NativeBalance(ctx, s.pins.Operator.Address()); err == nil {
			balance = decimal.NullDecimal{Decimal: decimal.NewFromBigInt(wei, -18), Valid: true}
		}
	}
	raw, _ := json.Marshal(st)
	if err := s.store.SaveHubStatus(ctx, chain.Key, string(raw), balance); err != nil {
		slog.Warn("[CryptoDeposit] cannot store hub status", "chain", chain.Key, "error", err)
		return
	}
	s.mu.Lock()
	s.hubChecked[chain.Key] = s.now()
	s.hubTrouble[chain.Key] = !st.Verified || (s.pins != nil && s.pins.Operator != nil && !st.Sweepable)
	s.mu.Unlock()

	if !st.Verified {
		s.alert(ctx, true, "hub_mismatch:"+chain.Key+":"+s.dayKey(),
			"链上充值已自动停用：合约与配置不一致",
			"网络："+chain.Name,
			"问题："+strings.Join(st.Problems, "、"),
			"影响：不再发放新的充值地址，也不会签名归集。已到账的充值不受影响。",
			"处理：核对环境变量 "+EnvHub+" / "+EnvTreasury+" / "+EnvInitCodeHash+" 是否与部署的合约一致。")
	}
	if st.Verified && s.pins.Operator != nil && !st.Sweepable {
		s.alert(ctx, false, "sweep_paused:"+chain.Key+":"+s.dayKey(),
			"自动归集暂停：合约上还没给归集钱包授权",
			"网络："+chain.Name,
			"问题："+strings.Join(st.Problems, "、"),
			"影响：充值照常入账，但钱留在用户充值地址里，不会自动转进冷钱包。",
			"处理：用合约 owner 钱包执行 setOperator（归集钱包）和 setTokenAllowed（代币）；如果是 paused 则执行 unpause。")
	}
	if balance.Valid && s.pins.Operator != nil && balance.Decimal.LessThan(s.configSnapshot().LowGas()) {
		s.alert(ctx, false, "low_gas:"+chain.Key+":"+s.dayKey(),
			"归集手续费钱包余额不足",
			"网络："+chain.Name,
			"钱包："+s.pins.Operator.Address().Hex(),
			"余额："+balance.Decimal.Round(6).String()+" "+chain.NativeSymbol,
			"影响：余额用完后充值照常入账，但钱会留在用户充值地址里，不会自动转进冷钱包。",
			"处理：往这个钱包转一点 "+chain.NativeSymbol+"（几美元就够用很久）。")
	}
}

func (s *Service) configSnapshot() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// ---------------------------------------------------------------------------
// Scanning
// ---------------------------------------------------------------------------

// transferFromLog validates one Transfer log and turns it into a Deposit for
// the user who owns the recipient address. ok=false means "not ours / not
// well-formed", never an error worth retrying.
func transferFromLog(chain Chain, token Token, lg RPCLog, watch map[Address]AddressRow) (Deposit, bool) {
	var d Deposit
	if lg.Removed || len(lg.Topics) != 3 {
		return d, false
	}
	emitter, err := ParseAddress(lg.Address)
	if err != nil || emitter != token.Contract {
		return d, false
	}
	topic0, err := ParseHash(lg.Topics[0])
	if err != nil || topic0 != topicTransfer {
		return d, false
	}
	fromWord, err1 := ParseHash(lg.Topics[1])
	toWord, err2 := ParseHash(lg.Topics[2])
	if err1 != nil || err2 != nil {
		return d, false
	}
	from, err1 := WordAddress(fromWord)
	to, err2 := WordAddress(toWord)
	if err1 != nil || err2 != nil {
		return d, false
	}
	owner, watched := watch[to]
	if !watched {
		return d, false
	}
	data, err := ParseHexBytes(lg.Data)
	if err != nil || len(data) != 32 {
		return d, false
	}
	raw := new(big.Int).SetBytes(data)
	if raw.Sign() <= 0 {
		return d, false
	}
	txHash, err := ParseHash(lg.TxHash)
	if err != nil {
		return d, false
	}
	blockHash, err := ParseHash(lg.BlockHash)
	if err != nil {
		return d, false
	}
	blockNumber, err := ParseHexUint64(lg.BlockNumber)
	if err != nil {
		return d, false
	}
	logIndex, err := ParseHexUint64(lg.LogIndex)
	if err != nil || logIndex > 1<<30 {
		return d, false
	}
	return Deposit{
		Chain: chain.Key, TxHash: txHash, LogIndex: int(logIndex), BlockNumber: blockNumber, BlockHash: blockHash,
		TokenSymbol: token.Symbol, TokenContract: token.Contract, From: from, To: to, UserID: owner.UserID,
		AmountRaw: raw, Amount: decimal.NewFromBigInt(raw, -int32(token.Decimals)), Status: StatusConfirming,
	}, true
}

func enabledTokens(cfg Config, chain Chain) []Token {
	var out []Token
	for _, symbol := range cfg.Chains[chain.Key].Tokens {
		if t, ok := chain.Token(symbol); ok {
			out = append(out, t)
		}
	}
	return out
}

// scan records every Transfer into a watched address between the cursor and
// the chain head. Deposits are recorded as soon as they are seen so the user
// gets feedback; they are credited later, by confirm.
func (s *Service) scan(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) error {
	all, byAddr := s.watchSnapshot()
	fresh := s.takeFresh()
	restoreFresh := func() {
		s.mu.Lock()
		s.fresh = append(fresh, s.fresh...)
		s.mu.Unlock()
	}

	state, err := s.store.ChainState(ctx, chain.Key)
	if err != nil {
		restoreFresh()
		return err
	}
	confirmations := uint64(cfg.Chains[chain.Key].Confirmations)
	var cursor uint64
	if state != nil {
		cursor = state.Cursor
	}
	if cursor == 0 {
		// First run: start near the head. No address existed before the
		// feature was switched on, so there is no history to read.
		cursor = saturatingSub(head, confirmations)
	}
	if cursor > head {
		restoreFresh()
		return fmt.Errorf("chain head %d is behind the scan cursor %d", head, cursor)
	}
	from := saturatingSub(cursor+1, scanOverlap)
	to := head
	if to >= from && to-from+1 > maxBlocksPerTick {
		to = from + maxBlocksPerTick - 1
	}
	tokens := enabledTokens(cfg, chain)

	record := func(recipients []Address, lo, hi uint64) error {
		for _, token := range tokens {
			for start := 0; start < len(recipients); start += recipientsPerQuery {
				end := min(start+recipientsPerQuery, len(recipients))
				logs, err := pool.TransferLogs(ctx, token.Contract, recipients[start:end], lo, hi)
				if err != nil {
					return err
				}
				for _, lg := range logs {
					d, ok := transferFromLog(chain, token, lg, byAddr)
					if !ok || d.BlockNumber < lo || d.BlockNumber > hi {
						continue
					}
					inserted, err := s.store.UpsertDeposit(ctx, d)
					if err != nil {
						return err
					}
					if inserted {
						slog.Info("[CryptoDeposit] deposit seen", "chain", chain.Key, "user", d.UserID,
							"token", d.TokenSymbol, "amount", d.Amount.String(), "tx", d.TxHash.Hex())
					}
				}
			}
		}
		return nil
	}

	if len(all) > 0 && from <= to {
		if err := record(all, from, to); err != nil {
			restoreFresh()
			return err
		}
	}
	// A freshly issued address may have received money in blocks this
	// instance already passed (it was issued by another instance, or between
	// two passes). Look back far enough to cover that.
	if len(fresh) > 0 && from > 0 {
		lo := saturatingSub(head, newAddressBackfill)
		if hi := from - 1; lo <= hi {
			if err := record(fresh, lo, hi); err != nil {
				restoreFresh()
				return err
			}
		}
	}
	return s.store.SaveScanProgress(ctx, chain.Key, to, head)
}

func saturatingSub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

// ---------------------------------------------------------------------------
// Confirmation
// ---------------------------------------------------------------------------

type verdict int

const (
	verdictConfirmed    verdict = iota // two independent operators agree
	verdictPending                     // not enough answers yet; ask again later
	verdictGone                        // no node knows the transaction
	verdictContradicted                // a node has the transaction but not this transfer
)

// receiptProves reports whether a receipt contains exactly the transfer the
// deposit row describes, in the same block.
func receiptProves(r *RPCReceipt, d Deposit) (proves bool, sameTx bool) {
	if r == nil {
		return false, false
	}
	status, err := ParseHexUint64(r.Status)
	if err != nil || status != 1 {
		return false, true
	}
	blockHash, err := ParseHash(r.BlockHash)
	if err != nil || blockHash != d.BlockHash {
		return false, true
	}
	blockNumber, err := ParseHexUint64(r.BlockNumber)
	if err != nil || blockNumber != d.BlockNumber {
		return false, true
	}
	for _, lg := range r.Logs {
		idx, err := ParseHexUint64(lg.LogIndex)
		if err != nil || int(idx) != d.LogIndex || lg.Removed || len(lg.Topics) != 3 {
			continue
		}
		emitter, err := ParseAddress(lg.Address)
		if err != nil || emitter != d.TokenContract {
			return false, true
		}
		t0, e0 := ParseHash(lg.Topics[0])
		t1, e1 := ParseHash(lg.Topics[1])
		t2, e2 := ParseHash(lg.Topics[2])
		if e0 != nil || e1 != nil || e2 != nil || t0 != topicTransfer || t1 != AddressWord(d.From) || t2 != AddressWord(d.To) {
			return false, true
		}
		data, err := ParseHexBytes(lg.Data)
		if err != nil || len(data) != 32 || new(big.Int).SetBytes(data).Cmp(d.AmountRaw) != 0 {
			return false, true
		}
		return true, true
	}
	return false, true
}

// endpointOnChain verifies (and caches for ten minutes) that an endpoint
// really serves the expected chain.
func (s *Service) endpointOnChain(ctx context.Context, pool *RPCPool, endpoint string, chainID uint64) bool {
	s.mu.Lock()
	last, ok := s.chainIDOK[endpoint]
	s.mu.Unlock()
	if ok && s.now().Sub(last) < 10*time.Minute {
		return true
	}
	id, err := pool.ChainIDOn(ctx, endpoint)
	if err != nil || id != chainID {
		return false
	}
	s.mu.Lock()
	s.chainIDOK[endpoint] = s.now()
	s.mu.Unlock()
	return true
}

// verifyDeposit asks the endpoints one by one for the transaction receipt.
// The deposit is confirmed when endpoints of two different operators each
// return a successful receipt holding this exact transfer in this exact block
// and each already sees the block buried under enough confirmations. One
// node, however honest it looks, is never enough to add balance.
func (s *Service) verifyDeposit(ctx context.Context, chain Chain, pool *RPCPool, d Deposit, confirmations uint64) (verdict, string) {
	agree := map[string]bool{}
	answered, unknown, contradicted := 0, 0, 0
	for _, ep := range pool.Endpoints() {
		if ctx.Err() != nil {
			break
		}
		operator := operatorFor(ep, s.allowPrivateRPC)
		if agree[operator] {
			continue
		}
		if !s.endpointOnChain(ctx, pool, ep, chain.ChainID) {
			continue
		}
		receipt, err := pool.ReceiptOn(ctx, ep, d.TxHash)
		if err != nil {
			continue
		}
		answered++
		if receipt == nil {
			unknown++
			continue
		}
		proves, _ := receiptProves(receipt, d)
		if !proves {
			contradicted++
			continue
		}
		head, err := pool.BlockNumberOn(ctx, ep)
		if err != nil || head+1 < d.BlockNumber+confirmations {
			continue
		}
		agree[operator] = true
		if len(agree) >= 2 {
			return verdictConfirmed, ""
		}
	}
	switch {
	case answered >= 2 && unknown == answered:
		return verdictGone, "no node knows this transaction"
	case contradicted > 0 && len(agree) == 0 && answered >= 2 && contradicted+unknown == answered:
		return verdictContradicted, "nodes report the transaction without this transfer, or in another block"
	default:
		return verdictPending, fmt.Sprintf("%d of 2 independent nodes confirmed", len(agree))
	}
}

const (
	// A deposit no node can find for this long was reorganised away.
	goneAfter = 20 * time.Minute
	// A deposit stuck unconfirmed for this long is reported once.
	stuckAfter = 15 * time.Minute
)

// confirm credits every recorded deposit that is deep enough and verified.
func (s *Service) confirm(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) {
	confirmations := uint64(cfg.Chains[chain.Key].Confirmations)
	pending, err := s.store.DepositsByStatus(ctx, chain.Key, StatusConfirming, 200)
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot list confirming deposits", "chain", chain.Key, "error", err)
		return
	}
	for _, d := range pending {
		if ctx.Err() != nil {
			return
		}
		if head+1 < d.BlockNumber+confirmations {
			continue
		}
		v, note := s.verifyDeposit(ctx, chain, pool, d, confirmations)
		age := s.now().Sub(d.DetectedAt)
		switch v {
		case verdictConfirmed:
			s.credit(ctx, cfg, chain, d)
		case verdictGone, verdictContradicted:
			if age >= goneAfter {
				_ = s.store.MarkDepositStatus(ctx, d.ID, StatusDropped, note)
				s.alert(ctx, false, "dropped:"+strconv.FormatInt(d.ID, 10),
					"一笔链上充值没有最终上链，未入账",
					"用户：#"+strconv.FormatInt(d.UserID, 10),
					"金额："+d.Amount.String()+" "+d.TokenSymbol,
					"交易："+chain.ExplorerTx+d.TxHash.Hex(),
					"原因："+note,
					"说明：交易被链回滚或替换时会这样。如果浏览器里能看到这笔交易成功，请在后台用交易哈希补查。")
			} else {
				_ = s.store.NoteDepositFailure(ctx, d.ID, note)
			}
		default:
			_ = s.store.NoteDepositFailure(ctx, d.ID, note)
			if age >= stuckAfter {
				s.alert(ctx, true, "stuck:"+strconv.FormatInt(d.ID, 10),
					"一笔链上充值超过 15 分钟还没确认",
					"用户：#"+strconv.FormatInt(d.UserID, 10),
					"金额："+d.Amount.String()+" "+d.TokenSymbol,
					"交易："+chain.ExplorerTx+d.TxHash.Hex(),
					"原因："+note+"（需要两家不同的节点都确认才入账）",
					"处理：到后台「链上充值 → 设置」检查节点是否可用，节点恢复后会自动入账。")
			}
		}
	}
}

// depositIdentity derives the order identity of a deposit. The same transfer
// always maps to the same out_trade_no and recharge code, which is what makes
// crediting idempotent across retries, restarts and instances.
func depositIdentity(chain string, txHash Hash, logIndex int) (outTradeNo, rechargeCode string) {
	digest := Keccak256([]byte("birdapi:crypto-deposit:"+chain+":"), txHash[:], []byte(":"+strconv.Itoa(logIndex)))
	h := hex.EncodeToString(digest[:])
	return "CD" + h[:38], "CD-" + h[:24]
}

func (s *Service) credit(ctx context.Context, cfg Config, chain Chain, d Deposit) {
	if d.Amount.LessThan(cfg.MinDepositAmount()) {
		_ = s.store.MarkDepositStatus(ctx, d.ID, StatusBelowMin, "below the minimum deposit of "+cfg.MinDeposit)
		return
	}
	rate := cfg.Rate()
	creditAmount := d.Amount.Mul(rate).Round(2)
	if creditAmount.Sign() <= 0 {
		_ = s.store.MarkDepositStatus(ctx, d.ID, StatusBelowMin, "credit rounds to zero")
		return
	}
	if s.orders == nil {
		_ = s.store.NoteDepositFailure(ctx, d.ID, "order host unavailable")
		return
	}
	outTradeNo, rechargeCode := depositIdentity(d.Chain, d.TxHash, d.LogIndex)
	res, err := s.orders.CreditDeposit(ctx, CreditRequest{
		UserID: d.UserID, OutTradeNo: outTradeNo, RechargeCode: rechargeCode,
		CreditAmount: creditAmount, PaidAmount: d.Amount.Round(2), TxHash: d.TxHash.Hex(), PaidAt: s.now(),
		Snapshot: map[string]any{
			// USDT and USDC are booked as USD so revenue statistics do not
			// mix them into the CNY totals.
			"currency":     "USD",
			"chain":        d.Chain,
			"token":        d.TokenSymbol,
			"token_amount": d.Amount.String(),
			"credit_rate":  rate.String(),
			"tx":           d.TxHash.Hex(),
			"log_index":    d.LogIndex,
			"block":        d.BlockNumber,
			"from":         d.From.Hex(),
			"to":           d.To.Hex(),
		},
	})
	if err != nil {
		_ = s.store.NoteDepositFailure(ctx, d.ID, "credit: "+err.Error())
		slog.Error("[CryptoDeposit] credit failed", "deposit", d.ID, "user", d.UserID, "error", err)
		if d.FailCount >= 2 {
			s.alert(ctx, true, "credit_failed:"+strconv.FormatInt(d.ID, 10),
				"链上充值已确认，但加余额失败",
				"用户：#"+strconv.FormatInt(d.UserID, 10),
				"金额："+d.Amount.String()+" "+d.TokenSymbol+"（应到账 "+creditAmount.String()+"）",
				"交易："+chain.ExplorerTx+d.TxHash.Hex(),
				"原因："+truncate(err.Error(), 200),
				"说明：系统会继续自动重试，不会重复加钱。")
		}
		return
	}
	credited, usedRate := creditAmount, rate
	if res.CreditAmount.Sign() > 0 {
		// An order created by an earlier attempt keeps the amount it was
		// created with, even if the rate changed in between.
		credited = res.CreditAmount
		if !credited.Equal(creditAmount) && d.Amount.Sign() > 0 {
			usedRate = credited.Div(d.Amount).Round(8)
		}
	}
	if err := s.store.MarkDepositCredited(ctx, d.ID, res.OrderID, usedRate, credited); err != nil {
		// The balance is in; only our own bookkeeping is behind. The next
		// pass finds the same order and finishes the row.
		slog.Error("[CryptoDeposit] credited but could not close the deposit row", "deposit", d.ID, "error", err)
		return
	}
	slog.Info("[CryptoDeposit] deposit credited", "deposit", d.ID, "user", d.UserID, "token", d.TokenSymbol,
		"amount", d.Amount.String(), "credited", credited.String(), "order", res.OrderID)
}
