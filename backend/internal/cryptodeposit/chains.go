package cryptodeposit

import (
	"sort"
	"strings"
)

// Token is one stablecoin accepted on a chain.
//
// Token contracts are compiled in on purpose. A deposit is credited only when
// the Transfer log was emitted by one of these contracts, so neither the admin
// page nor a tampered settings row can make the scanner accept a look-alike
// token.
type Token struct {
	Symbol   string
	Contract Address
	Decimals int
}

// Chain is one EVM network the deposit address works on.
type Chain struct {
	Key          string // stable identifier stored in the database
	Name         string // shown to users
	Standard     string // the label exchanges use for the network ("BEP20")
	ChainID      uint64
	NativeSymbol string
	// ExplorerTx / ExplorerAddress are URL prefixes; the hash or address is appended.
	ExplorerTx      string
	ExplorerAddress string
	// DefaultRPC lists free public endpoints run by independent operators. A
	// deposit is credited only after two of them agree, so the list must name
	// at least two operators.
	DefaultRPC           []string
	DefaultConfirmations int
	// BlockMillis is the approximate block time, used only to tell users how
	// long confirmation takes.
	BlockMillis int
	Tokens      []Token
}

func mustAddress(s string) Address {
	a, err := ParseAddress(s)
	if err != nil {
		panic("cryptodeposit: bad compiled-in address " + s)
	}
	return a
}

// ChainBSC is the only network enabled today. Adding a network means adding an
// entry here and deploying the hub on it at the same address.
const ChainBSC = "bsc"

var chainRegistry = map[string]Chain{
	ChainBSC: {
		Key:             ChainBSC,
		Name:            "BNB Smart Chain",
		Standard:        "BEP20",
		ChainID:         56,
		NativeSymbol:    "BNB",
		ExplorerTx:      "https://bscscan.com/tx/",
		ExplorerAddress: "https://bscscan.com/address/",
		// Free endpoints that need no account, picked by measurement (2026-12,
		// the scanner's own query at its own pace: every one answered 60 of 60
		// requests, p90 under 0.4 s). The first healthy endpoint is used, so
		// the order is the preference. What each one can do differs:
		//   publicnode   scans, and serves long spans when catching up
		//   48.club      scans, but only the latest 250 blocks
		//   blxrbdn      scans; slow on long spans
		//   bnbchain     the chain's own endpoint: no eth_getLogs, so it only
		//                confirms deposits and sends transactions
		//   blockrazor   at most 10 addresses per log query, so in practice
		//                it only confirms deposits and sends transactions
		// Measured and left out: drpc.org and 1rpc.io (rate limits and
		// timeouts at one request every few seconds). A keyed free plan is not
		// automatically better: one widely used plan documents a 10-block
		// limit for eth_getLogs, less than one scanner pass on a chain with
		// 0.45 s blocks. The admin page's node test shows what a node can do.
		DefaultRPC: []string{
			"https://bsc-rpc.publicnode.com",
			"https://rpc-bsc.48.club",
			"https://bsc.rpc.blxrbdn.com",
			"https://bsc-dataseed.bnbchain.org",
			"https://bsc.blockrazor.xyz",
		},
		DefaultConfirmations: 15,
		BlockMillis:          450,
		Tokens: []Token{
			{Symbol: "USDT", Contract: mustAddress("0x55d398326f99059fF775485246999027B3197955"), Decimals: 18},
			{Symbol: "USDC", Contract: mustAddress("0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d"), Decimals: 18},
		},
	},
}

// LookupChain returns the compiled-in definition of a chain.
func LookupChain(key string) (Chain, bool) {
	c, ok := chainRegistry[strings.ToLower(strings.TrimSpace(key))]
	return c, ok
}

// KnownChains lists every compiled-in chain key in a stable order.
func KnownChains() []string {
	keys := make([]string, 0, len(chainRegistry))
	for k := range chainRegistry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Token returns the chain's token with the given symbol.
func (c Chain) Token(symbol string) (Token, bool) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	for _, t := range c.Tokens {
		if t.Symbol == symbol {
			return t, true
		}
	}
	return Token{}, false
}

// TokenByContract returns the chain's token deployed at the given contract.
func (c Chain) TokenByContract(contract Address) (Token, bool) {
	for _, t := range c.Tokens {
		if t.Contract == contract {
			return t, true
		}
	}
	return Token{}, false
}
