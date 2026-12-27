package cryptodeposit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// Forwarding ("sweeping") moves confirmed deposits from a user's deposit
// address to the cold treasury. It is bookkeeping for the operator, not for
// the user: the user's balance was already credited. If forwarding stops
// working the money simply waits in the deposit address, where the treasury
// or the owner can still fetch it with the hub's rescue functions.

const (
	sweepGasFloor       = 120_000
	sweepGasCeiling     = 1_500_000
	sweepRebroadcast    = 3 * time.Minute
	sweepGiveUp         = 45 * time.Minute
	sweepFailureBackoff = 30 * time.Minute
	// A broadcast that the nodes refused (a nonce read from a lagging node, a
	// moment without gas money) moved nothing and is worth trying again soon.
	sweepRefusedBackoff = 5 * time.Minute
	sweepRefusedNote    = "broadcast: "
	sweepCandidateLimit = 20
	// sweepRequestTTL is how long an admin's "forward now" stays in force
	// while there is still something to forward.
	sweepRequestTTL = 30 * time.Minute
	// sweepUnsettledAfter: a mined transaction is final within seconds.
	sweepUnsettledAfter = 15 * time.Minute
)

// sweepRequested reports whether an admin's "forward now" is still open. The
// request lives in the settings table, not in memory, so it survives a
// restart and means the same thing on every instance. It stays open until a
// planning pass finds nothing left to forward (see sweep), or until it is
// sweepRequestTTL old.
func (s *Service) sweepRequested(ctx context.Context) bool {
	if s.settings == nil {
		return false
	}
	raw, err := s.settings.GetValue(ctx, SettingKeySweepRequest)
	if err != nil || strings.TrimSpace(raw) == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil || s.now().Sub(at) > sweepRequestTTL {
		s.closeSweepRequest(ctx)
		return false
	}
	return true
}

func (s *Service) closeSweepRequest(ctx context.Context) {
	if s.settings != nil {
		_ = s.settings.Set(ctx, SettingKeySweepRequest, "")
	}
}

// sweep settles the chain's in-flight forwarding transaction, then, if none
// is in flight, starts the next one.
func (s *Service) sweep(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) {
	if s.pins.Operator == nil {
		return
	}
	inflight, err := s.store.InflightSweep(ctx, chain.Key)
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot read in-flight sweep", "chain", chain.Key, "error", err)
		return
	}
	if inflight != nil {
		s.settleSweep(ctx, chain, pool, *inflight)
		return
	}

	requested := s.sweepRequested(ctx)
	s.mu.Lock()
	due := s.now().Sub(s.sweepPlanAt[chain.Key]) >= sweepPlanInterval
	waits := s.sweepWaits[chain.Key]
	s.mu.Unlock()
	if !requested && !cfg.Sweep.Auto {
		return
	}
	// A request is worked off pass by pass, unless the last one ended on
	// something that needs a moment (a high fee, a silent node).
	if !due && (!requested || waits) {
		return
	}
	s.mu.Lock()
	s.sweepPlanAt[chain.Key] = s.now()
	s.mu.Unlock()

	state, err := s.store.ChainState(ctx, chain.Key)
	if err != nil || state == nil {
		return
	}
	hub := parseHubStatus(state.HubStatus)
	if !hub.Verified || !hub.Sweepable || s.now().Sub(hub.CheckedAt) > 6*hubCheckInterval {
		// Not verified, paused, operator not authorised, or the verdict is
		// stale: sign nothing.
		return
	}
	// Balances are read as of one block (see planSweep). The head of this
	// pass may be a minute old after a long scan, and plain nodes keep the
	// state of recent blocks only, so take a current one that two providers
	// have reached.
	current, err := pool.AgreedHead(ctx, head)
	if err != nil || current < head {
		return
	}
	head = current
	started, exhausted := s.planSweep(ctx, cfg, chain, pool, head)
	s.mu.Lock()
	s.sweepWaits[chain.Key] = !started && !exhausted
	s.mu.Unlock()
	// One transaction is in flight per chain, so a request to forward
	// everything takes several passes. It is closed only when a pass went
	// through every candidate and found nothing more to send.
	if requested && !started && exhausted {
		s.closeSweepRequest(ctx)
	}
}

