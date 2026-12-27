package cryptodeposit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"
)

// Options wires the service to its host.
type Options struct {
	Store    Store
	Settings SettingStore
	Leader   LeaderLock
	Alerter  Alerter
	Orders   OrderHost

	// Pins are the environment trust anchors. Nil with a nil PinsErr means the
	// feature is not configured; a non-nil PinsErr means it is misconfigured.
	Pins    *Pins
	PinsErr error

	// Location is the operator's time zone, used for "today" on the admin page.
	Location *time.Location
	// Now exists for tests.
	Now func() time.Time
	// AllowPrivateRPC accepts plain-http and private RPC addresses and counts
	// every host:port as its own provider. For tests and a local test chain.
	AllowPrivateRPC bool
}

// errHeadStuck: the block two providers agree on has stopped moving.
var errHeadStuck = errors.New("the newest block two providers agree on has not moved for over a minute")

// errBehind: the scan works but is far from the head.
var errBehind = errors.New("the scan is behind the chain")

// Service is the deposit engine and the API the handlers call.
type Service struct {
	store    Store
	settings SettingStore
	leader   LeaderLock
	alerter  Alerter
	orders   OrderHost
	pins     *Pins
	pinsErr  error
	loc      *time.Location
	now      func() time.Time

	allowPrivateRPC bool

	mu          sync.Mutex
	cfg         Config
	cfgLoadedAt time.Time
	pools       map[string]*RPCPool
	watch       map[Address]AddressRow // every deposit address, by address
	watchMaxID  int64
	hubChecked  map[string]time.Time // chain -> last hub self-check
	hubTrouble  map[string]bool      // chain -> the last self-check found something wrong
	sweepPlanAt map[string]time.Time // chain -> last time new sweeps were planned
	steps       map[string]uint64    // how many blocks are read in one go, by purpose (see step)
	secondRetry map[string]time.Time // chain -> no second look before this time
	minedSeenAt map[int64]time.Time  // sweep -> when its receipt was first seen
	sweepWaits  map[string]bool      // chain -> the last planning pass ended on something temporary
	// rescanFailing: chain -> since when an admin's rescan has made no progress.
	rescanFailing map[string]time.Time
	verifyHits    map[int64][]time.Time
	verifyAll     []time.Time          // lookups of all users in the last minute
	alerted       map[string]struct{}  // alert keys already raised by this process
	firstBadAt    map[string]time.Time // chain -> since when verification is unavailable

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

const (
	configCacheTTL   = 15 * time.Second
	leaderLockKey    = "crypto_deposit:leader"
	leaderLockTTL    = 2 * time.Minute
	tickTimeout      = 90 * time.Second
	hubCheckInterval = 5 * time.Minute
	// hubRecheckInterval applies while the last self-check found a problem,
	// so that a fix (authorising the gas wallet, repairing the node list)
	// shows up within seconds instead of minutes.
	hubRecheckInterval = 30 * time.Second
	sweepPlanInterval  = 30 * time.Second
	// rescanStuckAfter is how long an admin's rescan may fail before it is
	// reported.
	rescanStuckAfter = 15 * time.Minute
	// scanOverlap is how many already-scanned blocks every pass looks at
	// again, so a deposit that a short reorg moved into them is still found.
	scanOverlap = 24
	// watchOverlap is how many of the newest address rows are read again on
	// every pass: a row can become visible after one with a higher id.
	watchOverlap = 200
	// maxScanLag: a scanner this many blocks (nine minutes) behind is late
	// enough for users to notice, whatever the reason.
	maxScanLag = 1200
	// headStuckAfter: BSC makes two blocks a second, so a head that has not
	// moved for this long is a stuck node, not a quiet chain.
	headStuckAfter = time.Minute
	// maxBlocksPerTick bounds one pass while catching up after downtime.
	maxBlocksPerTick = 6000
	// recipientsPerQuery bounds the address list of one eth_getLogs.
	recipientsPerQuery = 100
)

// New builds a service. It does not start the background loop.
func New(opts Options) *Service {
	s := &Service{
		store: opts.Store, settings: opts.Settings, leader: opts.Leader, alerter: opts.Alerter, orders: opts.Orders,
		pins: opts.Pins, pinsErr: opts.PinsErr, loc: opts.Location, now: opts.Now,
		allowPrivateRPC: opts.AllowPrivateRPC,
		cfg:             DefaultConfig(),
		pools:           map[string]*RPCPool{},
		watch:           map[Address]AddressRow{},
		hubChecked:      map[string]time.Time{},
		hubTrouble:      map[string]bool{},
		sweepPlanAt:     map[string]time.Time{},
		rescanFailing:   map[string]time.Time{},
		steps:           map[string]uint64{},
		secondRetry:     map[string]time.Time{},
		minedSeenAt:     map[int64]time.Time{},
		sweepWaits:      map[string]bool{},
		verifyHits:      map[int64][]time.Time{},
		alerted:         map[string]struct{}{},
		firstBadAt:      map[string]time.Time{},
		stopCh:          make(chan struct{}),
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.loc == nil {
		s.loc = time.FixedZone("CST", 8*3600)
	}
	if errors.Is(s.pinsErr, ErrNotConfigured) {
		s.pinsErr = nil
	}
	return s
}

// Configured reports whether the trust anchors are present and valid.
func (s *Service) Configured() bool { return s != nil && s.pins != nil && s.pinsErr == nil }

// Start launches the background loop. It is a no-op when the feature is not
// configured, so an installation that never sets the environment variables
// makes no outbound request at all.
func (s *Service) Start() {
	if s == nil {
		return
	}
	if s.pinsErr != nil {
		slog.Error("[CryptoDeposit] disabled: configuration is invalid", "error", s.pinsErr)
		return
	}
	if !s.Configured() || s.store == nil {
		return
	}
	operator := "(none: deposits are credited but not forwarded automatically)"
	if s.pins.Operator != nil {
		operator = s.pins.Operator.Address().Hex()
	}
	slog.Info("[CryptoDeposit] started", "hub", s.pins.Hub.Hex(), "treasury", s.pins.Treasury.Hex(), "operator", operator)
	s.wg.Add(1)
	go s.loop()
}

// Stop ends the background loop and waits for the running pass.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

func (s *Service) loop() {
	defer s.wg.Done()
	for {
		interval := time.Duration(defaultScanInterval) * time.Second
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("[CryptoDeposit] pass panicked", "panic", fmt.Sprint(r))
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), tickTimeout)
			defer cancel()
			if cfg, err := s.config(ctx); err == nil {
				interval = time.Duration(cfg.ScanIntervalSeconds) * time.Second
				s.RunOnce(ctx, cfg)
			} else {
				slog.Warn("[CryptoDeposit] cannot load configuration", "error", err)
			}
		}()
		select {
		case <-s.stopCh:
			return
		case <-time.After(interval):
		}
	}
}

