package cryptodeposit

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// --- vectors produced by the real contract ----------------------------------

type create2Vectors struct {
	SaltDomain   string `json:"salt_domain"`
	Hub          string `json:"hub"`
	Treasury     string `json:"treasury"`
	Owner        string `json:"owner"`
	InitCodeHash string `json:"init_code_hash"`
	Vectors      []struct {
		Index   string `json:"index"`
		Salt    string `json:"salt"`
		Address string `json:"address"`
	} `json:"vectors"`
	Selectors   map[string]string `json:"selectors"`
	EventTopics map[string]string `json:"event_topics"`
}

func loadCreate2Vectors(t *testing.T) create2Vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/create2_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v create2Vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors) < 8 {
		t.Fatalf("only %d vectors", len(v.Vectors))
	}
	return v
}

// create2_vectors.json is written by the contract's own test suite
// (contracts/deposit-forwarder/test/Vectors.t.sol): every address in it was
// proven there by really deploying a receiver. If this test fails, the Go
// code would show users addresses the contract cannot collect from.
func TestDepositAddressMatchesTheContract(t *testing.T) {
	v := loadCreate2Vectors(t)
	if v.SaltDomain != saltDomain {
		t.Fatalf("salt domain %q, contract uses %q", saltDomain, v.SaltDomain)
	}
	hub, initCodeHash := mustAddr(t, v.Hub), mustHash(t, v.InitCodeHash)
	for _, vec := range v.Vectors {
		index, err := strconv.ParseUint(vec.Index, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if got := DepositSalt(index); got != mustHash(t, vec.Salt) {
			t.Errorf("salt(%d) = %s, contract says %s", index, got.Hex(), vec.Salt)
		}
		if got := DepositAddress(hub, initCodeHash, index); got.Hex() != vec.Address {
			t.Errorf("address(%d) = %s, contract says %s", index, got.Hex(), vec.Address)
		}
	}
	ours := map[string][4]byte{
		"sweepERC20(bytes32,address)":    selSweepERC20,
		"TREASURY()":                     selTreasury,
		"initCodeHash()":                 selInitCodeHash,
		"isOperator(address)":            selIsOperator,
		"isTokenAllowed(address)":        selIsTokenAllowed,
		"paused()":                       selPaused,
		"owner()":                        selOwner,
		"predictDepositAddress(bytes32)": selPredictDepositAddress,
		"enforceTokenAllowlist()":        selEnforceTokenAllowlist,
	}
	for sig, sel := range ours {
		want, ok := v.Selectors[sig]
		if !ok {
			t.Errorf("contract vectors have no selector for %s", sig)
			continue
		}
		if got := "0x" + hex.EncodeToString(sel[:]); got != want {
			t.Errorf("selector %s = %s, contract says %s", sig, got, want)
		}
	}
	if want := v.EventTopics["DepositSweptERC20(bytes32,address,address,address,uint256)"]; topicDepositSwept.Hex() != want {
		t.Errorf("DepositSweptERC20 topic %s, contract says %s", topicDepositSwept.Hex(), want)
	}
}

// --- admin configuration ----------------------------------------------------

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatal("a fresh installation must start switched off")
	}
	if cfg.CreditRate != "6.65" || cfg.Rate().String() != "6.65" {
		t.Fatalf("credit rate %q", cfg.CreditRate)
	}
	bsc := cfg.Chains[ChainBSC]
	if !bsc.Enabled || len(bsc.Tokens) != 1 || bsc.Tokens[0] != "USDT" || bsc.Confirmations != 15 {
		t.Fatalf("bsc defaults: %+v", bsc)
	}
	norm, err := NormalizeConfig(cfg)
	if err != nil {
		t.Fatalf("the defaults must validate: %v", err)
	}
	raw, _ := norm.Marshal()
	back, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := back.Marshal()
	if raw != again {
		t.Fatalf("config does not round-trip:\n%s\n%s", raw, again)
	}
	if empty, err := ParseConfig("  "); err != nil || empty.Enabled || empty.CreditRate != "6.65" {
		t.Fatalf("empty setting: %+v %v", empty, err)
	}
}