// planSweep starts at most one forwarding transaction. started reports that
// one is now in flight; exhausted reports that every candidate was looked at and
// waiting would not change the result (as opposed to a node error, or a fee
// that is too high at the moment).
func (s *Service) planSweep(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) (started, exhausted bool) {
	candidates, err := s.store.SweepCandidates(ctx, chain.Key, s.pins.Hub, s.now().Add(-sweepFailureBackoff), s.now().Add(-sweepRefusedBackoff), sweepCandidateLimit)
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot list sweep candidates", "chain", chain.Key, "error", err)
		return false, false
	}
	if len(candidates) == 0 {
		return false, true
	}
	sent, err := s.store.CountSweepsSince(ctx, chain.Key, s.now().Add(-24*time.Hour))
	if err != nil {
		return false, false
	}
	if sent >= cfg.Sweep.DailyTxLimit {
		s.alert(ctx, false, "sweep_daily_limit:"+chain.Key+":"+s.dayKey(),
			"今天的归集次数已到上限，剩下的明天继续",
			"网络："+chain.Name,
			"上限："+strconv.Itoa(cfg.Sweep.DailyTxLimit)+" 笔 / 24 小时",
			"说明：这是防止有人用大量小额转账耗光手续费钱包。充值入账不受影响。")
		return false, true
	}

	deferred := false
	for _, c := range candidates {
		if ctx.Err() != nil {
			return false, false
		}
		if c.BackingOff {
			deferred = true
			continue
		}
		token, ok := chain.TokenByContract(c.TokenContract)
		if !ok {
			continue
		}
		// What the address really holds decides, not what our rows add up to.
		// The balance is read as of block `head`, never as of "latest": a
		// node that lags behind the deposit would report an empty address,
		// and the deposit would be booked as forwarded while the money is
		// still sitting there. A node that has not reached `head` cannot
		// answer for that block, so it is skipped instead of believed.
		rawBalance, err := pool.TokenBalanceAt(ctx, c.TokenContract, c.Address, head)
		if err != nil {
			slog.Warn("[CryptoDeposit] cannot read deposit address balance", "address", c.Address.Hex(), "error", err)
			return false, false
		}
		if rawBalance.Sign() == 0 {
			// Do not take one provider's word for it: the deposits would be
			// closed with the money still there.
			w, err := pool.AgreedWord(ctx, c.TokenContract, EncodeCall(selBalanceOf, AddressWord(c.Address)), HexUint64(head))
			if err != nil {
				slog.Warn("[CryptoDeposit] no second node confirms that a deposit address is empty", "address", c.Address.Hex(), "error", err)
				deferred = true
				continue
			}
			rawBalance = wordBig(w)
		}
		balance := decimal.NewFromBigInt(rawBalance, -int32(token.Decimals))
		if rawBalance.Sign() == 0 {
			// Already moved (a rescue from the cold wallet, or an earlier
			// forward we lost track of). Nothing is left to forward.
			_ = s.store.MarkDepositsSwept(ctx, chain.Key, c.Address, c.TokenContract, head, 0)
			continue
		}
		if balance.LessThan(cfg.MinSweepAmount()) {
			continue
		}
		switch s.startSweep(ctx, cfg, chain, pool, token, c, balance) {
		case sweepStarted:
			return true, false // one transaction in flight per chain
		case sweepDeferred:
			deferred = true
		}
	}
	return false, !deferred
}

type sweepOutcome int

const (
	sweepStarted  sweepOutcome = iota // a transaction is in flight
	sweepRefused                      // recorded as failed; this address is left alone for a while
	sweepDeferred                     // not now: the fee, the gas wallet or a node is in the way
)