// RunOnce performs one pass over every enabled chain if this instance holds
// the leader lock. Scanning continues while the admin switch is off: the
// switch hides the entry and stops issuing addresses, but money already sent
// to an issued address must still be credited.
func (s *Service) RunOnce(ctx context.Context, cfg Config) {
	if !s.Configured() {
		return
	}
	release := func() {}
	if s.leader != nil {
		r, ok := s.leader.TryLead(ctx, leaderLockKey, leaderLockTTL)
		if !ok {
			return
		}
		release = r
	}
	defer release()

	for _, key := range cfg.EnabledChains() {
		if ctx.Err() != nil {
			return
		}
		chain, _ := LookupChain(key)
		if err := s.tickChain(ctx, cfg, chain); err != nil {
			slog.Warn("[CryptoDeposit] pass failed", "chain", key, "error", err)
		}
	}
}

func (s *Service) tickChain(ctx context.Context, cfg Config, chain Chain) error {
	cc := cfg.Chains[chain.Key]
	pool := s.pool(chain, cc.RPC)

	if s.dueHubCheck(chain.Key) {
		s.checkHub(ctx, cfg, chain, pool)
	}
	var cursor, lastHead uint64
	var headMovedAt time.Time
	if state, err := s.store.ChainState(ctx, chain.Key); err != nil {
		return err
	} else if state != nil {
		cursor, lastHead, headMovedAt = state.Cursor, state.Head, state.HeadMovedAt
	}
	head, err := pool.AgreedHead(ctx, cursor)
	switch {
	case err != nil:
		err = fmt.Errorf("read chain head: %w", err)
	case head < cursor:
		// Every node is behind what was already scanned. Scanning now would
		// mean trusting a stale view; wait for them to catch up.
		err = fmt.Errorf("all nodes are behind block %d (best %d)", cursor, head)
	default:
		// The addresses are loaded after the head was read, in this order. An
		// address missing from the list was issued after that, so whatever it
		// receives is in blocks above `head`, which later passes will read
		// with the address on the list. The other way round, a deposit into
		// an address issued in between would be passed over for good.
		if err := s.refreshWatchList(ctx); err != nil {
			return fmt.Errorf("load deposit addresses: %w", err)
		}
		var position uint64
		position, err = s.scan(ctx, cfg, chain, pool, head)
		switch {
		case err != nil:
			err = fmt.Errorf("scan: %w", err)
		case lastHead > 0 && head <= lastHead && s.now().Sub(headMovedAt) > headStuckAfter:
			// Everything answers and nothing moves: without this the scanner
			// would look perfectly healthy while no deposit arrives.
			err = errHeadStuck
		case head-position > maxScanLag:
			err = fmt.Errorf("%w: %d blocks", errBehind, head-position)
		}
	}
	confirmHead := head
	if err != nil {
		s.noteScanOutage(ctx, chain, err)
		// Finding new deposits failed; that is no reason to leave the ones
		// already found unconfirmed, or a forwarding transaction unsettled.
		// Forwarding goes by the last head a scan saw, which is merely older.
		// Confirming uses the head only to skip deposits that are plainly too
		// young (each one is then proven by two providers, whatever the head),
		// so there the newest head any node reported will do.
		head = lastHead
		confirmHead = max(lastHead, pool.highestHeadSeen())
	} else {
		s.clearScanOutage(chain.Key)
	}
	if confirmHead > 0 {
		s.confirm(ctx, cfg, chain, pool, confirmHead)
	}
	if head > 0 {
		s.sweep(ctx, cfg, chain, pool, head)
	}
	return err
}

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

