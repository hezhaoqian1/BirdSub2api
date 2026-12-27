package cryptodeposit

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Errors the HTTP layer translates into user-facing messages.
var (
	// ErrDisabled: the admin switch is off.
	ErrDisabled = errors.New("crypto deposit is switched off")
	// ErrUnavailable: the on-chain self-check has not passed (yet).
	ErrUnavailable = errors.New("crypto deposit is temporarily unavailable")
	// ErrRateLimited: too many tx lookups from one user.
	ErrRateLimited = errors.New("too many lookups, try again in a minute")
	// ErrBadTxHash: not a 32-byte hex transaction hash.
	ErrBadTxHash = errors.New("not a transaction hash")
	// ErrUnknownChain: not a chain this build knows.
	ErrUnknownChain = errors.New("unknown chain")
	// ErrNodesBusy: no chain node answered a lookup. Nothing is wrong with the
	// transaction; the user can simply try again.
	ErrNodesBusy = errors.New("the chain nodes did not answer")
	// ErrAddressLimit: today's quota of new deposit addresses is used up.
	ErrAddressLimit = errors.New("too many new deposit addresses today")
)

// Reasons Info reports when deposits are not available.
const (
	ReasonNotConfigured = "not_configured"
	ReasonDisabled      = "disabled"
	ReasonUnverified    = "unverified"
)

// hubFreshFor is how old a passed self-check may be before the service stops
// handing out deposit addresses. The leader repeats the check every five
// minutes, so a stale verdict means no instance is watching the chain.
const hubFreshFor = 30 * time.Minute

// ---------------------------------------------------------------------------
// User API
// ---------------------------------------------------------------------------

// TokenInfo describes one accepted token.
type TokenInfo struct {
	Symbol   string `json:"symbol"`
	Contract string `json:"contract"`
	Decimals int    `json:"decimals"`
}

// NetworkInfo is what the deposit page shows for one chain.
type NetworkInfo struct {
	Chain            string      `json:"chain"`
	Name             string      `json:"name"`
	Standard         string      `json:"standard"`
	NativeSymbol     string      `json:"native_symbol"`
	Tokens           []TokenInfo `json:"tokens"`
	Confirmations    int         `json:"confirmations"`
	EstimatedSeconds int         `json:"estimated_seconds"`
	ExplorerTx       string      `json:"explorer_tx"`
	ExplorerAddress  string      `json:"explorer_address"`
}

// UserInfo is everything the deposit page needs.
type UserInfo struct {
	Available  bool          `json:"available"`
	Reason     string        `json:"reason,omitempty"`
	CreditRate string        `json:"credit_rate"`
	MinDeposit string        `json:"min_deposit"`
	Networks   []NetworkInfo `json:"networks"`
	// Address is empty until the user asks for one.
	Address string `json:"address"`
}