func TestNormalizeConfigRejectsBadValues(t *testing.T) {
	bscWith := func(f func(*ChainConfig)) func(*Config) {
		return func(c *Config) {
			cc := c.Chains[ChainBSC]
			f(&cc)
			c.Chains[ChainBSC] = cc
		}
	}
	cases := map[string]func(*Config){
		"zero rate":             func(c *Config) { c.CreditRate = "0" },
		"negative rate":         func(c *Config) { c.CreditRate = "-6.65" },
		"rate typo":             func(c *Config) { c.CreditRate = "6,65" },
		"absurd rate":           func(c *Config) { c.CreditRate = "66500" },
		"zero min deposit":      func(c *Config) { c.MinDeposit = "0" },
		"scan too fast":         func(c *Config) { c.ScanIntervalSeconds = 1 },
		"unknown chain":         func(c *Config) { c.Chains["tron"] = ChainConfig{Enabled: true} },
		"unknown token":         bscWith(func(cc *ChainConfig) { cc.Tokens = []string{"SHIB"} }),
		"too few confirmations": bscWith(func(cc *ChainConfig) { cc.Confirmations = 1 }),
		"plain http node":       bscWith(func(cc *ChainConfig) { cc.RPC = []string{"http://bsc-rpc.publicnode.com", "https://bsc.drpc.org"} }),
		"node with credentials": bscWith(func(cc *ChainConfig) {
			cc.RPC = []string{"https://user:pw@bsc-rpc.publicnode.com", "https://bsc.drpc.org"}
		}),
		"loopback node":          bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://127.0.0.1:8545", "https://bsc.drpc.org"} }),
		"private network node":   bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://10.0.0.8", "https://bsc.drpc.org"} }),
		"cloud metadata node":    bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://169.254.169.254/latest", "https://bsc.drpc.org"} }),
		"platform-internal node": bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://100.64.0.9", "https://bsc.drpc.org"} }),
		"internal host name":     bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://postgres.railway.internal", "https://bsc.drpc.org"} }),
		"single node":            bscWith(func(cc *ChainConfig) { cc.RPC = []string{"https://bsc-rpc.publicnode.com"} }),
		"two nodes, one provider": bscWith(func(cc *ChainConfig) {
			cc.RPC = []string{"https://bsc-rpc.publicnode.com", "https://bsc.publicnode.com"}
		}),
		"sweep minimum under one token": func(c *Config) { c.Sweep.MinAmount = "0.5" },
		"fee cap too generous":          func(c *Config) { c.Sweep.MaxFeeNative = "1" },
		"negative daily limit":          func(c *Config) { c.Sweep.DailyTxLimit = -1 },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Enabled = true
			breakIt(&cfg)
			got, err := NormalizeConfig(cfg)
			if err == nil {
				t.Fatalf("accepted: %+v", got)
			}
			if got.Enabled {
				t.Fatal("a rejected configuration must not come back switched on")
			}
		})
	}
}

func TestStoredConfigThatNoLongerValidatesFallsBackSwitchedOff(t *testing.T) {
	h := newHarness(t)
	h.settings.m[SettingKeyConfig] = `{"enabled":true,"credit_rate":"-1"}`
	h.clock.Advance(configCacheTTL + 1)
	cfg, err := h.svc.config(h.ctx())
	if err != nil || cfg.Enabled {
		t.Fatalf("a broken stored value switched the feature on: %+v %v", cfg, err)
	}
}