func (s *Service) config(ctx context.Context) (Config, error) {
	s.mu.Lock()
	if !s.cfgLoadedAt.IsZero() && s.now().Sub(s.cfgLoadedAt) < configCacheTTL {
		cfg := s.cfg
		s.mu.Unlock()
		return cfg, nil
	}
	s.mu.Unlock()

	cfg := DefaultConfig()
	if s.settings != nil {
		raw, err := s.settings.GetValue(ctx, SettingKeyConfig)
		if err != nil {
			return cfg, err
		}
		parsed, err := parseConfig(raw, s.allowPrivateRPC)
		if err != nil {
			// A stored value that no longer validates must not switch the
			// feature on with defaults the admin never chose.
			slog.Error("[CryptoDeposit] stored configuration is invalid; using defaults with the switch off", "error", err)
			parsed = DefaultConfig()
		}
		cfg = parsed
	}
	s.mu.Lock()
	s.cfg, s.cfgLoadedAt = cfg, s.now()
	s.mu.Unlock()
	return cfg, nil
}

func (s *Service) saveConfig(ctx context.Context, cfg Config) error {
	raw, err := cfg.Marshal()
	if err != nil {
		return err
	}
	if err := s.settings.Set(ctx, SettingKeyConfig, raw); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg, s.cfgLoadedAt = cfg, s.now()
	s.mu.Unlock()
	return nil
}

func (s *Service) pool(chain Chain, endpoints []string) *RPCPool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pools[chain.Key]
	if !ok {
		p = NewRPCPool(chain.ChainID, endpoints, s.allowPrivateRPC)
		p.now = s.now
		s.pools[chain.Key] = p
		return p
	}
	if p.SetEndpoints(endpoints) {
		// Another node list may see another contract state: check again now.
		delete(s.hubChecked, chain.Key)
	}
	return p
}

// ---------------------------------------------------------------------------
// Watch list
// ---------------------------------------------------------------------------