// DepositView is a deposit as shown to its owner (and, with the admin-only
// fields filled, to an administrator).
type DepositView struct {
	ID            int64      `json:"id"`
	Chain         string     `json:"chain"`
	Network       string     `json:"network"`
	Token         string     `json:"token"`
	Amount        string     `json:"amount"`
	Status        string     `json:"status"`
	Confirmations int        `json:"confirmations"`
	Required      int        `json:"required_confirmations"`
	CreditAmount  string     `json:"credit_amount,omitempty"`
	CreditRate    string     `json:"credit_rate,omitempty"`
	TxHash        string     `json:"tx_hash"`
	ExplorerURL   string     `json:"explorer_url"`
	DetectedAt    time.Time  `json:"detected_at"`
	CreditedAt    *time.Time `json:"credited_at,omitempty"`

	// Admin only.
	UserID    int64  `json:"user_id,omitempty"`
	UserEmail string `json:"user_email,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Block     uint64 `json:"block,omitempty"`
	OrderID   *int64 `json:"order_id,omitempty"`
	Swept     *bool  `json:"swept,omitempty"`
	Note      string `json:"note,omitempty"`
}

func (s *Service) networks(cfg Config) []NetworkInfo {
	var out []NetworkInfo
	for _, key := range cfg.EnabledChains() {
		chain, ok := LookupChain(key)
		if !ok {
			continue
		}
		cc := cfg.Chains[key]
		n := NetworkInfo{
			Chain: chain.Key, Name: chain.Name, Standard: chain.Standard, NativeSymbol: chain.NativeSymbol,
			Confirmations: cc.Confirmations, ExplorerTx: chain.ExplorerTx, ExplorerAddress: chain.ExplorerAddress,
			// Block time for the confirmations, two scanner passes, and a
			// little slack for the second node to catch up.
			EstimatedSeconds: (cc.Confirmations*chain.BlockMillis+999)/1000 + 2*cfg.ScanIntervalSeconds + 10,
		}
		for _, t := range enabledTokens(cfg, chain) {
			n.Tokens = append(n.Tokens, TokenInfo{Symbol: t.Symbol, Contract: t.Contract.Hex(), Decimals: t.Decimals})
		}
		out = append(out, n)
	}
	return out
}

// hubVerified reports whether every enabled chain passed a recent self-check
// and is being scanned. The self-check needs one node, scanning needs two: an
// address handed out before the scanner has a position could receive money in
// blocks the scanner will then start behind of.
func (s *Service) hubVerified(ctx context.Context, cfg Config) (bool, error) {
	chains := cfg.EnabledChains()
	if len(chains) == 0 {
		return false, nil
	}
	for _, key := range chains {
		state, err := s.store.ChainState(ctx, key)
		if err != nil {
			return false, err
		}
		if state == nil || state.Cursor == 0 {
			return false, nil
		}
		hub := parseHubStatus(state.HubStatus)
		if !hub.Verified || s.now().Sub(hub.CheckedAt) > hubFreshFor {
			return false, nil
		}
	}
	return true, nil
}

// availability says whether deposits can be offered right now, and why not.
func (s *Service) availability(ctx context.Context) (Config, string, error) {
	cfg, err := s.config(ctx)
	if err != nil {
		return cfg, "", err
	}
	if !s.Configured() {
		return cfg, ReasonNotConfigured, nil
	}
	if !cfg.Enabled {
		return cfg, ReasonDisabled, nil
	}
	ok, err := s.hubVerified(ctx, cfg)
	if err != nil {
		return cfg, "", err
	}
	if !ok {
		return cfg, ReasonUnverified, nil
	}
	return cfg, "", nil
}

// Info returns the deposit page data for a user. It never creates an address.
func (s *Service) Info(ctx context.Context, userID int64) (UserInfo, error) {
	cfg, reason, err := s.availability(ctx)
	if err != nil {
		return UserInfo{}, err
	}
	info := UserInfo{Available: reason == "", Reason: reason, CreditRate: cfg.CreditRate, MinDeposit: cfg.MinDeposit}
	if !info.Available {
		return info, nil
	}
	info.Networks = s.networks(cfg)
	row, err := s.store.AddressOfUser(ctx, userID, s.pins.Hub)
	if err != nil {
		return UserInfo{}, err
	}
	if row != nil {
		address, err := s.displayAddress(ctx, *row)
		if err != nil {
			return UserInfo{Reason: ReasonUnverified, CreditRate: cfg.CreditRate, MinDeposit: cfg.MinDeposit}, nil
		}
		info.Address = address
	}
	return info, nil
}

// displayAddress is the only way an address gets in front of a user. It never
// returns one that this process cannot derive from the pins: a row that does
// not match would send the user's money somewhere the forwarder cannot reach,
// or to whoever edited the database.
func (s *Service) displayAddress(ctx context.Context, row AddressRow) (string, error) {
	hub, initCodeHash := s.pins.Hub, s.pins.InitCodeHash
	if row.Hub != hub || row.InitCodeHash != initCodeHash || !row.genuine() {
		s.alertTampered(ctx, row)
		return "", ErrUnavailable
	}
	return row.Address.Hex(), nil
}

// EnsureAddress returns the user's deposit address, creating it on first use.
func (s *Service) EnsureAddress(ctx context.Context, userID int64) (string, error) {
	if userID <= 0 {
		return "", errors.New("invalid user")
	}
	_, reason, err := s.availability(ctx)
	if err != nil {
		return "", err
	}
	switch reason {
	case "":
	case ReasonNotConfigured:
		return "", ErrNotConfigured
	case ReasonDisabled:
		return "", ErrDisabled
	default:
		return "", ErrUnavailable
	}
	hub, initCodeHash := s.pins.Hub, s.pins.InitCodeHash
	existing, err := s.store.AddressOfUser(ctx, userID, hub)
	if err != nil {
		return "", err
	}
	if existing == nil {
		// A new address is watched from now on, in every scan pass. Anyone
		// with an account can ask for one, so the number issued per day is
		// capped: enough for any real day, far too few to slow scanning down.
		cfg, err := s.config(ctx)
		if err != nil {
			return "", err
		}
		issued, err := s.store.CountAddressesSince(ctx, s.now().Add(-24*time.Hour))
		if err != nil {
			return "", err
		}
		if issued >= cfg.AddressDailyLimit {
			s.alert(ctx, true, "address_limit:"+s.dayKey(),
				"今天新开的充值地址达到上限，已暂停发新地址",
				fmt.Sprintf("上限：%d 个 / 24 小时，已发：%d 个", cfg.AddressDailyLimit, issued),
				"说明：已有地址的用户照常充值、照常到账。新用户暂时拿不到地址。",
				"如果是正常增长，到后台「USDT 充值 → 设置」把上限调高；如果是有人批量注册刷地址，先处理这些账号。")
			return "", ErrAddressLimit
		}
	}
	row, err := s.store.AllocateAddress(ctx, userID, hub, initCodeHash, func(index uint64) Address {
		return DepositAddress(hub, initCodeHash, index)
	})
	if err != nil {
		return "", err
	}
	return s.displayAddress(ctx, *row)
}

func (s *Service) heads(ctx context.Context, chains []string) map[string]uint64 {
	out := map[string]uint64{}
	for _, key := range chains {
		if state, err := s.store.ChainState(ctx, key); err == nil && state != nil {
			out[key] = state.Head
		}
	}
	return out
}

func depositView(d Deposit, cfg Config, heads map[string]uint64) DepositView {
	chain, _ := LookupChain(d.Chain)
	required := cfg.Chains[d.Chain].Confirmations
	if required <= 0 {
		required = chain.DefaultConfirmations
	}
	v := DepositView{
		ID: d.ID, Chain: d.Chain, Network: chain.Standard, Token: d.TokenSymbol, Amount: d.Amount.String(),
		Status: d.Status, Required: required, TxHash: d.TxHash.Hex(), ExplorerURL: chain.ExplorerTx + d.TxHash.Hex(),
		DetectedAt: d.DetectedAt, CreditedAt: d.CreditedAt,
	}
	switch d.Status {
	case StatusCredited, StatusBelowMin:
		v.Confirmations = required
	case StatusConfirming:
		if head := heads[d.Chain]; head >= d.BlockNumber {
			v.Confirmations = int(min(head-d.BlockNumber+1, uint64(required)))
		}
	}
	if d.CreditAmount.Valid {
		v.CreditAmount = d.CreditAmount.Decimal.StringFixed(2)
	}
	if d.CreditRate.Valid {
		v.CreditRate = d.CreditRate.Decimal.String()
	}
	return v
}

// Deposits lists a user's recent deposits with confirmation progress.
func (s *Service) Deposits(ctx context.Context, userID int64, limit int) ([]DepositView, error) {
	if !s.Configured() {
		return []DepositView{}, nil
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.UserDeposits(ctx, userID, limit)
	if err != nil {
		return nil, err
	}
	heads := s.heads(ctx, KnownChains())
	out := make([]DepositView, 0, len(rows))
	for _, d := range rows {
		out = append(out, depositView(d, cfg, heads))
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Looking a transaction up by hash
// ---------------------------------------------------------------------------

// Lookup outcomes.
const (
	LookupFound      = "found"       // transfers to a deposit address were recorded
	LookupNotFound   = "not_found"   // no node knows the transaction (yet)
	LookupFailed     = "failed"      // the transaction reverted on-chain
	LookupNoTransfer = "no_transfer" // it succeeded but sent nothing to the address
)

// LookupResult answers "I paid, where is my money?".
type LookupResult struct {
	Status   string        `json:"status"`
	Deposits []DepositView `json:"deposits"`
}

const (
	verifyPerMinute = 5
	// verifyPerMinuteAll bounds lookups of all users together, per instance:
	// each one asks the same free nodes the scanner depends on.
	verifyPerMinuteAll = 60
	lookupTimeout      = 20 * time.Second
)

func (s *Service) allowLookup(userID int64) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	hits := s.verifyHits[userID][:0]
	for _, at := range s.verifyHits[userID] {
		if now.Sub(at) < time.Minute {
			hits = append(hits, at)
		}
	}
	recent := s.verifyAll[:0]
	for _, at := range s.verifyAll {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	s.verifyAll = recent
	if len(hits) >= verifyPerMinute || len(recent) >= verifyPerMinuteAll {
		s.verifyHits[userID] = hits
		return false
	}
	s.verifyHits[userID] = append(hits, now)
	s.verifyAll = append(s.verifyAll, now)
	if len(s.verifyHits) > 5000 {
		for id, list := range s.verifyHits {
			if len(list) == 0 || now.Sub(list[len(list)-1]) >= time.Minute {
				delete(s.verifyHits, id)
			}
		}
	}
	return true
}

var txHashPattern = regexp.MustCompile(`(?i)(?:^|[^0-9a-f])(?:0x)?([0-9a-f]{64})(?:$|[^0-9a-f])`)

// parseUserTxHash reads a transaction hash the way people paste it: with or
// without 0x, in either case, or as a block-explorer link.
func parseUserTxHash(raw string) (Hash, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > 300 {
		return Hash{}, ErrBadTxHash
	}
	m := txHashPattern.FindStringSubmatch(raw)
	if m == nil {
		return Hash{}, ErrBadTxHash
	}
	h, err := ParseHash("0x" + strings.ToLower(m[1]))
	if err != nil {
		return Hash{}, ErrBadTxHash
	}
	return h, nil
}

// lookup fetches a transaction's receipt and records every transfer in it
// that pays a deposit address accepted by `owner`. Recording is all it does:
// the deposit is credited by the background pass, under the same two-node
// rule as a deposit the scanner found by itself.
func (s *Service) lookup(ctx context.Context, cfg Config, txHash Hash, owner func(Address) (*AddressRow, error)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	status := LookupNotFound
	for _, key := range cfg.EnabledChains() {
		chain, _ := LookupChain(key)
		pool := s.pool(chain, cfg.Chains[key].RPC)
		receipt, err := pool.Receipt(ctx, txHash)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrNodesBusy, err)
		}
		if receipt == nil {
			continue
		}
		if st, err := ParseHexUint64(receipt.Status); err != nil || st != 1 {
			status = LookupFailed
			continue
		}
		if status == LookupNotFound {
			status = LookupNoTransfer
		}
		for _, lg := range receipt.Logs {
			if len(lg.Topics) != 3 {
				continue
			}
			emitter, err := ParseAddress(lg.Address)
			if err != nil {
				continue
			}
			token, ok := chain.TokenByContract(emitter)
			if !ok || !tokenEnabled(cfg, chain, token) {
				continue
			}
			toWord, err := ParseHash(lg.Topics[2])
			if err != nil {
				continue
			}
			to, err := WordAddress(toWord)
			if err != nil {
				continue
			}
			row, err := owner(to)
			if err != nil {
				return "", err
			}
			if row == nil {
				continue
			}
			d, ok := transferFromLog(chain, token, lg, map[Address]AddressRow{to: *row})
			if !ok {
				continue
			}
			if _, err := s.store.UpsertDeposit(ctx, d); err != nil {
				return "", err
			}
			status = LookupFound
		}
	}
	return status, nil
}

func tokenEnabled(cfg Config, chain Chain, token Token) bool {
	for _, t := range enabledTokens(cfg, chain) {
		if t.Contract == token.Contract {
			return true
		}
	}
	return false
}

// LookupTx lets a user report a transaction the scanner has not shown yet.
// Only transfers into the user's own deposit address are recorded.
func (s *Service) LookupTx(ctx context.Context, userID int64, rawHash string) (LookupResult, error) {
	res := LookupResult{Status: LookupNotFound, Deposits: []DepositView{}}
	if !s.Configured() {
		return res, ErrNotConfigured
	}
	txHash, err := parseUserTxHash(rawHash)
	if err != nil {
		return res, ErrBadTxHash
	}
	if !s.allowLookup(userID) {
		return res, ErrRateLimited
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return res, err
	}
	mine, err := s.store.AddressOfUser(ctx, userID, s.pins.Hub)
	if err != nil {
		return res, err
	}
	if mine == nil {
		res.Status = LookupNoTransfer
		return res, nil
	}
	if _, err := s.displayAddress(ctx, *mine); err != nil {
		return res, err
	}
	status, err := s.lookup(ctx, cfg, txHash, func(to Address) (*AddressRow, error) {
		if to == mine.Address {
			return mine, nil
		}
		return nil, nil
	})
	if err != nil {
		return res, err
	}
	res.Status = status
	if status == LookupFound {
		rows, err := s.store.UserDeposits(ctx, userID, 100)
		if err != nil {
			return res, err
		}
		heads := s.heads(ctx, KnownChains())
		for _, d := range rows {
			if d.TxHash == txHash {
				res.Deposits = append(res.Deposits, depositView(d, cfg, heads))
			}
		}
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// Admin API
// ---------------------------------------------------------------------------

// ChainStatus is the admin view of one chain.
type ChainStatus struct {
	Chain        string    `json:"chain"`
	Name         string    `json:"name"`
	Standard     string    `json:"standard"`
	NativeSymbol string    `json:"native_symbol"`
	Enabled      bool      `json:"enabled"`
	Head         uint64    `json:"head"`
	Cursor       uint64    `json:"cursor"`
	Lag          uint64    `json:"lag"`
	ScannedAt    time.Time `json:"scanned_at"`
	ScanStale    bool      `json:"scan_stale"`
	// RescanRemaining is how many blocks of an admin's rescan are still to do.
	RescanRemaining uint64    `json:"rescan_remaining"`
	Hub             HubStatus `json:"hub"`
	OperatorBalance string    `json:"operator_balance"`
	LowGas          bool      `json:"low_gas"`
	ExplorerTx      string    `json:"explorer_tx"`
	ExplorerAddress string    `json:"explorer_address"`
}

// StatsView is Stats with money as strings.
type StatsView struct {
	AddressCount    int    `json:"address_count"`
	DepositCount    int    `json:"deposit_count"`
	TotalAmount     string `json:"total_amount"`
	TotalCredit     string `json:"total_credit"`
	TodayAmount     string `json:"today_amount"`
	TodayCount      int    `json:"today_count"`
	ConfirmingCount int    `json:"confirming_count"`
	UnsweptAmount   string `json:"unswept_amount"`
	SweptAmount     string `json:"swept_amount"`
	SweepFees       string `json:"sweep_fees"`
}

// AdminStatus is the top of the admin page.
type AdminStatus struct {
	Configured   bool          `json:"configured"`
	ConfigError  string        `json:"config_error,omitempty"`
	Enabled      bool          `json:"enabled"`
	Hub          string        `json:"hub"`
	Treasury     string        `json:"treasury"`
	InitCodeHash string        `json:"init_code_hash"`
	Operator     string        `json:"operator"`
	Chains       []ChainStatus `json:"chains"`
	Stats        StatsView     `json:"stats"`
	CreditRate   string        `json:"credit_rate"`
}

// Status reports the health of the whole feature.
func (s *Service) Status(ctx context.Context) (AdminStatus, error) {
	out := AdminStatus{Configured: s.Configured(), Chains: []ChainStatus{}}
	if s.pinsErr != nil {
		out.ConfigError = s.pinsErr.Error()
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return out, err
	}
	out.Enabled, out.CreditRate = cfg.Enabled, cfg.CreditRate
	if !s.Configured() {
		return out, nil
	}
	out.Hub, out.Treasury, out.InitCodeHash = s.pins.Hub.Hex(), s.pins.Treasury.Hex(), s.pins.InitCodeHash.Hex()
	if s.pins.Operator != nil {
		out.Operator = s.pins.Operator.Address().Hex()
	}
	for _, key := range KnownChains() {
		chain, _ := LookupChain(key)
		cc := cfg.Chains[key]
		cs := ChainStatus{
			Chain: key, Name: chain.Name, Standard: chain.Standard, NativeSymbol: chain.NativeSymbol, Enabled: cc.Enabled,
			ExplorerTx: chain.ExplorerTx, ExplorerAddress: chain.ExplorerAddress, ScanStale: cc.Enabled,
		}
		state, err := s.store.ChainState(ctx, key)
		if err != nil {
			return out, err
		}
		if state != nil {
			cs.Head, cs.Cursor, cs.ScannedAt = state.Head, state.Cursor, state.UpdatedAt
			cs.Lag = saturatingSub(state.Head, state.Cursor)
			if state.RescanTo > 0 && state.RescanTo >= state.RescanFrom {
				cs.RescanRemaining = state.RescanTo - state.RescanFrom + 1
			}
			cs.Hub = parseHubStatus(state.HubStatus)
			cs.ScanStale = cc.Enabled && (s.now().Sub(state.UpdatedAt) > 2*time.Minute ||
				s.now().Sub(state.HeadMovedAt) > 2*time.Minute || cs.Lag > maxScanLag)
			if state.OperatorBalance.Valid {
				cs.OperatorBalance = state.OperatorBalance.Decimal.Round(6).String()
				cs.LowGas = state.OperatorBalance.Decimal.LessThan(cfg.LowGas())
			}
		}
		if cs.Hub.Problems == nil {
			cs.Hub.Problems = []string{}
		}
		out.Chains = append(out.Chains, cs)
	}
	now := s.now().In(s.loc)
	stats, err := s.store.Stats(ctx, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc))
	if err != nil {
		return out, err
	}
	out.Stats = StatsView{
		AddressCount: stats.AddressCount, DepositCount: stats.DepositCount,
		TotalAmount: stats.TotalAmount.Round(2).String(), TotalCredit: stats.TotalCredit.StringFixed(2),
		TodayAmount: stats.TodayAmount.Round(2).String(), TodayCount: stats.TodayCount,
		ConfirmingCount: stats.ConfirmingCount, UnsweptAmount: stats.UnsweptAmount.Round(2).String(),
		SweptAmount: stats.SweptAmount.Round(2).String(), SweepFees: stats.SweepFees.Round(6).String(),
	}
	return out, nil
}

// ChainOption tells the settings form what a chain supports.
type ChainOption struct {
	Chain                string      `json:"chain"`
	Name                 string      `json:"name"`
	Standard             string      `json:"standard"`
	NativeSymbol         string      `json:"native_symbol"`
	Tokens               []TokenInfo `json:"tokens"`
	DefaultRPC           []string    `json:"default_rpc"`
	DefaultConfirmations int         `json:"default_confirmations"`
}

// ConfigView is the settings form's data.
type ConfigView struct {
	Config  Config        `json:"config"`
	Options []ChainOption `json:"options"`
}

// GetConfig returns the stored configuration and what can be chosen.
func (s *Service) GetConfig(ctx context.Context) (ConfigView, error) {
	cfg, err := s.config(ctx)
	if err != nil {
		return ConfigView{}, err
	}
	view := ConfigView{Config: cfg}
	for _, key := range KnownChains() {
		chain, _ := LookupChain(key)
		opt := ChainOption{
			Chain: key, Name: chain.Name, Standard: chain.Standard, NativeSymbol: chain.NativeSymbol,
			DefaultRPC: append([]string(nil), chain.DefaultRPC...), DefaultConfirmations: chain.DefaultConfirmations,
		}
		for _, t := range chain.Tokens {
			opt.Tokens = append(opt.Tokens, TokenInfo{Symbol: t.Symbol, Contract: t.Contract.Hex(), Decimals: t.Decimals})
		}
		view.Options = append(view.Options, opt)
	}
	return view, nil
}

// UpdateConfig validates and stores a new configuration.
func (s *Service) UpdateConfig(ctx context.Context, in Config) (Config, error) {
	cfg, err := normalizeConfig(in, s.allowPrivateRPC)
	if err != nil {
		return Config{}, err
	}
	if cfg.Enabled && !s.Configured() {
		return Config{}, fmt.Errorf("set %s, %s and %s before switching deposits on", EnvHub, EnvTreasury, EnvInitCodeHash)
	}
	if err := s.saveConfig(ctx, cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// EndpointProbe is the result of testing one RPC endpoint.
type EndpointProbe struct {
	Host      string `json:"host"`
	Operator  string `json:"operator"`
	OK        bool   `json:"ok"`
	Head      uint64 `json:"head"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
	// CanScan: the endpoint answers the scanner's own log query, so it can
	// find deposits. An endpoint that is OK but cannot scan is still useful:
	// it can confirm a deposit another endpoint found, and send transactions.
	CanScan   bool   `json:"can_scan"`
	ScanError string `json:"scan_error,omitempty"`
}