// startSweep builds, signs, records and broadcasts one forwarding transaction.
func (s *Service) startSweep(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, token Token, c SweepCandidate, balance decimal.Decimal) sweepOutcome {
	operator := s.pins.Operator
	hub := s.pins.Hub
	calldata := EncodeCall(selSweepERC20, DepositSalt(c.Index), AddressWord(token.Contract))

	fail := func(reason string) {
		// Recorded as a failed row so the candidate query backs off instead
		// of estimating the same doomed transaction every 30 seconds.
		id, err := s.store.InsertSweep(ctx, Sweep{
			Chain: chain.Key, Address: c.Address, Index: c.Index, TokenSymbol: token.Symbol, TokenContract: token.Contract,
			Amount: balance, Hub: hub, Operator: operator.Address(), GasPrice: new(big.Int),
		})
		if err == nil {
			_ = s.store.FinishSweep(ctx, id, SweepFailed, balance, decimal.NullDecimal{}, reason)
		}
		s.alert(ctx, false, "sweep_blocked:"+chain.Key+":"+c.Address.Lower()+":"+s.dayKey(),
			"一笔归集没发出去",
			"网络："+chain.Name,
			"充值地址："+c.Address.Hex()+"（序号 "+strconv.FormatUint(c.Index, 10)+"）",
			"金额："+balance.Round(4).String()+" "+token.Symbol,
			"原因："+reason,
			"说明：钱还在充值地址里，没有丢；30 分钟后自动再试。")
	}

	gas, err := pool.EstimateGas(ctx, operator.Address(), hub, calldata)
	if err != nil {
		if isRevert(err) {
			fail("合约拒绝了这笔归集：" + truncate(err.Error(), 160))
			return sweepRefused
		}
		return sweepDeferred
	}
	gasLimit := gas + gas/4
	if gasLimit < sweepGasFloor {
		gasLimit = sweepGasFloor
	}
	if gasLimit > sweepGasCeiling {
		fail("预估用气量异常（" + strconv.FormatUint(gas, 10) + "），未签名")
		return sweepRefused
	}
	gasPrice, err := pool.GasPrice(ctx)
	if err != nil || gasPrice.Sign() <= 0 {
		return sweepDeferred
	}
	// A little headroom so the transaction is not stuck behind a small bump.
	gasPrice = new(big.Int).Div(new(big.Int).Mul(gasPrice, big.NewInt(11)), big.NewInt(10))
	feeWei := new(big.Int).Mul(gasPrice, new(big.Int).SetUint64(gasLimit))
	fee := decimal.NewFromBigInt(feeWei, -18)
	if fee.GreaterThan(cfg.MaxFee()) {
		s.alert(ctx, false, "sweep_fee_high:"+chain.Key+":"+s.dayKey(),
			"链上手续费偏高，归集先暂停",
			"网络："+chain.Name,
			"当前一笔约："+fee.Round(6).String()+" "+chain.NativeSymbol+"（上限 "+cfg.Sweep.MaxFeeNative+"）",
			"说明：手续费回落后自动继续。充值入账不受影响。")
		return sweepDeferred
	}
	gasBalance, err := pool.NativeBalance(ctx, operator.Address())
	if err != nil {
		return sweepDeferred
	}
	if gasBalance.Cmp(feeWei) < 0 {
		s.alert(ctx, true, "sweep_no_gas:"+chain.Key+":"+s.dayKey(),
			"归集手续费钱包没钱了",
			"网络："+chain.Name,
			"钱包："+operator.Address().Hex(),
			"余额："+decimal.NewFromBigInt(gasBalance, -18).Round(6).String()+" "+chain.NativeSymbol,
			"影响：充值照常入账，但钱留在用户充值地址里，不会自动转进冷钱包。",
			"处理：往这个钱包转一点 "+chain.NativeSymbol+"。")
		return sweepDeferred
	}
	// "latest", not "pending": with one transaction in flight at a time the
	// two are equal, and "latest" cannot be inflated by a node's stale pool.
	nonce, err := pool.Nonce(ctx, operator.Address(), "latest")
	if err != nil {
		return sweepDeferred
	}
	tx := LegacyTx{ChainID: chain.ChainID, Nonce: nonce, GasPrice: gasPrice, Gas: gasLimit, To: hub, Value: new(big.Int), Data: calldata}
	raw, hash, err := operator.SignSweep(tx, s.pins.Hub)
	if err != nil {
		fail("签名被拒绝：" + err.Error())
		return sweepRefused
	}
	// Record first, broadcast second: a crash between the two leaves a row
	// that the next pass re-broadcasts, never an unknown transaction.
	id, err := s.store.InsertSweep(ctx, Sweep{
		Chain: chain.Key, Address: c.Address, Index: c.Index, TokenSymbol: token.Symbol, TokenContract: token.Contract,
		Amount: balance, Hub: hub, Operator: operator.Address(), Nonce: nonce, GasLimit: gasLimit, GasPrice: gasPrice,
		TxHash: hash, RawTx: HexBytes(raw), Status: SweepSent,
	})
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot record sweep", "error", err)
		return sweepDeferred
	}
	if err := pool.SendRaw(ctx, raw); errors.Is(err, errBroadcastUnknown) {
		// It may have gone out. The row stays in flight; settleSweep looks for
		// the receipt and sends it again if there is none.
		slog.Warn("[CryptoDeposit] sweep broadcast not acknowledged", "chain", chain.Key, "tx", hash.Hex(), "error", err)
		return sweepStarted
	} else if err != nil {
		_ = s.store.FinishSweep(ctx, id, SweepFailed, balance, decimal.NullDecimal{}, sweepRefusedNote+truncate(err.Error(), 200))
		slog.Warn("[CryptoDeposit] sweep broadcast refused", "chain", chain.Key, "error", err)
		return sweepDeferred
	}
	slog.Info("[CryptoDeposit] sweep sent", "chain", chain.Key, "address", c.Address.Hex(), "token", token.Symbol,
		"amount", balance.String(), "tx", hash.Hex())
	return sweepStarted
}

