package cryptodeposit

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"strconv"
	"strings"
	"testing"
)

// evm_vectors.json is produced by an independent implementation (ethers.js,
// see contracts/deposit-forwarder/README.md), so these tests fail if our
// hand-written hashing, CREATE2, RLP or signing code disagrees with it.
type evmVectors struct {
	SaltDomain   string            `json:"salt_domain"`
	Hub          string            `json:"hub"`
	InitCodeHash string            `json:"init_code_hash"`
	Token        string            `json:"token"`
	KeccakEmpty  string            `json:"keccak_empty"`
	Selectors    map[string]string `json:"selectors"`
	Topics       map[string]string `json:"topics"`
	Create2      []struct {
		Index   string `json:"index"`
		Salt    string `json:"salt"`
		Address string `json:"address"`
	} `json:"create2"`
	KeySeed         string   `json:"key_seed"`
	OperatorAddress string   `json:"operator_address"`
	Checksums       []string `json:"checksums"`
	Txs             []struct {
		ChainID     uint64 `json:"chainId"`
		Nonce       string `json:"nonce"`
		GasPrice    string `json:"gasPrice"`
		Gas         uint64 `json:"gas"`
		Index       uint64 `json:"index"`
		Data        string `json:"data"`
		SigningHash string `json:"signing_hash"`
		Raw         string `json:"raw"`
		TxHash      string `json:"tx_hash"`
	} `json:"txs"`
	RLP []struct {
		Ints  []string `json:"ints"`
		Bytes string   `json:"bytes"`
		Enc   string   `json:"enc"`
	} `json:"rlp"`
}

func loadEVMVectors(t *testing.T) evmVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/evm_vectors.json")
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var v evmVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	return v
}

func mustAddr(t *testing.T, s string) Address {
	t.Helper()
	a, err := ParseAddress(s)
	if err != nil {
		t.Fatalf("ParseAddress(%q): %v", s, err)
	}
	return a
}

func mustHash(t *testing.T, s string) Hash {
	t.Helper()
	h, err := ParseHash(s)
	if err != nil {
		t.Fatalf("ParseHash(%q): %v", s, err)
	}
	return h
}

// testOperatorKey derives the throwaway test key from the seed in the vectors
// file, so no private key literal lives in the repository.
func testOperatorKey(t *testing.T, seed string) *OperatorKey {
	t.Helper()
	digest := Keccak256([]byte(seed))
	key, err := ParseOperatorKey(hex.EncodeToString(digest[:]))
	if err != nil {
		t.Fatalf("ParseOperatorKey: %v", err)
	}
	return key
}

func TestKeccakAndSelectorsMatchReference(t *testing.T) {
	v := loadEVMVectors(t)
	if got := Keccak256().Hex(); got != v.KeccakEmpty {
		t.Fatalf("keccak256(empty) = %s, want %s", got, v.KeccakEmpty)
	}
	if v.SaltDomain != saltDomain {
		t.Fatalf("salt domain = %q, vectors were generated for %q", saltDomain, v.SaltDomain)
	}
	ours := map[string][4]byte{
		"sweepERC20(bytes32,address)":    selSweepERC20,
		"TREASURY()":                     selTreasury,
		"initCodeHash()":                 selInitCodeHash,
		"isOperator(address)":            selIsOperator,
		"isTokenAllowed(address)":        selIsTokenAllowed,
		"enforceTokenAllowlist()":        selEnforceTokenAllowlist,
		"paused()":                       selPaused,
		"owner()":                        selOwner,
		"predictDepositAddress(bytes32)": selPredictDepositAddress,
		"balanceOf(address)":             selBalanceOf,
		"decimals()":                     selDecimals,
	}
	for sig, sel := range ours {
		want, ok := v.Selectors[sig]
		if !ok {
			t.Fatalf("vectors have no selector for %s", sig)
		}
		if got := HexBytes(sel[:]); got != want {
			t.Errorf("selector %s = %s, want %s", sig, got, want)
		}
	}
	if got := topicTransfer.Hex(); got != v.Topics["Transfer"] {
		t.Errorf("Transfer topic = %s, want %s", got, v.Topics["Transfer"])
	}
	if got := topicDepositSwept.Hex(); got != v.Topics["DepositSweptERC20"] {
		t.Errorf("DepositSweptERC20 topic = %s, want %s", got, v.Topics["DepositSweptERC20"])
	}
}