// ProbeEndpoints tests endpoints from this instance: do they answer, do they
// serve the right chain, how far along are they, and can they answer the
// scanner's log query. With an empty list it tests the configured ones.
func (s *Service) ProbeEndpoints(ctx context.Context, chainKey string, urls []string) ([]EndpointProbe, error) {
	chain, ok := LookupChain(chainKey)
	if !ok {
		return nil, ErrUnknownChain
	}
	if len(urls) == 0 {
		cfg, err := s.config(ctx)
		if err != nil {
			return nil, err
		}
		urls = cfg.Chains[chainKey].RPC
	}
	if len(urls) > maxRPCEndpoints {
		return nil, fmt.Errorf("at most %d endpoints", maxRPCEndpoints)
	}
	clean := make([]string, 0, len(urls))
	for _, u := range urls {
		v, err := validateRPCURL(u, s.allowPrivateRPC)
		if err != nil {
			return nil, err
		}
		clean = append(clean, v)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pool := NewRPCPool(chain.ChainID, clean, s.allowPrivateRPC)
	out := make([]EndpointProbe, len(clean))
	var wg sync.WaitGroup
	for i, u := range clean {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probe := EndpointProbe{Host: redactURL(u), Operator: operatorFor(u, s.allowPrivateRPC)}
			start := time.Now()
			id, err := pool.ChainIDOn(ctx, u)
			switch {
			case err != nil:
				probe.Error = truncate(err.Error(), 160)
			case id != chain.ChainID:
				probe.Error = fmt.Sprintf("serves chain %d, expected %d", id, chain.ChainID)
			default:
				head, err := pool.BlockNumberOn(ctx, u)
				if err != nil {
					probe.Error = truncate(err.Error(), 160)
				} else {
					probe.OK, probe.Head = true, head
				}
			}
			probe.LatencyMS = time.Since(start).Milliseconds()
			if probe.OK && len(chain.Tokens) > 0 {
				if err := pool.ProbeLogsOn(ctx, u, chain.Tokens[0].Contract, recipientsPerQuery, probe.Head); err != nil {
					probe.ScanError = truncate(err.Error(), 160)
				} else {
					probe.CanScan = true
				}
			}
			out[i] = probe
		}()
	}
	wg.Wait()
	return out, nil
}

