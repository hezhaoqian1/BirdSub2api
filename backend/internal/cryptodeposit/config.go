package cryptodeposit

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/shopspring/decimal"
)

// SettingKeyConfig is the settings row that stores Config as JSON.
const SettingKeyConfig = "crypto_deposit_config"

// SettingKeySweepRequest stores the time an admin last asked for an immediate
// sweep. The request may land on any instance; the leader picks it up.
const SettingKeySweepRequest = "crypto_deposit_sweep_request"

// Environment variables. The three PIN values are the trust anchors: they say
// which contract deposit addresses are derived from and where it sends money.
// They are read from the process environment, not the database, so somebody
// who can write to the settings table still cannot point new deposit addresses
// at a contract of their own.
const (
	EnvHub          = "CRYPTO_DEPOSIT_HUB"
	EnvTreasury     = "CRYPTO_DEPOSIT_TREASURY"
	EnvInitCodeHash = "CRYPTO_DEPOSIT_INIT_CODE_HASH"
	// EnvOperatorKey is the gas-only hot key (32-byte hex). Optional: without
	// it deposits are still credited, they are just not forwarded
	// automatically.
	EnvOperatorKey = "CRYPTO_DEPOSIT_OPERATOR_KEY"
)

// Pins are the deployment-time trust anchors.
type Pins struct {
	Hub          Address
	Treasury     Address
	InitCodeHash Hash
	Operator     *OperatorKey // nil when no operator key is configured
}

// ErrNotConfigured means none of the pin variables are set: the feature is off.
var ErrNotConfigured = errors.New("crypto deposit is not configured")

// LoadPinsFromEnv reads the trust anchors. It returns ErrNotConfigured when
// the feature is simply not set up, and a descriptive error when it is set up
// wrongly (in which case the feature stays off rather than half-working).
func LoadPinsFromEnv() (*Pins, error) {
	return loadPins(os.Getenv)
}

func loadPins(getenv func(string) string) (*Pins, error) {
	hubRaw := strings.TrimSpace(getenv(EnvHub))
	treasuryRaw := strings.TrimSpace(getenv(EnvTreasury))
	initRaw := strings.TrimSpace(getenv(EnvInitCodeHash))
	keyRaw := strings.TrimSpace(getenv(EnvOperatorKey))
	if hubRaw == "" && treasuryRaw == "" && initRaw == "" && keyRaw == "" {
		return nil, ErrNotConfigured
	}
	if hubRaw == "" || treasuryRaw == "" || initRaw == "" {
		return nil, fmt.Errorf("%s, %s and %s must all be set", EnvHub, EnvTreasury, EnvInitCodeHash)
	}
	hub, err := ParseAddress(hubRaw)
	if err != nil || hub.IsZero() {
		return nil, fmt.Errorf("%s is not a valid address", EnvHub)
	}
	treasury, err := ParseAddress(treasuryRaw)
	if err != nil || treasury.IsZero() {
		return nil, fmt.Errorf("%s is not a valid address", EnvTreasury)
	}
	if treasury == hub {
		return nil, fmt.Errorf("%s must not equal %s", EnvTreasury, EnvHub)
	}
	initHash, err := ParseHash(initRaw)
	if err != nil || initHash.IsZero() {
		return nil, fmt.Errorf("%s is not a valid 32-byte hex value", EnvInitCodeHash)
	}
	pins := &Pins{Hub: hub, Treasury: treasury, InitCodeHash: initHash}
	if keyRaw != "" {
		key, err := ParseOperatorKey(keyRaw)
		if err != nil {
			// Never echo the value.
			return nil, fmt.Errorf("%s is not a valid private key", EnvOperatorKey)
		}
		if key.Address() == treasury {
			return nil, fmt.Errorf("%s must not be the treasury's key: the treasury is a cold wallet", EnvOperatorKey)
		}
		pins.Operator = key
	}
	return pins, nil
}

// ChainConfig is the admin-editable part of one chain.
type ChainConfig struct {
	Enabled       bool     `json:"enabled"`
	RPC           []string `json:"rpc"`
	Confirmations int      `json:"confirmations"`
	Tokens        []string `json:"tokens"`
}

