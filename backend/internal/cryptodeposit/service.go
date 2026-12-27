package cryptodeposit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	watchLoaded bool                 // the first full load has happened
	fresh       []Address            // addresses first seen since the last scan
	hubChecked  map[string]time.Time // chain -> last hub self-check
	hubTrouble  map[string]bool      // chain -> the last self-check found something wrong
	sweepPlanAt map[string]time.Time // chain -> last time new sweeps were planned
	sweepReqAt  time.Time            // newest admin sweep request already handled
	chainIDOK   map[string]time.Time // endpoint -> last time its chain id was verified
	verifyHits  map[int64][]time.Time
	alerted     map[string]struct{}  // alert keys already raised by this process
	firstBadAt  map[string]time.Time // chain -> since when verification is unavailable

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
	// scanOverlap is how many already-scanned blocks every pass looks at
	// again, so a deposit that a short reorg moved into them is still found.
	scanOverlap = 24
	// newAddressBackfill is how far back a newly issued address is scanned.
	newAddressBackfill = 2000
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
		chainIDOK:       map[string]time.Time{},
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

	if err := s.refreshWatchList(ctx); err != nil {
		slog.Warn("[CryptoDeposit] cannot load deposit addresses", "error", err)
		return
	}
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
	var cursor uint64
	if state, err := s.store.ChainState(ctx, chain.Key); err != nil {
		return err
	} else if state != nil {
		cursor = state.Cursor
	}
	head, err := pool.HeadAtLeast(ctx, cursor)
	if err != nil {
		s.noteScanOutage(ctx, chain, err)
		return fmt.Errorf("read chain head: %w", err)
	}
	if head < cursor {
		// Every node is behind what was already scanned. Scanning now would
		// mean trusting a stale view; wait for them to catch up.
		err := fmt.Errorf("all nodes are behind block %d (best %d)", cursor, head)
		s.noteScanOutage(ctx, chain, err)
		return err
	}
	if err := s.scan(ctx, cfg, chain, pool, head); err != nil {
		s.noteScanOutage(ctx, chain, err)
		return fmt.Errorf("scan: %w", err)
	}
	s.clearScanOutage(chain.Key)
	s.confirm(ctx, cfg, chain, pool, head)
	s.sweep(ctx, cfg, chain, pool, head)
	return nil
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
	for {
		s.mu.Lock()
		after := s.watchMaxID
		s.mu.Unlock()
		rows, err := s.store.AddressesAfter(ctx, after, 1000)
		if err != nil {
			return err
		}
		s.mu.Lock()
		for _, r := range rows {
			if _, known := s.watch[r.Address]; !known && s.watchLoaded {
				s.fresh = append(s.fresh, r.Address)
			}
			s.watch[r.Address] = r
			if r.ID > s.watchMaxID {
				s.watchMaxID = r.ID
			}
		}
		if len(rows) < 1000 {
			s.watchLoaded = true
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
	}
}

// takeFresh returns the addresses issued since the previous scan and forgets
// them. The first load after a start returns none: the persisted cursor
// already covers everything issued before it.
func (s *Service) takeFresh() []Address {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.fresh
	s.fresh = nil
	return out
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
		s.alert(ctx, true, "scan_outage:"+chain.Key+":"+s.now().In(s.loc).Format("2006-01-02T15"),
			"链上充值扫描中断超过 10 分钟",
			"网络："+chain.Name,
			"原因："+truncate(err.Error(), 200),
			"影响：这段时间的充值不会入账；节点恢复后会自动补扫，不会丢。",
			"处理：到后台「链上充值 → 设置」检查或更换节点。")
	}
}

func (s *Service) clearScanOutage(chain string) {
	s.mu.Lock()
	delete(s.firstBadAt, chain)
	s.mu.Unlock()
}