// settleSweep checks the in-flight transaction's receipt.
func (s *Service) settleSweep(ctx context.Context, chain Chain, pool *RPCPool, sw Sweep) {
	// A node that is down must not freeze forwarding: as long as one node
	// answers, a missing receipt is handled below (re-broadcast, give up).
	receipt, unknownEverywhere, err := pool.receiptFromAll(ctx, sw.TxHash)
	if err != nil {
		return
	}
	age := s.now().Sub(sw.CreatedAt)
	if receipt == nil {
		latest, err := pool.Nonce(ctx, sw.Operator, "latest")
		// Only when every node answered and none knows the transaction is a
		// used nonce proof of a foreign transaction. With some nodes silent,
		// the one that has our receipt may simply be among them.
		if err == nil && latest > sw.Nonce && age > sweepRebroadcast && unknownEverywhere {
			// The nonce was used but no node returns our receipt: another
			// transaction took the slot. Only possible if the key is used
			// elsewhere, which must never happen.
			_ = s.store.FinishSweep(ctx, sw.ID, SweepFailed, sw.Amount, decimal.NullDecimal{}, "nonce used by another transaction")
			s.alert(ctx, true, "sweep_nonce:"+strconv.FormatInt(sw.ID, 10),
				"归集手续费钱包被别处使用了",
				"网络："+chain.Name,
				"钱包："+sw.Operator.Hex(),
				"说明：这把钥匙只应该由本系统使用。请确认它没有被导入到别的钱包或程序里；必要时在合约上撤销它并换一把新的。")
			return
		}
		switch {
		case age > sweepGiveUp:
			_ = s.store.FinishSweep(ctx, sw.ID, SweepFailed, sw.Amount, decimal.NullDecimal{}, "not mined within 45 minutes")
		case s.now().Sub(sw.UpdatedAt) > sweepRebroadcast:
			if raw, err := ParseHexBytes(sw.RawTx); err == nil && len(raw) > 0 {
				_ = pool.SendRaw(ctx, raw)
				_ = s.store.TouchSweep(ctx, sw.ID, "re-broadcast")
			}
		}
		return
	}

	// One node's word settles nothing: the deposits would be closed with the
	// money still in the address. And a block that can still be replaced proves
	// nothing yet. Look again on the next pass; finality takes a second or two.
	receipt, blockNumber, agreed := s.agreedReceipt(ctx, pool, sw)
	if !agreed {
		s.mu.Lock()
		if s.minedSeenAt[sw.ID].IsZero() {
			s.minedSeenAt[sw.ID] = s.now()
		}
		waiting := s.now().Sub(s.minedSeenAt[sw.ID])
		s.mu.Unlock()
		if waiting > sweepUnsettledAfter {
			if age > sweepGiveUp {
				// Do not wait for ever, all later forwards are waiting too.
				// The deposits stay open: the next round reads the balance
				// and either finds the address empty or sends again.
				_ = s.store.FinishSweep(ctx, sw.ID, SweepFailed, sw.Amount, decimal.NullDecimal{}, "no two providers agree on the outcome")
				s.mu.Lock()
				delete(s.minedSeenAt, sw.ID)
				s.mu.Unlock()
			}
			s.alert(ctx, false, "sweep_unsettled:"+strconv.FormatInt(sw.ID, 10),
				"一笔归集已上链，但一直没有两家节点都确认",
				"网络："+chain.Name,
				"交易："+chain.ExplorerTx+sw.TxHash.Hex(),
				"影响：后面的归集最多等它 45 分钟，之后按链上余额重新判断。钱没有丢，充值入账不受影响。",
				"处理：到后台「USDT 充值 → 设置」测试节点，换掉连不上、停止同步或不支持「最终确定」查询的节点。")
		}
		return
	}
	s.mu.Lock()
	delete(s.minedSeenAt, sw.ID)
	s.mu.Unlock()
	fee := decimal.NullDecimal{}
	if gasUsed, err := ParseHexBig(receipt.GasUsed); err == nil {
		price := sw.GasPrice
		if p, err := ParseHexBig(receipt.EffectiveGasPrice); err == nil && p.Sign() > 0 {
			price = p
		}
		fee = decimal.NullDecimal{Decimal: decimal.NewFromBigInt(new(big.Int).Mul(gasUsed, price), -18), Valid: true}
	}
	status, _ := ParseHexUint64(receipt.Status)
	if status != 1 {
		_ = s.store.FinishSweep(ctx, sw.ID, SweepFailed, sw.Amount, fee, "transaction reverted")
		s.alert(ctx, false, "sweep_reverted:"+strconv.FormatInt(sw.ID, 10),
			"一笔归集交易在链上失败了",
			"网络："+chain.Name,
			"交易："+chain.ExplorerTx+sw.TxHash.Hex(),
			"说明：钱还在充值地址里，没有丢；30 分钟后自动再试。")
		return
	}
	// Success alone is no proof that money moved: the contract also succeeds
	// when it finds nothing to forward. Its own event, for this address, is.
	token, known := chain.TokenByContract(sw.TokenContract)
	swept, found := sweptAmountFromReceipt(receipt, sw)
	if !known || !found {
		// The deposits stay open. The next round reads the balance and either
		// finds the address empty or sends again.
		_ = s.store.FinishSweep(ctx, sw.ID, SweepFailed, sw.Amount, fee, "the transaction forwarded nothing")
		return
	}
	amount := decimal.NewFromBigInt(swept, -int32(token.Decimals))
	if err := s.store.FinishSweep(ctx, sw.ID, SweepConfirmed, amount, fee, ""); err != nil {
		return
	}
	if err := s.store.MarkDepositsSwept(ctx, chain.Key, sw.Address, sw.TokenContract, blockNumber, sw.ID); err != nil {
		slog.Warn("[CryptoDeposit] cannot mark deposits swept", "sweep", sw.ID, "error", err)
	}
	slog.Info("[CryptoDeposit] sweep confirmed", "chain", chain.Key, "address", sw.Address.Hex(),
		"amount", amount.String(), "tx", sw.TxHash.Hex())
}