func TestDepositAddressMatchesReference(t *testing.T) {
	v := loadEVMVectors(t)
	hub := mustAddr(t, v.Hub)
	initHash := mustHash(t, v.InitCodeHash)
	if len(v.Create2) < 8 {
		t.Fatalf("expected at least 8 CREATE2 vectors, got %d", len(v.Create2))
	}
	for _, c := range v.Create2 {
		index, err := strconv.ParseUint(c.Index, 10, 64)
		if err != nil {
			t.Fatalf("index %q: %v", c.Index, err)
		}
		if got := DepositSalt(index).Hex(); got != c.Salt {
			t.Errorf("salt(%d) = %s, want %s", index, got, c.Salt)
		}
		if got := DepositAddress(hub, initHash, index).Hex(); got != c.Address {
			t.Errorf("address(%d) = %s, want %s", index, got, c.Address)
		}
	}
}

func TestCreate2AddressEIP1014Examples(t *testing.T) {
	// Examples 1 and 2 from EIP-1014.
	cases := []struct{ deployer, salt, initCode, want string }{
		{"0x0000000000000000000000000000000000000000", "0x0000000000000000000000000000000000000000000000000000000000000000", "00", "0x4D1A2e2bB4F88F0250f26Ffff098B0b30B26BF38"},
		{"0xdeadbeef00000000000000000000000000000000", "0x0000000000000000000000000000000000000000000000000000000000000000", "00", "0xB928f69Bb1D91Cd65274e3c79d8986362984fDA3"},
	}
	for _, c := range cases {
		code, _ := hex.DecodeString(c.initCode)
		got := Create2Address(mustAddr(t, c.deployer), mustHash(t, c.salt), Keccak256(code)).Hex()
		if got != c.want {
			t.Errorf("create2(%s) = %s, want %s", c.deployer, got, c.want)
		}
	}
}

func TestAddressChecksum(t *testing.T) {
	v := loadEVMVectors(t)
	for _, want := range v.Checksums {
		a := mustAddr(t, strings.ToLower(want))
		if got := a.Hex(); got != want {
			t.Errorf("checksum = %s, want %s", got, want)
		}
		if _, err := ParseAddress(want); err != nil {
			t.Errorf("ParseAddress rejected a valid checksum address %s: %v", want, err)
		}
	}
	// One flipped letter case in a mixed-case address must be rejected.
	bad := "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAeD"
	if _, err := ParseAddress(bad); err == nil {
		t.Errorf("ParseAddress accepted a bad checksum %s", bad)
	}
	for _, s := range []string{"", "0x", "5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAe", "0xzzAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"} {
		if _, err := ParseAddress(s); err == nil {
			t.Errorf("ParseAddress accepted %q", s)
		}
	}
}

func TestRLPMatchesReference(t *testing.T) {
	v := loadEVMVectors(t)
	for _, c := range v.RLP {
		var items [][]byte
		if c.Bytes != "" {
			b, err := ParseHexBytes(c.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, rlpBytes(b))
		}
		for _, s := range c.Ints {
			n, _ := new(big.Int).SetString(s, 10)
			items = append(items, rlpUint(n))
		}
		if got := HexBytes(rlpList(items...)); got != c.Enc {
			t.Errorf("rlp(%v %s) = %s, want %s", c.Ints, c.Bytes, got, c.Enc)
		}
	}
}

func TestSignSweepMatchesReference(t *testing.T) {
	v := loadEVMVectors(t)
	key := testOperatorKey(t, v.KeySeed)
	if got := key.Address().Hex(); got != v.OperatorAddress {
		t.Fatalf("operator address = %s, want %s", got, v.OperatorAddress)
	}
	hub := mustAddr(t, v.Hub)
	token := mustAddr(t, v.Token)
	if len(v.Txs) == 0 {
		t.Fatal("no transaction vectors")
	}
	for _, c := range v.Txs {
		nonce, _ := strconv.ParseUint(c.Nonce, 10, 64)
		gasPrice, _ := new(big.Int).SetString(c.GasPrice, 10)
		data := EncodeCall(selSweepERC20, DepositSalt(c.Index), AddressWord(token))
		if got := HexBytes(data); got != c.Data {
			t.Fatalf("calldata(index %d) = %s, want %s", c.Index, got, c.Data)
		}
		tx := LegacyTx{ChainID: c.ChainID, Nonce: nonce, GasPrice: gasPrice, Gas: c.Gas, To: hub, Value: new(big.Int), Data: data}
		if got := tx.SigningHash().Hex(); got != c.SigningHash {
			t.Fatalf("signing hash (chain %d nonce %d) = %s, want %s", c.ChainID, nonce, got, c.SigningHash)
		}
		raw, hash, err := key.SignSweep(tx, hub)
		if err != nil {
			t.Fatalf("SignSweep: %v", err)
		}
		if got := HexBytes(raw); got != c.Raw {
			t.Errorf("raw tx (chain %d nonce %d)\n got %s\nwant %s", c.ChainID, nonce, got, c.Raw)
		}
		if got := hash.Hex(); got != c.TxHash {
			t.Errorf("tx hash = %s, want %s", got, c.TxHash)
		}
	}
}