func TestErrorsNeverCarryTheNodeKey(t *testing.T) {
	const secret = "v3-SECRET-PROJECT-KEY"
	url := "https://bsc-mainnet.example-node.io/" + secret + "?apikey=" + secret
	if got := redactURL(url); strings.Contains(got, secret) {
		t.Fatalf("redactURL leaked the key: %s", got)
	}
	_, err := NormalizeConfig(Config{Chains: map[string]ChainConfig{ChainBSC: {Enabled: true, RPC: []string{"http://bad.example-node.io/" + secret, url}}}})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("validation error leaked the key or was nil: %v", err)
	}
}

// --- environment pins -------------------------------------------------------

func TestLoadPins(t *testing.T) {
	v := loadCreate2Vectors(t)
	// Derived, so no private key literal lives in the repository.
	digest := Keccak256([]byte("pins test key"))
	key := hex.EncodeToString(digest[:])
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	full := map[string]string{EnvHub: v.Hub, EnvTreasury: v.Treasury, EnvInitCodeHash: v.InitCodeHash, EnvOperatorKey: key}

	if _, err := loadPins(env(nil)); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nothing set: want ErrNotConfigured, got %v", err)
	}
	pins, err := loadPins(env(full))
	if err != nil || pins.Hub.Hex() != v.Hub || pins.Treasury.Hex() != v.Treasury || pins.Operator == nil {
		t.Fatalf("full set: %+v %v", pins, err)
	}
	without := func(k string) map[string]string {
		m := map[string]string{}
		for key, val := range full {
			if key != k {
				m[key] = val
			}
		}
		return m
	}
	if pins, err := loadPins(env(without(EnvOperatorKey))); err != nil || pins.Operator != nil {
		t.Fatalf("the operator key is optional: %+v %v", pins, err)
	}
	for _, missing := range []string{EnvHub, EnvTreasury, EnvInitCodeHash} {
		if _, err := loadPins(env(without(missing))); err == nil || errors.Is(err, ErrNotConfigured) {
			t.Fatalf("missing %s must be a configuration error, got %v", missing, err)
		}
	}
	with := func(k, val string) map[string]string {
		m := without("")
		m[k] = val
		return m
	}
	bad := map[string]map[string]string{
		"hub with a broken checksum": with(EnvHub, strings.Replace(v.Hub, "D", "d", 1)),
		"treasury equals hub":        with(EnvTreasury, v.Hub),
		"zero treasury":              with(EnvTreasury, "0x0000000000000000000000000000000000000000"),
		"short init code hash":       with(EnvInitCodeHash, "0x1234"),
	}
	for name, m := range bad {
		if _, err := loadPins(env(m)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// A malformed key must be refused without echoing it.
	const garbage = "not-a-key-f00dfeed"
	if _, err := loadPins(env(with(EnvOperatorKey, garbage))); err == nil || strings.Contains(err.Error(), garbage) {
		t.Fatalf("bad key: %v", err)
	}
	// The hot key must never be the cold wallet's key.
	hot, _ := ParseOperatorKey(key)
	if _, err := loadPins(env(with(EnvTreasury, hot.Address().Hex()))); err == nil {
		t.Fatal("accepted the treasury's own key as the hot operator key")
	}
}

func TestAddressDailyLimitIsValidated(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.AddressDailyLimit != defaultAddressLimit {
		t.Fatalf("default %d", cfg.AddressDailyLimit)
	}
	// A configuration stored before the field existed gets the default.
	cfg.AddressDailyLimit = 0
	out, err := NormalizeConfig(cfg)
	if err != nil || out.AddressDailyLimit != defaultAddressLimit {
		t.Fatalf("missing value: %d %v", out.AddressDailyLimit, err)
	}
	for _, bad := range []int{-1, maxAddressLimit + 1} {
		cfg.AddressDailyLimit = bad
		if _, err := NormalizeConfig(cfg); err == nil {
			t.Errorf("address_daily_limit %d was accepted", bad)
		}
	}
	cfg.AddressDailyLimit = 1200
	if out, err := NormalizeConfig(cfg); err != nil || out.AddressDailyLimit != 1200 {
		t.Fatalf("1200: %d %v", out.AddressDailyLimit, err)
	}
}