// agreedReceipt returns the receipt of a forwarding transaction, and its block,
// once two providers show the same outcome in a block that both call final.
func (s *Service) agreedReceipt(ctx context.Context, pool *RPCPool, sw Sweep) (*RPCReceipt, uint64, bool) {
	saidBy := map[string]map[string]bool{}
	for _, ep := range pool.Endpoints() {
		if ctx.Err() != nil {
			return nil, 0, false
		}
		if pool.verifyChain(ctx, ep) != nil {
			continue
		}
		receipt, err := pool.ReceiptOn(ctx, ep, sw.TxHash)
		if err != nil || receipt == nil {
			continue
		}
		block, err := ParseHexUint64(receipt.BlockNumber)
		if err != nil {
			continue
		}
		if final, err := pool.FinalOn(ctx, ep, block); err != nil || !final {
			continue
		}
		swept, _ := sweptAmountFromReceipt(receipt, sw)
		outcome := fmt.Sprintf("%s %d %s %v", receipt.Status, block, strings.ToLower(receipt.BlockHash), swept)
		if saidBy[outcome] == nil {
			saidBy[outcome] = map[string]bool{}
		}
		saidBy[outcome][operatorFor(ep, s.allowPrivateRPC)] = true
		if len(saidBy[outcome]) >= 2 {
			return receipt, block, true
		}
	}
	return nil, 0, false
}

// sweptAmountFromReceipt reads the amount out of the hub's DepositSweptERC20
// event for this deposit address.
func sweptAmountFromReceipt(r *RPCReceipt, sw Sweep) (*big.Int, bool) {
	for _, lg := range r.Logs {
		emitter, err := ParseAddress(lg.Address)
		if err != nil || emitter != sw.Hub || len(lg.Topics) != 4 {
			continue
		}
		t0, e0 := ParseHash(lg.Topics[0])
		t2, e2 := ParseHash(lg.Topics[2])
		if e0 != nil || e2 != nil || t0 != topicDepositSwept || t2 != AddressWord(sw.Address) {
			continue
		}
		data, err := ParseHexBytes(lg.Data)
		if err != nil || len(data) != 64 {
			continue
		}
		return new(big.Int).SetBytes(data[32:]), true
	}
	return nil, false
}

// RequestSweep asks the leader to forward eligible deposits on its next pass
// even when automatic forwarding is switched off.
func (s *Service) RequestSweep(ctx context.Context) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	if s.pins.Operator == nil {
		return fmt.Errorf("no operator key is configured (%s)", EnvOperatorKey)
	}
	return s.settings.Set(ctx, SettingKeySweepRequest, s.now().UTC().Format(time.RFC3339Nano))
}