func TestSignSweepRefusesAnythingButAHubSweep(t *testing.T) {
	v := loadEVMVectors(t)
	key := testOperatorKey(t, v.KeySeed)
	hub := mustAddr(t, v.Hub)
	token := mustAddr(t, v.Token)
	other := mustAddr(t, "0x000000000000000000000000000000000000dEaD")
	good := func() LegacyTx {
		return LegacyTx{
			ChainID: 56, Nonce: 1, GasPrice: big.NewInt(1e9), Gas: 300000, To: hub, Value: new(big.Int),
			Data: EncodeCall(selSweepERC20, DepositSalt(1), AddressWord(token)),
		}
	}
	if _, _, err := key.SignSweep(good(), hub); err != nil {
		t.Fatalf("a valid sweep was refused: %v", err)
	}

	transfer := Selector("transfer(address,uint256)")
	cases := map[string]func(tx *LegacyTx) Address{
		"destination is not the hub": func(tx *LegacyTx) Address { tx.To = other; return hub },
		"pinned hub is zero":         func(tx *LegacyTx) Address { return Address{} },
		"sends native coin":          func(tx *LegacyTx) Address { tx.Value = big.NewInt(1); return hub },
		"token transfer calldata": func(tx *LegacyTx) Address {
			tx.Data = EncodeCall(transfer, AddressWord(other), Hash{31: 1})
			return hub
		},
		"empty calldata":       func(tx *LegacyTx) Address { tx.Data = nil; return hub },
		"extra calldata bytes": func(tx *LegacyTx) Address { tx.Data = append(tx.Data, 0); return hub },
		"zero gas price":       func(tx *LegacyTx) Address { tx.GasPrice = new(big.Int); return hub },
		"zero gas":             func(tx *LegacyTx) Address { tx.Gas = 0; return hub },
		"missing chain id":     func(tx *LegacyTx) Address { tx.ChainID = 0; return hub },
	}
	for name, mutate := range cases {
		tx := good()
		pinned := mutate(&tx)
		if raw, _, err := key.SignSweep(tx, pinned); err == nil || raw != nil {
			t.Errorf("%s: SignSweep signed it (err=%v)", name, err)
		}
	}
}

func TestParseOperatorKeyRejectsBadKeys(t *testing.T) {
	for _, s := range []string{
		"", "0x", "abcd",
		strings.Repeat("0", 64), // zero scalar
		"fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141", // the group order itself
		strings.Repeat("zz", 32),
	} {
		if _, err := ParseOperatorKey(s); err == nil {
			t.Errorf("ParseOperatorKey accepted %q", s)
		}
	}
	key, err := ParseOperatorKey("0x" + strings.Repeat("11", 32))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(key.String(), strings.Repeat("11", 8)) {
		t.Fatal("String() leaks key material")
	}
}

func TestHexHelpers(t *testing.T) {
	if n, err := ParseHexUint64("0x1a"); err != nil || n != 26 {
		t.Fatalf("ParseHexUint64(0x1a) = %d, %v", n, err)
	}
	if _, err := ParseHexUint64("0x1" + strings.Repeat("0", 16)); err == nil {
		t.Fatal("ParseHexUint64 accepted a 65-bit value")
	}
	if _, err := ParseHexBig("0x"); err == nil {
		t.Fatal("ParseHexBig accepted an empty quantity")
	}
	if HexUint64(255) != "0xff" {
		t.Fatalf("HexUint64(255) = %s", HexUint64(255))
	}
	w := AddressWord(Address{19: 7})
	if a, err := WordAddress(w); err != nil || a[19] != 7 {
		t.Fatalf("WordAddress round trip failed: %v", err)
	}
	w[0] = 1
	if _, err := WordAddress(w); err == nil {
		t.Fatal("WordAddress accepted a dirty upper word")
	}
	if b, err := wordBool(Hash{31: 1}); err != nil || !b {
		t.Fatalf("wordBool(1) = %v, %v", b, err)
	}
	if _, err := wordBool(Hash{31: 2}); err == nil {
		t.Fatal("wordBool accepted 2")
	}
}
