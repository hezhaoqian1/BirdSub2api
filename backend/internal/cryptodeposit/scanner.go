package cryptodeposit

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	Verified bool     `json:"verified"`
	Problems []string `json:"problems"`
	Treasury string   `json:"treasury,omitempty"`
	// Owner and PendingOwner are who controls the hub and who has been
	// offered control. These two and Paused are as last confirmed by two
	// providers.
	Owner              string `json:"owner,omitempty"`
	PendingOwner       string `json:"pending_owner,omitempty"`
	Paused             bool   `json:"paused"`
	OperatorAuthorized bool   `json:"operator_authorized"`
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

	// Who controlled the hub so far. A result that says nothing about that
	// must not make us forget it, or the next change would go unnoticed.
	state, err := s.store.ChainState(ctx, chain.Key)
	if err != nil {
		fail(err)
		return
	}
	if state != nil {
		before := parseHubStatus(state.HubStatus)
		st.Owner, st.PendingOwner, st.Paused = before.Owner, before.PendingOwner, before.Paused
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

	s.checkHubControl(ctx, chain, pool, &st)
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

// checkHubControl reads who controls the hub, and raises an alarm when somebody else takes, or is offered,
// control of the hub. Its owner cannot redirect money, but can stop forwarding
// and lock us out, and nobody but us should ever change it. st comes
// with the previous answers. They are kept while two providers cannot be
// asked, so that a change made in the meantime is still noticed afterwards.
func (s *Service) checkHubControl(ctx context.Context, chain Chain, pool *RPCPool, st *HubStatus) {
	before := *st
	read := func(selector [4]byte) (string, bool) {
		w, err := pool.AgreedWord(ctx, s.pins.Hub, EncodeCall(selector), "latest")
		if err != nil {
			return "", false
		}
		a, err := WordAddress(w)
		return a.Hex(), err == nil
	}
	if w, err := pool.AgreedWord(ctx, s.pins.Hub, EncodeCall(selPaused), "latest"); err == nil {
		st.Paused, _ = wordBool(w)
	}
	whatToDo := []string{
		"如果是你自己操作的：忽略这条。",
		"如果不是：管理合约的私钥可能泄露了。钱仍然只能进冷钱包，转不到别处，但归集可能被停掉。先到后台关掉「开放 USDT 充值」，再换合约。",
	}
	owner, ownerKnown := read(selOwner)
	if ownerKnown {
		st.Owner = owner
		if before.Owner != "" && owner != before.Owner {
			s.alert(ctx, true, "hub_owner:"+chain.Key+":"+strings.ToLower(owner)+":"+s.dayKey(),
				"收款合约的管理员换人了", append([]string{
					"网络：" + chain.Name,
					"原来：" + before.Owner,
					"现在：" + owner,
				}, whatToDo...)...)
		}
	}
	// An offer also ends when it is accepted. Only the owner tells the two
	// apart, so without the owner the previous answer stands.
	if pending, ok := read(selPendingOwner); ok && ownerKnown {
		st.PendingOwner = pending
		nobody := (Address{}).Hex()
		accepted := pending == nobody && owner != before.Owner
		if before.PendingOwner != "" && pending != before.PendingOwner && !accepted {
			title, to := "有人在移交收款合约的管理权", "要交给："+pending
			if pending == nobody {
				title, to = "有人撤回了收款合约的管理权移交", "原来要交给："+before.PendingOwner
			}
			s.alert(ctx, true, "hub_pending_owner:"+chain.Key+":"+strings.ToLower(pending)+":"+s.dayKey(),
				title, append([]string{"网络：" + chain.Name, to}, whatToDo...)...)
		}
	}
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
	switch {
	case st.Verified && st.Paused:
		s.alert(ctx, true, "hub_paused:"+chain.Key+":"+s.dayKey(),
			"收款合约被暂停了，自动归集已停",
			"网络："+chain.Name,
			"影响：充值照常入账，但钱留在用户充值地址里，不会自动转进冷钱包。",
			"说明：只有合约管理员能暂停。如果不是你操作的，管理合约的私钥可能泄露了：先到后台关掉「开放 USDT 充值」，再换合约。",
			"恢复：用合约管理员钱包执行 unpause。")
	case st.Verified && s.pins.Operator != nil && !st.Sweepable:
		s.alert(ctx, false, "sweep_paused:"+chain.Key+":"+s.dayKey(),
			"自动归集暂停：合约上还没给归集钱包授权",
			"网络："+chain.Name,
			"问题："+strings.Join(st.Problems, "、"),
			"影响：充值照常入账，但钱留在用户充值地址里，不会自动转进冷钱包。",
			"处理：用合约 owner 钱包执行 setOperator（归集钱包）和 setTokenAllowed（代币）。")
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

// What a transfer has to look like to be recorded at all. Dust would only fill
// the table: ten thousand such transfers cost their sender next to nothing.
// The upper limits are far beyond anything that exists; a node that reports
// more is making it up, and the database could not store it.
var (
	dust        = decimal.RequireFromString("0.01")
	maxTransfer = decimal.New(1, 15)
)

const maxBlockNumber = 1 << 40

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
	if err != nil || blockNumber > maxBlockNumber {
		return d, false
	}
	logIndex, err := ParseHexUint64(lg.LogIndex)
	if err != nil || logIndex > 1<<30 {
		return d, false
	}
	amount := decimal.NewFromBigInt(raw, -int32(token.Decimals))
	if amount.LessThan(dust) || amount.GreaterThan(maxTransfer) {
		return d, false
	}
	return Deposit{
		Chain: chain.Key, TxHash: txHash, LogIndex: int(logIndex), BlockNumber: blockNumber, BlockHash: blockHash,
		TokenSymbol: token.Symbol, TokenContract: token.Contract, From: from, To: to, UserID: owner.UserID,
		AmountRaw: raw, Amount: amount, Status: StatusConfirming,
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

const (
	// scanReserve is the part of a pass kept for confirming deposits and
	// settling the forwarding transaction, which must not wait for a catch-up.
	scanReserve = 25 * time.Second
	// rescanStepsPerTick is how much of an admin's rescan one pass does.
	rescanStepsPerTick = 4

	// See secondLook. The delay is what a backend may lag without a deposit
	// being missed; delay and batch together stay below the 250 blocks of
	// history that some free nodes keep.
	secondLookDelay = 100
	secondLookBatch = 80
	secondLookSlice = 8 * time.Second
	secondLookRetry = time.Minute
	// When other providers have not managed for this many blocks, anyone may
	// answer; when nobody has for secondLookSkip blocks, the rest is skipped.
	secondLookAnyone = 800
	secondLookSkip   = 3200
)

// step is how many blocks are read before progress is saved, within limits. A
// pass that is cut short (a node fails, time runs out) keeps what it has done,
// so a long catch-up after downtime gets there in steps instead of starting
// over on every pass. A step that fails is made smaller: it may be too much
// for the nodes that are left, or for the time there is.
type step struct {
	purpose  string
	min, max uint64
}

var (
	scanStep   = step{"scan", 1, 800}
	rescanStep = step{"rescan", 1, 800}
	secondStep = step{"second look", 1, 200}
)

func (s *Service) stepSize(chain string, kind step) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.steps[chain+" "+kind.purpose]; n > 0 {
		return n
	}
	return kind.max
}

// noteStep adapts the step to what the nodes manage in the time there is.
func (s *Service) noteStep(chain string, kind step, blocks uint64, took time.Duration, err error) {
	size := s.stepSize(chain, kind)
	switch {
	case err != nil:
		size = max(size/4, kind.min)
	case blocks >= size && took < 5*time.Second:
		size = min(size*2, kind.max)
	default:
		return
	}
	s.mu.Lock()
	s.steps[chain+" "+kind.purpose] = size
	s.mu.Unlock()
}

// scanBudget is the part of a pass that reading blocks may use.
func scanBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-scanReserve))
}

