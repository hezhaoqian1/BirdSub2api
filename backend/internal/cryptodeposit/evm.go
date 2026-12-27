// Package cryptodeposit implements on-chain stablecoin deposits: every user
// gets one fixed deposit address, any amount sent to it is credited at a fixed
// rate, and the funds are forwarded to a cold treasury by a keyless on-chain
// forwarder (contracts/deposit-forwarder).
//
// The server never holds a key that can move deposits. The only key it may
// hold is the gas-only operator key, which can do exactly one thing on-chain:
// ask the hub contract to forward a deposit address's balance to the treasury
// that was fixed when the contract was deployed.
//
// The package does not import the service layer; it talks to the host through
// the small ports in ports.go so it can be tested on its own.
package cryptodeposit

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/sha3"
)

// Address is a 20-byte EVM account address.
type Address [20]byte

// Hash is a 32-byte value: a Keccak-256 digest, a block hash, a tx hash, a
// CREATE2 salt or one ABI word.
type Hash [32]byte

var (
	errBadAddress = errors.New("invalid EVM address")
	errBadHash    = errors.New("invalid 32-byte hex value")
)

// Keccak256 hashes the concatenation of the given byte slices.
func Keccak256(parts ...[]byte) Hash {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	var out Hash
	h.Sum(out[:0])
	return out
}

func strip0x(s string) string {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		return s[2:]
	}
	return s
}

// ParseAddress accepts a 0x-prefixed 40-hex-digit address. An all-lowercase or
// all-uppercase address is accepted as is; a mixed-case one must carry a valid
// EIP-55 checksum, so a single mistyped character is rejected.
func ParseAddress(s string) (Address, error) {
	var a Address
	s = strings.TrimSpace(s)
	body := strip0x(s)
	if len(body) != 40 || len(s) != 42 {
		return a, errBadAddress
	}
	raw, err := hex.DecodeString(body)
	if err != nil {
		return a, errBadAddress
	}
	copy(a[:], raw)
	if body != strings.ToLower(body) && body != strings.ToUpper(body) && a.Hex()[2:] != body {
		return Address{}, fmt.Errorf("%w: bad checksum", errBadAddress)
	}
	return a, nil
}

// IsZero reports whether the address is the zero address.
func (a Address) IsZero() bool { return a == Address{} }

// Lower returns the 0x-prefixed lowercase form used as the database key.
func (a Address) Lower() string { return "0x" + hex.EncodeToString(a[:]) }

// Hex returns the EIP-55 mixed-case checksum form shown to people.
func (a Address) Hex() string {
	lower := hex.EncodeToString(a[:])
	digest := Keccak256([]byte(lower))
	out := []byte(lower)
	for i, c := range out {
		if c < 'a' || c > 'f' {
			continue
		}
		nibble := digest[i/2]
		if i%2 == 0 {
			nibble >>= 4
		}
		if nibble&0x0f >= 8 {
			out[i] = c - 32
		}
	}
	return "0x" + string(out)
}

// ParseHash accepts a 0x-prefixed 64-hex-digit value.
func ParseHash(s string) (Hash, error) {
	var h Hash
	s = strings.TrimSpace(s)
	body := strip0x(s)
	if len(body) != 64 || len(s) != 66 {
		return h, errBadHash
	}
	raw, err := hex.DecodeString(body)
	if err != nil {
		return h, errBadHash
	}
	copy(h[:], raw)
	return h, nil
}

// Hex returns the 0x-prefixed lowercase form.
func (h Hash) Hex() string { return "0x" + hex.EncodeToString(h[:]) }

// IsZero reports whether every byte is zero.
func (h Hash) IsZero() bool { return h == Hash{} }

// saltDomain must equal _SALT_DOMAIN in contracts/deposit-forwarder
// (BirdDepositHub.computeSalt), so the hub's own helper derives the same salt
// from the same index. A cold-wallet rescue can then be done with nothing but
// the index shown in the admin page.
const saltDomain = "birdapi:deposit:v1:"

// DepositSalt is the CREATE2 salt of deposit index i:
// keccak256(abi.encodePacked("birdapi:deposit:v1:", uint64(i))).
func DepositSalt(index uint64) Hash {
	var be [8]byte
	binary.BigEndian.PutUint64(be[:], index)
	return Keccak256([]byte(saltDomain), be[:])
}

// Create2Address is the EIP-1014 address
// keccak256(0xff ++ deployer ++ salt ++ keccak256(initCode))[12:].
// For a deposit address the deployer is the hub contract, so nobody but the
// hub can ever put code there.
func Create2Address(deployer Address, salt, initCodeHash Hash) Address {
	digest := Keccak256([]byte{0xff}, deployer[:], salt[:], initCodeHash[:])
	var a Address
	copy(a[:], digest[12:])
	return a
}