// SweepConfig controls forwarding deposits to the treasury.
type SweepConfig struct {
	Auto bool `json:"auto"`
	// MinAmount is the smallest balance (token units) worth forwarding.
	MinAmount string `json:"min_amount"`
	// MaxFeeNative caps the fee of one forwarding transaction, in the chain's
	// native coin. A congested network postpones forwarding instead of
	// overpaying.
	MaxFeeNative string `json:"max_fee_native"`
	// DailyTxLimit caps forwarding transactions per chain per rolling 24h, so
	// a flood of dust deposits cannot drain the gas wallet.
	DailyTxLimit int `json:"daily_tx_limit"`
	// LowGasAlert is the gas-wallet balance (native coin) below which an alert
	// is sent.
	LowGasAlert string `json:"low_gas_alert"`
}

// Config is the admin-editable configuration, stored as JSON in settings.
type Config struct {
	Enabled bool `json:"enabled"`
	// CreditRate is how many balance units one token unit buys ("6.65").
	CreditRate string `json:"credit_rate"`
	// MinDeposit is the smallest transfer (token units) that is credited.
	MinDeposit          string `json:"min_deposit"`
	ScanIntervalSeconds int    `json:"scan_interval_seconds"`
	// AddressDailyLimit caps how many new deposit addresses are issued per
	// rolling 24h. Every address is watched forever and adds to every scan,
	// so mass sign-ups must not be able to grow the list without bound.
	AddressDailyLimit int                    `json:"address_daily_limit"`
	Chains            map[string]ChainConfig `json:"chains"`
	Sweep             SweepConfig            `json:"sweep"`
}

const (
	hardMinSweepAmount   = "1"    // never forward less than one token unit
	maxCreditRate        = "1000" // a typo guard, not a business rule
	minConfirmations     = 3
	maxConfirmations     = 2000
	minScanInterval      = 3
	maxScanInterval      = 300
	maxRPCEndpoints      = 8
	maxRPCURLLength      = 300
	defaultDailyTxLimit  = 200
	defaultAddressLimit  = 300
	maxAddressLimit      = 100000
	maxDailyTxLimit      = 5000
	defaultScanInterval  = 5
	defaultCreditRate    = "6.65"
	defaultMinDeposit    = "1"
	defaultSweepMin      = "2"
	defaultMaxFeeNative  = "0.0003"
	defaultLowGasAlert   = "0.002"
	maxMaxFeeNative      = "0.05"
	maxTokenAmountConfig = "1000000"
)

// DefaultConfig is what a fresh installation starts with: switched off, BSC
// USDT only, 1 USDT = 6.65 balance.
func DefaultConfig() Config {
	cfg := Config{
		Enabled:             false,
		CreditRate:          defaultCreditRate,
		MinDeposit:          defaultMinDeposit,
		ScanIntervalSeconds: defaultScanInterval,
		AddressDailyLimit:   defaultAddressLimit,
		Chains:              map[string]ChainConfig{},
		Sweep: SweepConfig{
			Auto:         true,
			MinAmount:    defaultSweepMin,
			MaxFeeNative: defaultMaxFeeNative,
			DailyTxLimit: defaultDailyTxLimit,
			LowGasAlert:  defaultLowGasAlert,
		},
	}
	for _, key := range KnownChains() {
		chain := chainRegistry[key]
		cfg.Chains[key] = ChainConfig{
			Enabled:       key == ChainBSC,
			RPC:           append([]string(nil), chain.DefaultRPC...),
			Confirmations: chain.DefaultConfirmations,
			Tokens:        []string{"USDT"},
		}
	}
	return cfg
}

// ParseConfig decodes stored JSON, fills gaps with defaults and validates.
// An empty string yields DefaultConfig.
func ParseConfig(raw string) (Config, error) { return parseConfig(raw, false) }

func parseConfig(raw string, allowPrivate bool) (Config, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	var stored Config
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return cfg, fmt.Errorf("decode crypto deposit config: %w", err)
	}
	return normalizeConfig(stored, allowPrivate)
}

func parsePositiveDecimal(name, raw, def, max string) (decimal.Decimal, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = def
	}
	d, err := decimal.NewFromString(raw)
	if err != nil {
		return decimal.Zero, fmt.Errorf("%s is not a number", name)
	}
	if d.Sign() <= 0 {
		return decimal.Zero, fmt.Errorf("%s must be greater than zero", name)
	}
	if max != "" && d.GreaterThan(decimal.RequireFromString(max)) {
		return decimal.Zero, fmt.Errorf("%s must not exceed %s", name, max)
	}
	return d, nil
}