// timeFor reports whether something that takes about d still fits.
func timeFor(ctx context.Context, d time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() == nil && (!ok || time.Until(deadline) > d)
}

// scanJob is what one pass reads with.
type scanJob struct {
	chain  Chain
	pool   *RPCPool
	tokens []Token
	byAddr map[Address]AddressRow
}

// recordTransfers stores every Transfer into one of `recipients` in blocks
// [lo, hi]. Rows that exist already are left alone. second asks for a second
// opinion: see RPCPool.SecondTransferLogs.
func (s *Service) recordTransfers(ctx context.Context, job scanJob, recipients []Address, lo, hi uint64, second bool) error {
	read := job.pool.TransferLogs
	if second {
		read = job.pool.SecondTransferLogs
	}
	for _, token := range job.tokens {
		for start := 0; start < len(recipients); start += recipientsPerQuery {
			end := min(start+recipientsPerQuery, len(recipients))
			if err := s.readTransfers(ctx, job, read, token, recipients[start:end], lo, hi); err != nil {
				return err
			}
		}
	}
	return nil
}

type readLogs func(ctx context.Context, token Address, recipients []Address, from, to uint64) ([]RPCLog, error)

// readTransfers stores the transfers of one token into `recipients` in blocks
// [lo, hi]. Anybody can make the answer longer than we read, by sending a
// deposit address thousands of empty transfers. Everybody else's deposits must
// not wait for that, so the question is split until the flood is alone. What is
// left is passed over only if two providers refuse it; if one does and the
// others are away, the scan waits for them.
func (s *Service) readTransfers(ctx context.Context, job scanJob, read readLogs, token Token, recipients []Address, lo, hi uint64) error {
	logs, err := read(ctx, token.Contract, recipients, lo, hi)
	switch {
	case errors.Is(err, errTooLarge) && lo < hi:
		mid := lo + (hi-lo)/2
		if err := s.readTransfers(ctx, job, read, token, recipients, lo, mid); err != nil {
			return err
		}
		return s.readTransfers(ctx, job, read, token, recipients, mid+1, hi)
	case errors.Is(err, errTooLarge) && len(recipients) > 1:
		mid := len(recipients) / 2
		if err := s.readTransfers(ctx, job, read, token, recipients[:mid], lo, hi); err != nil {
			return err
		}
		return s.readTransfers(ctx, job, read, token, recipients[mid:], lo, hi)
	case errors.Is(err, errTooLargeForAll):
		slog.Warn("[CryptoDeposit] one block holds more transfers to one address than any node returns",
			"chain", job.chain.Key, "address", recipients[0].Hex(), "block", lo)
		s.alert(ctx, true, "address_flooded:"+job.chain.Key+":"+s.dayKey(),
			"有人在用海量转账干扰一个充值地址",
			"网络："+job.chain.Name,
			"充值地址："+recipients[0].Hex(),
			fmt.Sprintf("跳过的区块：%d（只跳过这个地址，其他人不受影响）", lo),
			"处理：如果这个用户说充值没到账，请在后台用交易哈希补查。今天再有同样的情况只记日志，不再提醒。")
		return nil
	case err != nil:
		return err
	}
	for _, lg := range logs {
		d, ok := transferFromLog(job.chain, token, lg, job.byAddr)
		if !ok || d.BlockNumber < lo || d.BlockNumber > hi {
			continue
		}
		inserted, err := s.store.UpsertDeposit(ctx, d)
		if err != nil {
			return err
		}
		if inserted {
			slog.Info("[CryptoDeposit] deposit seen", "chain", job.chain.Key, "user", d.UserID,
				"token", d.TokenSymbol, "amount", d.Amount.String(), "tx", d.TxHash.Hex())
		}
	}
	return nil
}