// AdminDeposits pages through every deposit.
func (s *Service) AdminDeposits(ctx context.Context, f DepositFilter, page, pageSize int) ([]DepositView, int, error) {
	cfg, err := s.config(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, total, err := s.store.PageDeposits(ctx, f, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	heads := s.heads(ctx, KnownChains())
	out := make([]DepositView, 0, len(rows))
	for _, r := range rows {
		v := depositView(r.Deposit, cfg, heads)
		swept := r.Swept
		v.UserID, v.UserEmail, v.From, v.To, v.Block = r.UserID, r.UserEmail, r.From.Hex(), r.To.Hex(), r.BlockNumber
		v.OrderID, v.Swept, v.Note = r.PaymentOrderID, &swept, r.LastError
		out = append(out, v)
	}
	return out, total, nil
}

// SweepView is a forwarding transaction for the admin list.
type SweepView struct {
	ID          int64      `json:"id"`
	Chain       string     `json:"chain"`
	Network     string     `json:"network"`
	Address     string     `json:"address"`
	Index       uint64     `json:"index"`
	Token       string     `json:"token"`
	Amount      string     `json:"amount"`
	Status      string     `json:"status"`
	Fee         string     `json:"fee,omitempty"`
	FeeSymbol   string     `json:"fee_symbol"`
	TxHash      string     `json:"tx_hash,omitempty"`
	ExplorerURL string     `json:"explorer_url,omitempty"`
	Note        string     `json:"note,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ConfirmedAt *time.Time `json:"confirmed_at,omitempty"`
}

// AdminSweeps pages through forwarding transactions.
func (s *Service) AdminSweeps(ctx context.Context, page, pageSize int) ([]SweepView, int, error) {
	rows, total, err := s.store.PageSweeps(ctx, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	out := make([]SweepView, 0, len(rows))
	for _, r := range rows {
		chain, _ := LookupChain(r.Chain)
		v := SweepView{
			ID: r.ID, Chain: r.Chain, Network: chain.Standard, Address: r.Address.Hex(), Index: r.Index,
			Token: r.TokenSymbol, Amount: r.Amount.Round(6).String(), Status: r.Status, FeeSymbol: chain.NativeSymbol,
			Note: r.Error, CreatedAt: r.CreatedAt, ConfirmedAt: r.ConfirmedAt,
		}
		if r.FeeNative.Valid {
			v.Fee = r.FeeNative.Decimal.Round(8).String()
		}
		if r.TxHash != (Hash{}) {
			v.TxHash, v.ExplorerURL = r.TxHash.Hex(), chain.ExplorerTx+r.TxHash.Hex()
		}
		out = append(out, v)
	}
	return out, total, nil
}

// AddressView is a deposit address for the admin list.
type AddressView struct {
	ID            int64     `json:"id"`
	UserID        int64     `json:"user_id"`
	UserEmail     string    `json:"user_email"`
	Index         uint64    `json:"index"`
	Address       string    `json:"address"`
	Current       bool      `json:"current"` // derived from the hub in use now
	DepositCount  int       `json:"deposit_count"`
	TotalCredited string    `json:"total_credited"`
	Unswept       string    `json:"unswept"`
	CreatedAt     time.Time `json:"created_at"`
}

// AdminAddresses pages through issued deposit addresses.
func (s *Service) AdminAddresses(ctx context.Context, search string, page, pageSize int) ([]AddressView, int, error) {
	rows, total, err := s.store.PageAddresses(ctx, search, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	out := make([]AddressView, 0, len(rows))
	for _, r := range rows {
		out = append(out, AddressView{
			ID: r.ID, UserID: r.UserID, UserEmail: r.UserEmail, Index: r.Index, Address: r.Address.Hex(),
			Current:      s.Configured() && r.Hub == s.pins.Hub,
			DepositCount: r.DepositCount, TotalCredited: r.TotalCredited.Round(2).String(),
			Unswept: r.Unswept.Round(2).String(), CreatedAt: r.CreatedAt,
		})
	}
	return out, total, nil
}

// AdminLookupTx records the deposits of a transaction for whichever users own
// the receiving addresses.
func (s *Service) AdminLookupTx(ctx context.Context, rawHash string) (LookupResult, error) {
	res := LookupResult{Status: LookupNotFound, Deposits: []DepositView{}}
	if !s.Configured() {
		return res, ErrNotConfigured
	}
	txHash, err := parseUserTxHash(rawHash)
	if err != nil {
		return res, ErrBadTxHash
	}
	cfg, err := s.config(ctx)
	if err != nil {
		return res, err
	}
	status, err := s.lookup(ctx, cfg, txHash, func(to Address) (*AddressRow, error) {
		row, err := s.store.FindAddress(ctx, to)
		if err != nil || row == nil {
			return nil, err
		}
		if !row.genuine() {
			s.alertTampered(ctx, *row)
			return nil, nil
		}
		return row, nil
	})
	if err != nil {
		return res, err
	}
	res.Status = status
	if status == LookupFound {
		views, _, err := s.AdminDeposits(ctx, DepositFilter{Search: txHash.Hex()}, 1, 50)
		if err != nil {
			return res, err
		}
		res.Deposits = views
	}
	return res, nil
}

// maxRescanBlocks bounds a manual rescan (about five days of BSC).
const maxRescanBlocks = 1_000_000

// Rescan queues the last `blocks` blocks to be read again. Deposits already
// recorded are left alone, and the regular scan carries on meanwhile, so this
// is always safe to run: new deposits are not kept waiting by it.
func (s *Service) Rescan(ctx context.Context, chainKey string, blocks uint64) (uint64, error) {
	if !s.Configured() {
		return 0, ErrNotConfigured
	}
	if _, ok := LookupChain(chainKey); !ok {
		return 0, ErrUnknownChain
	}
	if blocks == 0 || blocks > maxRescanBlocks {
		return 0, fmt.Errorf("blocks must be between 1 and %d", maxRescanBlocks)
	}
	state, err := s.store.ChainState(ctx, chainKey)
	if err != nil {
		return 0, err
	}
	if state == nil || state.Cursor == 0 {
		return 0, errors.New("the scanner has not run on this chain yet")
	}
	target := max(saturatingSub(state.Cursor, blocks), 1)
	if err := s.store.RequestRescan(ctx, chainKey, target, state.Cursor); err != nil {
		return 0, err
	}
	return target, nil
}

// CancelRescan drops whatever is left of a rescan.
func (s *Service) CancelRescan(ctx context.Context, chainKey string) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	if _, ok := LookupChain(chainKey); !ok {
		return ErrUnknownChain
	}
	return s.store.ClearRescan(ctx, chainKey)
}