// ValidateRPCURL accepts only plain https endpoints without embedded
// credentials. The endpoints are operator-supplied and are called from the
// server, so anything that could address an internal service is refused.
func ValidateRPCURL(raw string) (string, error) { return validateRPCURL(raw, false) }

// validateRPCURL with allowPrivate=true is for tests that run a stub node on
// the loopback interface.
func validateRPCURL(raw string, allowPrivate bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxRPCURLLength {
		return "", errors.New("RPC URL is empty or too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && (!allowPrivate || u.Scheme != "http")) {
		return "", fmt.Errorf("RPC URL must be an https URL: %s", redactURL(raw))
	}
	if u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("RPC URL must not contain credentials or a fragment: %s", redactURL(raw))
	}
	if allowPrivate {
		return strings.TrimRight(u.String(), "/"), nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || !strings.Contains(host, ".") {
		return "", fmt.Errorf("RPC URL host is not public: %s", host)
	}
	if isPrivateIPLiteral(host) {
		return "", fmt.Errorf("RPC URL host is not public: %s", host)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// redactURL keeps only scheme and host: paid endpoints carry their key in the
// path or query, and error messages end up in logs and API responses.
func redactURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "(unparseable URL)"
	}
	return u.Scheme + "://" + u.Host
}

// operatorFor groups endpoints by who runs them ("drpc.org"), so two URLs of
// the same provider do not count as two independent confirmations. With
// allowPrivate=true every host:port is its own operator, so tests can run two
// stub nodes on one loopback address.
func operatorFor(raw string, allowPrivate bool) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if allowPrivate {
		return strings.ToLower(u.Host)
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil {
		return host
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

// NormalizeConfig validates an admin-supplied configuration and fills
// defaults. It rejects rather than silently clamps: a typo in a money setting
// should be seen, not absorbed.
func NormalizeConfig(in Config) (Config, error) { return normalizeConfig(in, false) }

func normalizeConfig(in Config, allowPrivate bool) (Config, error) {
	def := DefaultConfig()
	out := Config{Enabled: in.Enabled, Chains: map[string]ChainConfig{}}

	rate, err := parsePositiveDecimal("credit_rate", in.CreditRate, def.CreditRate, maxCreditRate)
	if err != nil {
		return def, err
	}
	out.CreditRate = rate.String()

	minDeposit, err := parsePositiveDecimal("min_deposit", in.MinDeposit, def.MinDeposit, maxTokenAmountConfig)
	if err != nil {
		return def, err
	}
	out.MinDeposit = minDeposit.String()

	out.ScanIntervalSeconds = in.ScanIntervalSeconds
	if out.ScanIntervalSeconds == 0 {
		out.ScanIntervalSeconds = def.ScanIntervalSeconds
	}
	if out.ScanIntervalSeconds < minScanInterval || out.ScanIntervalSeconds > maxScanInterval {
		return def, fmt.Errorf("scan_interval_seconds must be between %d and %d", minScanInterval, maxScanInterval)
	}

	out.AddressDailyLimit = in.AddressDailyLimit
	if out.AddressDailyLimit == 0 {
		out.AddressDailyLimit = def.AddressDailyLimit
	}
	if out.AddressDailyLimit < 1 || out.AddressDailyLimit > maxAddressLimit {
		return def, fmt.Errorf("address_daily_limit must be between 1 and %d", maxAddressLimit)
	}

	for key, cc := range in.Chains {
		chain, ok := LookupChain(key)
		if !ok {
			return def, fmt.Errorf("unknown chain %q", key)
		}
		norm := ChainConfig{Enabled: cc.Enabled, Confirmations: cc.Confirmations}
		if norm.Confirmations == 0 {
			norm.Confirmations = chain.DefaultConfirmations
		}
		if norm.Confirmations < minConfirmations || norm.Confirmations > maxConfirmations {
			return def, fmt.Errorf("%s confirmations must be between %d and %d", chain.Key, minConfirmations, maxConfirmations)
		}
		rpcList := cc.RPC
		if len(rpcList) == 0 {
			rpcList = chain.DefaultRPC
		}
		if len(rpcList) > maxRPCEndpoints {
			return def, fmt.Errorf("%s: at most %d RPC endpoints", chain.Key, maxRPCEndpoints)
		}
		seen := map[string]bool{}
		operators := map[string]bool{}
		for _, raw := range rpcList {
			clean, err := validateRPCURL(raw, allowPrivate)
			if err != nil {
				return def, fmt.Errorf("%s: %w", chain.Key, err)
			}
			if seen[clean] {
				continue
			}
			seen[clean] = true
			operators[operatorFor(clean, allowPrivate)] = true
			norm.RPC = append(norm.RPC, clean)
		}
		if len(operators) < 2 {
			return def, fmt.Errorf("%s: need RPC endpoints from at least two different providers, because a deposit is credited only when two agree", chain.Key)
		}
		tokens := cc.Tokens
		if len(tokens) == 0 {
			tokens = []string{"USDT"}
		}
		seenToken := map[string]bool{}
		for _, symbol := range tokens {
			token, ok := chain.Token(symbol)
			if !ok {
				return def, fmt.Errorf("%s: unsupported token %q", chain.Key, symbol)
			}
			if !seenToken[token.Symbol] {
				seenToken[token.Symbol] = true
				norm.Tokens = append(norm.Tokens, token.Symbol)
			}
		}
		out.Chains[chain.Key] = norm
	}
	for key, cc := range def.Chains {
		if _, ok := out.Chains[key]; !ok {
			cc.Enabled = false
			out.Chains[key] = cc
		}
	}

	sweep := in.Sweep
	out.Sweep.Auto = sweep.Auto
	minSweep, err := parsePositiveDecimal("sweep.min_amount", sweep.MinAmount, def.Sweep.MinAmount, maxTokenAmountConfig)
	if err != nil {
		return def, err
	}
	if minSweep.LessThan(decimal.RequireFromString(hardMinSweepAmount)) {
		return def, fmt.Errorf("sweep.min_amount must be at least %s: forwarding less costs more in fees than it moves", hardMinSweepAmount)
	}
	out.Sweep.MinAmount = minSweep.String()
	maxFee, err := parsePositiveDecimal("sweep.max_fee_native", sweep.MaxFeeNative, def.Sweep.MaxFeeNative, maxMaxFeeNative)
	if err != nil {
		return def, err
	}
	out.Sweep.MaxFeeNative = maxFee.String()
	lowGas, err := parsePositiveDecimal("sweep.low_gas_alert", sweep.LowGasAlert, def.Sweep.LowGasAlert, "10")
	if err != nil {
		return def, err
	}
	out.Sweep.LowGasAlert = lowGas.String()
	out.Sweep.DailyTxLimit = sweep.DailyTxLimit
	if out.Sweep.DailyTxLimit == 0 {
		out.Sweep.DailyTxLimit = def.Sweep.DailyTxLimit
	}
	if out.Sweep.DailyTxLimit < 1 || out.Sweep.DailyTxLimit > maxDailyTxLimit {
		return def, fmt.Errorf("sweep.daily_tx_limit must be between 1 and %d", maxDailyTxLimit)
	}
	return out, nil
}

// Marshal renders the configuration for storage.
func (c Config) Marshal() (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// EnabledChains returns the enabled chains in a stable order.
func (c Config) EnabledChains() []string {
	var out []string
	for _, key := range KnownChains() {
		if cc, ok := c.Chains[key]; ok && cc.Enabled {
			out = append(out, key)
		}
	}
	return out
}

// Rate, MinDepositAmount, MinSweepAmount and MaxFee return validated values.
// They panic only if called on a Config that did not come from
// NormalizeConfig or DefaultConfig.
func (c Config) Rate() decimal.Decimal             { return decimal.RequireFromString(c.CreditRate) }
func (c Config) MinDepositAmount() decimal.Decimal { return decimal.RequireFromString(c.MinDeposit) }
func (c Config) MinSweepAmount() decimal.Decimal {
	return decimal.RequireFromString(c.Sweep.MinAmount)
}
func (c Config) MaxFee() decimal.Decimal { return decimal.RequireFromString(c.Sweep.MaxFeeNative) }
func (c Config) LowGas() decimal.Decimal { return decimal.RequireFromString(c.Sweep.LowGasAlert) }