// scan records every Transfer into a watched address between the cursor and
// the chain head, and returns how far it got. Deposits are recorded as soon as
// they are seen so the user gets feedback; they are credited later, by confirm.
func (s *Service) scan(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) (position uint64, err error) {
	state, err := s.store.ChainState(ctx, chain.Key)
	if err != nil {
		return 0, err
	}
	confirmations := uint64(cfg.Chains[chain.Key].Confirmations)
	var cursor uint64
	if state != nil {
		cursor = state.Cursor
	}
	if cursor == 0 {
		// First run: start near the head. No address is issued before the
		// scanner has a position (see hubVerified), so there is no history
		// to read.
		cursor = saturatingSub(head, confirmations)
	}
	if cursor > head {
		return cursor, fmt.Errorf("chain head %d is behind the scan cursor %d", head, cursor)
	}
	from := cursor + 1
	if head-cursor <= maxHeadSpread {
		// At the head, a few blocks are read again: a short reorganisation or
		// a backend a moment behind may have added something to them. While
		// catching up that would only slow it down.
		from = saturatingSub(from, scanOverlap)
	}
	to := head
	if to >= from && to-from+1 > maxBlocksPerTick {
		to = from + maxBlocksPerTick - 1
	}

	all, byAddr := s.watchSnapshot()
	job := scanJob{chain: chain, pool: pool, tokens: enabledTokens(cfg, chain), byAddr: byAddr}
	budget, cancel := scanBudget(ctx)
	defer cancel()
	position = cursor
	saved := false
	for lo := from; lo <= to; {
		hi := min(lo+s.stepSize(chain.Key, scanStep)-1, to)
		started := time.Now()
		if err := s.recordTransfers(budget, job, all, lo, hi, false); err != nil {
			s.noteStep(chain.Key, scanStep, hi-lo+1, 0, err)
			if budget.Err() == nil {
				return position, err
			}
			if saved {
				return position, nil // the next pass goes on from here, in smaller steps
			}
			return position, fmt.Errorf("blocks %d to %d take longer than one pass: %w", lo, hi, err)
		}
		if err := s.store.SaveScanProgress(ctx, chain.Key, max(hi, cursor), head); err != nil {
			return position, err
		}
		position, saved = max(hi, cursor), true
		took := time.Since(started)
		s.noteStep(chain.Key, scanStep, hi-lo+1, took, nil)
		lo = hi + 1
		if lo <= to && !timeFor(budget, took) {
			return position, nil // the next pass goes on from here
		}
	}
	if !saved {
		if err := s.store.SaveScanProgress(ctx, chain.Key, cursor, head); err != nil {
			return position, err
		}
	}
	s.secondLook(budget, job, all, state, position, head)
	s.rescan(budget, job, all, state)
	return position, nil
}