// refreshWatchList loads addresses issued since the last pass.
func (s *Service) refreshWatchList(ctx context.Context) error {
	s.mu.Lock()
	after := max(s.watchMaxID-watchOverlap, 0)
	s.mu.Unlock()
	for {
		rows, err := s.store.AddressesAfter(ctx, after, 1000)
		if err != nil {
			return err
		}
		var tampered []AddressRow
		s.mu.Lock()
		for _, r := range rows {
			after = max(after, r.ID)
			s.watchMaxID = max(s.watchMaxID, r.ID)
			if r.genuine() {
				s.watch[r.Address] = r
			} else {
				// Watching it would credit this user for transfers into an
				// address that is not a deposit address at all.
				tampered = append(tampered, r)
			}
		}
		s.mu.Unlock()
		for _, r := range tampered {
			s.alertTampered(ctx, r)
		}
		if len(rows) < 1000 {
			return nil
		}
	}
}

func (s *Service) alertTampered(ctx context.Context, r AddressRow) {
	s.alert(ctx, true, "address_mismatch:"+strconv.FormatInt(r.ID, 10),
		"充值地址校验失败，已停用这个地址",
		fmt.Sprintf("用户：#%d，地址记录：#%d", r.UserID, r.ID),
		"说明：数据库里的地址和按合约算出来的不一致，可能是数据被改动。请检查 crypto_deposit_addresses 表。")
}

func (s *Service) watchSnapshot() (all []Address, byAddr map[Address]AddressRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all = make([]Address, 0, len(s.watch))
	byAddr = make(map[Address]AddressRow, len(s.watch))
	for a, row := range s.watch {
		all = append(all, a)
		byAddr[a] = row
	}
	return all, byAddr
}

// ---------------------------------------------------------------------------
// Alerts
// ---------------------------------------------------------------------------

func (s *Service) alert(ctx context.Context, critical bool, dedupe, title string, lines ...string) {
	// The alert outbox delivers a key once; remembering it here as well keeps
	// a condition that lasts for hours from being logged on every pass.
	s.mu.Lock()
	if len(s.alerted) > 2000 {
		s.alerted = map[string]struct{}{}
	}
	_, repeated := s.alerted[dedupe]
	s.alerted[dedupe] = struct{}{}
	s.mu.Unlock()
	if repeated {
		return
	}
	slog.Warn("[CryptoDeposit] "+title, "detail", lines)
	if s.alerter == nil {
		return
	}
	s.alerter.Alert(ctx, Alert{Critical: critical, DedupeKey: "crypto_deposit:" + dedupe, Title: title, Lines: lines})
}

// dayKey makes an alert repeat at most once per day.
func (s *Service) dayKey() string { return s.now().In(s.loc).Format("2006-01-02") }

func (s *Service) noteScanOutage(ctx context.Context, chain Chain, err error) {
	s.mu.Lock()
	since, bad := s.firstBadAt[chain.Key]
	if !bad {
		s.firstBadAt[chain.Key] = s.now()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if s.now().Sub(since) >= 10*time.Minute {
		reason := truncate(err.Error(), 200)
		switch {
		case errors.Is(err, errNoSecondHead):
			reason = "只有一家节点能正常回答。至少要两家互相印证，才会继续往前扫描和入账。"
		case errors.Is(err, errHeadStuck):
			reason = "节点还在应答，但最新区块一直没有变化：多半是其中一家停止同步了，而又没有第三家可以替它。"
		case errors.Is(err, errBehind):
			reason = "扫描没有中断，但远远落后于最新区块，还在追（" + reason + "）。如果一直追不上，说明节点太慢或地址太多，需要换更快的节点。"
		}
		s.alert(ctx, true, "scan_outage:"+chain.Key+":"+s.now().In(s.loc).Format("2006-01-02T15"),
			"链上充值扫描中断超过 10 分钟",
			"网络："+chain.Name,
			"原因："+reason,
			"影响：这段时间的充值不会入账；节点恢复后会自动补扫，不会丢。",
			"处理：到后台「链上充值 → 设置」检查或更换节点。")
	}
}

func (s *Service) clearScanOutage(chain string) {
	s.mu.Lock()
	delete(s.firstBadAt, chain)
	s.mu.Unlock()
}