// DepositAddress is the forwarder address of deposit index i under one hub.
func DepositAddress(hub Address, initCodeHash Hash, index uint64) Address {
	return Create2Address(hub, DepositSalt(index), initCodeHash)
}

// ---------------------------------------------------------------------------
// Minimal ABI helpers. Every call this package makes takes only static
// 32-byte arguments, so a full ABI library is not needed.
// ---------------------------------------------------------------------------

// Selector returns the 4-byte function selector of a canonical signature.
func Selector(signature string) [4]byte {
	h := Keccak256([]byte(signature))
	var s [4]byte
	copy(s[:], h[:4])
	return s
}

var (
	selSweepERC20            = Selector("sweepERC20(bytes32,address)")
	selTreasury              = Selector("TREASURY()")
	selInitCodeHash          = Selector("initCodeHash()")
	selIsOperator            = Selector("isOperator(address)")
	selIsTokenAllowed        = Selector("isTokenAllowed(address)")
	selEnforceTokenAllowlist = Selector("enforceTokenAllowlist()")
	selPaused                = Selector("paused()")
	selOwner                 = Selector("owner()")
	selPendingOwner          = Selector("pendingOwner()")
	selPredictDepositAddress = Selector("predictDepositAddress(bytes32)")
	selBalanceOf             = Selector("balanceOf(address)")
	selDecimals              = Selector("decimals()")

	// topicTransfer is keccak256("Transfer(address,address,uint256)").
	topicTransfer = Keccak256([]byte("Transfer(address,address,uint256)"))
	// topicDepositSwept is the hub event emitted for every forwarded deposit.
	topicDepositSwept = Keccak256([]byte("DepositSweptERC20(bytes32,address,address,address,uint256)"))
)

// AddressWord left-pads an address to one ABI word.
func AddressWord(a Address) Hash {
	var w Hash
	copy(w[12:], a[:])
	return w
}

// WordAddress reads an address out of one ABI word and rejects a word whose
// upper 12 bytes are not zero.
func WordAddress(w Hash) (Address, error) {
	var a Address
	for _, b := range w[:12] {
		if b != 0 {
			return a, errBadAddress
		}
	}
	copy(a[:], w[12:])
	return a, nil
}

// EncodeCall builds calldata: selector followed by static 32-byte arguments.
func EncodeCall(selector [4]byte, args ...Hash) []byte {
	out := make([]byte, 0, 4+32*len(args))
	out = append(out, selector[:]...)
	for _, a := range args {
		out = append(out, a[:]...)
	}
	return out
}

// HexBytes renders bytes as a 0x-prefixed hex string for JSON-RPC.
func HexBytes(b []byte) string { return "0x" + hex.EncodeToString(b) }

// ParseHexBytes decodes a 0x-prefixed hex string of any even length.
func ParseHexBytes(s string) ([]byte, error) {
	body := strip0x(strings.TrimSpace(s))
	if len(body)%2 != 0 {
		return nil, errors.New("odd-length hex")
	}
	return hex.DecodeString(body)
}

// ParseHexBig decodes a JSON-RPC quantity ("0x1a", "0x0").
func ParseHexBig(s string) (*big.Int, error) {
	body := strip0x(strings.TrimSpace(s))
	if body == "" || len(body) > 64 {
		return nil, fmt.Errorf("invalid hex quantity %q", s)
	}
	n, ok := new(big.Int).SetString(body, 16)
	if !ok {
		return nil, fmt.Errorf("invalid hex quantity %q", s)
	}
	return n, nil
}

// ParseHexUint64 decodes a JSON-RPC quantity that must fit in 64 bits.
func ParseHexUint64(s string) (uint64, error) {
	n, err := ParseHexBig(s)
	if err != nil {
		return 0, err
	}
	if !n.IsUint64() {
		return 0, fmt.Errorf("hex quantity %q overflows uint64", s)
	}
	return n.Uint64(), nil
}

// HexUint64 renders a JSON-RPC quantity.
func HexUint64(n uint64) string { return fmt.Sprintf("0x%x", n) }

// wordAt returns the i-th 32-byte word of ABI return data.
func wordAt(data []byte, i int) (Hash, error) {
	var w Hash
	if len(data) < (i+1)*32 {
		return w, fmt.Errorf("ABI data too short: %d bytes, need word %d", len(data), i)
	}
	copy(w[:], data[i*32:(i+1)*32])
	return w, nil
}

func wordBig(w Hash) *big.Int { return new(big.Int).SetBytes(w[:]) }

func wordBool(w Hash) (bool, error) {
	for _, b := range w[:31] {
		if b != 0 {
			return false, errors.New("ABI bool word has high bits set")
		}
	}
	switch w[31] {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, errors.New("ABI bool word is not 0 or 1")
}