// secondLook reads every block once more, a minute after the scan and through
// another provider. A public endpoint is a pool of machines: one can report the
// current head while the next one, a few blocks behind, answers the log query
// with a short list and no error. scanOverlap covers a lag of seconds; this
// covers one of a minute, and a provider whose log index has stopped, so that
// a deposit missed that way still arrives on its own.
//
// It has its own position and a small share of the pass, and a failure is not
// a scanner outage: it is a safety net under a scan that works.
func (s *Service) secondLook(ctx context.Context, job scanJob, all []Address, state *ChainState, position, head uint64) {
	key := job.chain.Key
	limit := min(position, saturatingSub(head, secondLookDelay))
	var done uint64
	if state != nil {
		done = state.Second
	}
	save := func(to uint64) bool {
		if err := s.store.SaveSecondLook(ctx, key, done, to); err != nil {
			slog.Warn("[CryptoDeposit] cannot save the position of the second look", "chain", key, "error", err)
			return false
		}
		done = to
		return true
	}
	if done == 0 {
		save(limit) // first run
		return
	}
	if limit < done+secondLookBatch {
		return
	}
	s.mu.Lock()
	wait := s.now().Before(s.secondRetry[key])
	s.mu.Unlock()
	if wait {
		return
	}
	if limit-done > secondLookSkip {
		// Blocks this old have been read long after they were made, or
		// nobody serves them any more. The recent ones matter.
		slog.Warn("[CryptoDeposit] second look skips ahead", "chain", key, "from", done+1, "to", limit-secondLookAnyone)
		if !save(limit - secondLookAnyone) {
			return
		}
	}
	// If the other providers cannot do it, the regular one may, after a
	// while: its backends have had time to catch up.
	others := limit-done <= secondLookAnyone
	slice, cancel := context.WithTimeout(ctx, secondLookSlice)
	defer cancel()
	for done < limit && slice.Err() == nil {
		hi, started := min(done+s.stepSize(key, secondStep), limit), time.Now()
		if err := s.recordTransfers(slice, job, all, done+1, hi, others); err != nil {
			s.noteStep(key, secondStep, hi-done, 0, err)
			if slice.Err() == nil {
				slog.Info("[CryptoDeposit] second look put off", "chain", key, "from", done+1, "error", err)
				s.mu.Lock()
				s.secondRetry[key] = s.now().Add(secondLookRetry)
				s.mu.Unlock()
			}
			return
		}
		s.noteStep(key, secondStep, hi-done, time.Since(started), nil)
		if !save(hi) {
			return
		}
	}
	if done >= limit {
		job.pool.secondLookDone()
	}
}

