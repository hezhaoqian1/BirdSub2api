package cryptodeposit

import (
	"context"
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
	sweepCandidateLimit = 20
)

func (s *Service) sweepRequested(ctx context.Context) (time.Time, bool) {
	if s.settings == nil {
		return time.Time{}, false
	}
	raw, err := s.settings.GetValue(ctx, SettingKeySweepRequest)
	if err != nil || strings.TrimSpace(raw) == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A request older than ten minutes was made for a pass that has long gone.
	if !at.After(s.sweepReqAt) || s.now().Sub(at) > 10*time.Minute {
		return time.Time{}, false
	}
	return at, true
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

	requestedAt, requested := s.sweepRequested(ctx)
	s.mu.Lock()
	due := s.now().Sub(s.sweepPlanAt[chain.Key]) >= sweepPlanInterval
	s.mu.Unlock()
	if !requested && (!cfg.Sweep.Auto || !due) {
		return
	}
	s.mu.Lock()
	s.sweepPlanAt[chain.Key] = s.now()
	if requested {
		s.sweepReqAt = requestedAt
	}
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
	s.planSweep(ctx, cfg, chain, pool, head)
}

func (s *Service) planSweep(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) {
	candidates, err := s.store.SweepCandidates(ctx, chain.Key, s.pins.Hub, s.now().Add(-sweepFailureBackoff), sweepCandidateLimit)
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot list sweep candidates", "chain", chain.Key, "error", err)
		return
	}
	if len(candidates) == 0 {
		return
	}
	sent, err := s.store.CountSweepsSince(ctx, chain.Key, s.now().Add(-24*time.Hour))
	if err != nil {
		return
	}
	if sent >= cfg.Sweep.DailyTxLimit {
		s.alert(ctx, false, "sweep_daily_limit:"+chain.Key+":"+s.dayKey(),
			"今天的归集次数已到上限，剩下的明天继续",
			"网络："+chain.Name,
			"上限："+strconv.Itoa(cfg.Sweep.DailyTxLimit)+" 笔 / 24 小时",
			"说明：这是防止有人用大量小额转账耗光手续费钱包。充值入账不受影响。")
		return
	}

	for _, c := range candidates {
		if ctx.Err() != nil {
			return
		}
		token, ok := chain.TokenByContract(c.TokenContract)
		if !ok {
			continue
		}
		// What the address really holds decides, not what our rows add up to.
		rawBalance, err := pool.TokenBalance(ctx, c.TokenContract, c.Address)
		if err != nil {
			slog.Warn("[CryptoDeposit] cannot read deposit address balance", "address", c.Address.Hex(), "error", err)
			return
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
		if s.startSweep(ctx, cfg, chain, pool, token, c, balance) {
			return // one transaction in flight per chain
		}
	}
}

// startSweep builds, signs, records and broadcasts one forwarding
// transaction. It returns true when a transaction is now in flight.
func (s *Service) startSweep(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, token Token, c SweepCandidate, balance decimal.Decimal) bool {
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
		}
		return false
	}
	gasLimit := gas + gas/4
	if gasLimit < sweepGasFloor {
		gasLimit = sweepGasFloor
	}
	if gasLimit > sweepGasCeiling {
		fail("预估用气量异常（" + strconv.FormatUint(gas, 10) + "），未签名")
		return false
	}
	gasPrice, err := pool.GasPrice(ctx)
	if err != nil || gasPrice.Sign() <= 0 {
		return false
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
		return false
	}
	gasBalance, err := pool.NativeBalance(ctx, operator.Address())
	if err != nil {
		return false
	}
	if gasBalance.Cmp(feeWei) < 0 {
		s.alert(ctx, true, "sweep_no_gas:"+chain.Key+":"+s.dayKey(),
			"归集手续费钱包没钱了",
			"网络："+chain.Name,
			"钱包："+operator.Address().Hex(),
			"余额："+decimal.NewFromBigInt(gasBalance, -18).Round(6).String()+" "+chain.NativeSymbol,
			"影响：充值照常入账，但钱留在用户充值地址里，不会自动转进冷钱包。",
			"处理：往这个钱包转一点 "+chain.NativeSymbol+"。")
		return false
	}
	// "latest", not "pending": with one transaction in flight at a time the
	// two are equal, and "latest" cannot be inflated by a node's stale pool.
	nonce, err := pool.Nonce(ctx, operator.Address(), "latest")
	if err != nil {
		return false
	}
	tx := LegacyTx{ChainID: chain.ChainID, Nonce: nonce, GasPrice: gasPrice, Gas: gasLimit, To: hub, Value: new(big.Int), Data: calldata}
	raw, hash, err := operator.SignSweep(tx, s.pins.Hub)
	if err != nil {
		fail("签名被拒绝：" + err.Error())
		return false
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
		return false
	}
	if err := pool.SendRaw(ctx, raw); err != nil {
		_ = s.store.FinishSweep(ctx, id, SweepFailed, balance, decimal.NullDecimal{}, "broadcast: "+truncate(err.Error(), 200))
		slog.Warn("[CryptoDeposit] sweep broadcast refused", "chain", chain.Key, "error", err)
		return false
	}
	slog.Info("[CryptoDeposit] sweep sent", "chain", chain.Key, "address", c.Address.Hex(), "token", token.Symbol,
		"amount", balance.String(), "tx", hash.Hex())
	return true
}

// settleSweep checks the in-flight transaction's receipt.
func (s *Service) settleSweep(ctx context.Context, chain Chain, pool *RPCPool, sw Sweep) {
	receipt, err := pool.Receipt(ctx, sw.TxHash)
	if err != nil {
		return
	}
	age := s.now().Sub(sw.CreatedAt)
	if receipt == nil {
		latest, err := pool.Nonce(ctx, sw.Operator, "latest")
		if err == nil && latest > sw.Nonce && age > sweepRebroadcast {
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

	blockNumber, _ := ParseHexUint64(receipt.BlockNumber)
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
	amount := sw.Amount
	if token, ok := chain.TokenByContract(sw.TokenContract); ok {
		if swept, found := sweptAmountFromReceipt(receipt, sw); found {
			amount = decimal.NewFromBigInt(swept, -int32(token.Decimals))
		}
	}
	if err := s.store.FinishSweep(ctx, sw.ID, SweepConfirmed, amount, fee, ""); err != nil {
		return
	}
	if err := s.store.MarkDepositsSwept(ctx, chain.Key, sw.Address, sw.TokenContract, blockNumber, sw.ID); err != nil {
		slog.Warn("[CryptoDeposit] cannot mark deposits swept", "sweep", sw.ID, "error", err)
	}
	slog.Info("[CryptoDeposit] sweep confirmed", "chain", chain.Key, "address", sw.Address.Hex(),
		"amount", amount.String(), "tx", sw.TxHash.Hex())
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