// rescan works through a block range an admin asked to be read again. It is
// kept apart from the scan cursor and runs after the regular scan, a few
// steps per pass: new deposits keep showing up at once while an old range
// is being re-read, however long that takes. A failure here is not a scanner
// outage; it is reported when it lasts.
func (s *Service) rescan(ctx context.Context, job scanJob, all []Address, state *ChainState) {
	key := job.chain.Key
	if state == nil || state.RescanTo == 0 || state.RescanFrom > state.RescanTo {
		s.mu.Lock()
		delete(s.rescanFailing, key)
		s.mu.Unlock()
		return
	}
	lo := state.RescanFrom
	for i := 0; i < rescanStepsPerTick && lo <= state.RescanTo; i++ {
		if ctx.Err() != nil {
			return
		}
		hi, started := min(lo+s.stepSize(key, rescanStep)-1, state.RescanTo), time.Now()
		err := s.recordTransfers(ctx, job, all, lo, hi, false)
		s.noteStep(key, rescanStep, hi-lo+1, time.Since(started), err)
		if err != nil {
			if ctx.Err() == nil { // else: out of time, not a failure
				s.noteRescanFailure(ctx, job.chain, lo, err)
			}
			return
		}
		moved, err := s.store.AdvanceRescan(ctx, key, lo, hi+1)
		if err != nil {
			slog.Warn("[CryptoDeposit] cannot save rescan progress", "chain", key, "error", err)
			return
		}
		if !moved {
			return // the range was changed meanwhile: the next pass reads it afresh
		}
		// Progress, however slow, is not being stuck.
		s.mu.Lock()
		delete(s.rescanFailing, key)
		s.mu.Unlock()
		lo = hi + 1
	}
}

func (s *Service) noteRescanFailure(ctx context.Context, chain Chain, block uint64, err error) {
	s.mu.Lock()
	since, failing := s.rescanFailing[chain.Key]
	if !failing {
		since = s.now()
		s.rescanFailing[chain.Key] = since
	}
	s.mu.Unlock()
	slog.Warn("[CryptoDeposit] rescan step failed", "chain", chain.Key, "block", block, "error", err)
	if s.now().Sub(since) < rescanStuckAfter {
		return
	}
	s.alert(ctx, false, "rescan_stuck:"+chain.Key+":"+s.dayKey(),
		"补扫旧区块进行不下去",
		"链："+chain.Name,
		fmt.Sprintf("卡在区块：%d", block),
		"原因："+truncate(err.Error(), 200),
		"说明：新充值不受影响，照常到账。免费节点常常不提供太久以前的记录；可以在后台「USDT 充值 → 设置」里取消补扫，改用交易哈希逐笔补查。")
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
	verdictUnreadable                  // the transaction is too large to be checked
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

// verifyDeposit asks the endpoints one by one for the transaction receipt.
// The deposit is confirmed when endpoints of two different operators each
// return a successful receipt holding this exact transfer in this exact block,
// each see the block buried under enough confirmations, and each call it
// finalized. One node, however honest it looks, is never enough to add
// balance, and a block that could still be replaced is not either.
func (s *Service) verifyDeposit(ctx context.Context, chain Chain, pool *RPCPool, d Deposit, confirmations uint64) (verdict, string) {
	agree, sees, denies, tooLarge := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	answered, unknown, contradicted, notFinal := 0, 0, 0, 0
	for _, ep := range pool.Endpoints() {
		if ctx.Err() != nil {
			break
		}
		operator := operatorFor(ep, s.allowPrivateRPC)
		if agree[operator] {
			continue
		}
		if pool.verifyChain(ctx, ep) != nil {
			continue
		}
		receipt, err := pool.ReceiptOn(ctx, ep, d.TxHash)
		if errors.Is(err, errTooLarge) {
			if tooLarge[operator] = true; len(tooLarge) >= 2 {
				return verdictUnreadable, "the transaction is too large to be checked automatically"
			}
			continue
		}
		if err != nil {
			continue
		}
		answered++
		if receipt == nil {
			// Many nodes forget transactions after a while. For an old one
			// "unknown" is no objection to those that still have it.
			unknown++
			if pool.highestHeadSeen() < d.BlockNumber+receiptsKept {
				denies[operator] = true
			}
			continue
		}
		proves, _ := receiptProves(receipt, d)
		if !proves {
			contradicted++
			denies[operator] = true
			continue
		}
		sees[operator] = true
		head, err := pool.BlockNumberOn(ctx, ep)
		if err != nil || head+1 < d.BlockNumber+confirmations {
			continue
		}
		if final, err := pool.FinalOn(ctx, ep, d.BlockNumber); err != nil || !final {
			notFinal++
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
	case len(denies) >= 2 && len(denies) > len(sees):
		// Most providers do not have it. One that made it up vouches for it
		// for ever; its word must not keep the row open.
		return verdictContradicted, fmt.Sprintf("%d independent nodes do not have this transfer, %d do", len(denies), len(sees))
	case contradicted > 0 && len(agree) == 0 && answered >= 2 && contradicted+unknown == answered:
		return verdictContradicted, "nodes report the transaction without this transfer, or in another block"
	case notFinal > 0:
		return verdictPending, fmt.Sprintf("%d of 2 independent nodes confirmed; %d see the transfer but do not call its block final yet", len(agree), notFinal)
	default:
		return verdictPending, fmt.Sprintf("%d of 2 independent nodes confirmed", len(agree))
	}
}

const (
	// A deposit no node can find for this long was reorganised away.
	goneAfter = 20 * time.Minute
	// receiptsKept is about a day of blocks: every node still has the receipts
	// of transactions younger than that.
	receiptsKept = 192_000
	// A deposit that could not be confirmed this many times is looked at less
	// often: checking it again and again takes time away from the others.
	confirmTries = 20
	confirmPause = 30 * time.Second
	// A deposit stuck unconfirmed for this long is reported once.
	stuckAfter = 15 * time.Minute
)

// errDepositChanged means that a deposit row no longer describes the transfer
// that was verified and paid: a node reported it differently in between.
var errDepositChanged = errors.New("the deposit row was changed meanwhile")

// confirm credits every recorded deposit that is deep enough and verified.
func (s *Service) confirm(ctx context.Context, cfg Config, chain Chain, pool *RPCPool, head uint64) {
	confirmations := uint64(cfg.Chains[chain.Key].Confirmations)
	// Transfers below the minimum are never credited, so there is nothing to
	// verify about them. They are closed in one statement, without asking a
	// node: thousands of tiny transfers cost their sender next to nothing and
	// must not make everybody else's deposit wait in the queue behind them.
	if head+1 >= confirmations {
		if _, err := s.store.CloseBelowMinimum(ctx, chain.Key, cfg.MinDepositAmount(), head+1-confirmations,
			"below the minimum deposit of "+cfg.MinDeposit); err != nil {
			slog.Warn("[CryptoDeposit] cannot close deposits below the minimum", "chain", chain.Key, "error", err)
		}
	}
	pending, err := s.store.DepositsToConfirm(ctx, chain.Key, saturatingSub(head+1, confirmations), 200)
	if err != nil {
		slog.Warn("[CryptoDeposit] cannot list confirming deposits", "chain", chain.Key, "error", err)
		return
	}
	unreadable := map[Hash]string{} // one transaction can hold hundreds of deposits: fetch it once
	for _, d := range pending {
		if ctx.Err() != nil {
			return
		}
		v, note := verdictUnreadable, unreadable[d.TxHash]
		if note == "" {
			v, note = s.verifyDeposit(ctx, chain, pool, d, confirmations)
		}
		age := s.now().Sub(d.DetectedAt)
		switch v {
		case verdictConfirmed:
			s.credit(ctx, cfg, chain, d)
		case verdictUnreadable:
			unreadable[d.TxHash] = note
			_ = s.store.MarkDepositStatus(ctx, d, StatusDropped, note)
			s.alert(ctx, true, "unreadable:"+d.TxHash.Hex(),
				"一笔充值所在的交易大得不正常，没有自动入账",
				"用户：#"+strconv.FormatInt(d.UserID, 10),
				"金额："+d.Amount.String()+" "+d.TokenSymbol+"（同一笔交易里可能还有别的）",
				"交易："+chain.ExplorerTx+d.TxHash.Hex(),
				"说明：正常转账不会这样，多半是有人故意拖慢入账。钱已经在充值地址里。",
				"处理：在浏览器核对这笔交易，确认是真的再手工给用户加余额。")
		case verdictGone, verdictContradicted:
			if age >= goneAfter {
				_ = s.store.MarkDepositStatus(ctx, d, StatusDropped, note)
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

// depositIdentity derives the order number of a deposit. The same transfer
// always maps to the same out_trade_no, which is what makes crediting
// idempotent across retries, restarts and instances.
//
// Anyone can compute this value from the chain, so it must never double as a
// credential. In particular the order's redeem code is not derived here: a
// predictable code could be redeemed by somebody else through the public
// redeem endpoint in the moment between its creation and its use.
func depositIdentity(chain string, txHash Hash, logIndex int) string {
	digest := Keccak256([]byte("birdapi:crypto-deposit:"+chain+":"), txHash[:], []byte(":"+strconv.Itoa(logIndex)))
	return "CD" + hex.EncodeToString(digest[:])[:38]
}

func (s *Service) credit(ctx context.Context, cfg Config, chain Chain, d Deposit) {
	if d.Amount.LessThan(cfg.MinDepositAmount()) {
		_ = s.store.MarkDepositStatus(ctx, d, StatusBelowMin, "below the minimum deposit of "+cfg.MinDeposit)
		return
	}
	rate := cfg.Rate()
	creditAmount := d.Amount.Mul(rate).Round(2)
	if creditAmount.Sign() <= 0 {
		_ = s.store.MarkDepositStatus(ctx, d, StatusBelowMin, "credit rounds to zero")
		return
	}
	if s.orders == nil {
		_ = s.store.NoteDepositFailure(ctx, d.ID, "order host unavailable")
		return
	}
	// A transaction is in one block only. If one of its transfers was already
	// credited from a different block, the chain was rewritten after we paid,
	// and this is the same money under a new log index: its identity differs,
	// so the order number would not catch it.
	paidElsewhere, err := s.store.CreditedInAnotherBlock(ctx, d.Chain, d.TxHash, d.BlockHash)
	if err != nil {
		_ = s.store.NoteDepositFailure(ctx, d.ID, "check for an earlier credit: "+err.Error())
		return
	}
	if paidElsewhere {
		_ = s.store.MarkDepositStatus(ctx, d, StatusDropped, "already credited from another block")
		s.alert(ctx, true, "credited_elsewhere:"+d.TxHash.Hex(),
			"同一笔交易换了区块又出现，已拦下，没有重复入账",
			"用户：#"+strconv.FormatInt(d.UserID, 10),
			"金额："+d.Amount.String()+" "+d.TokenSymbol,
			"交易："+chain.ExplorerTx+d.TxHash.Hex(),
			"说明：链在我们入账之后被改写过，极少见。请人工核对这笔交易和该用户的充值记录。")
		return
	}
	res, err := s.orders.CreditDeposit(ctx, CreditRequest{
		UserID: d.UserID, OutTradeNo: depositIdentity(d.Chain, d.TxHash, d.LogIndex),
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
	if err := s.store.MarkDepositCredited(ctx, d, res.OrderID, usedRate, credited); err != nil {
		// The balance is in; only our own bookkeeping is behind. The next
		// pass finds the same order and finishes the row.
		slog.Error("[CryptoDeposit] credited but could not close the deposit row", "deposit", d.ID, "error", err)
		return
	}
	slog.Info("[CryptoDeposit] deposit credited", "deposit", d.ID, "user", d.UserID, "token", d.TokenSymbol,
		"amount", d.Amount.String(), "credited", credited.String(), "order", res.OrderID)
}
