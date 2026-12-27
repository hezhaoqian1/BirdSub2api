package cryptodeposit

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// ---------------------------------------------------------------------------
// RLP (only what a legacy transaction needs: byte strings and one flat list).
// ---------------------------------------------------------------------------

func rlpLength(n int, offset byte) []byte {
	if n < 56 {
		return []byte{offset + byte(n)}
	}
	be := new(big.Int).SetInt64(int64(n)).Bytes()
	return append([]byte{offset + 55 + byte(len(be))}, be...)
}

func rlpBytes(b []byte) []byte {
	if len(b) == 1 && b[0] < 0x80 {
		return []byte{b[0]}
	}
	return append(rlpLength(len(b), 0x80), b...)
}

// rlpUint encodes an unsigned integer as its minimal big-endian byte string
// (zero is the empty string).
func rlpUint(n *big.Int) []byte {
	if n == nil || n.Sign() == 0 {
		return []byte{0x80}
	}
	return rlpBytes(n.Bytes())
}

func rlpList(items ...[]byte) []byte {
	size := 0
	for _, it := range items {
		size += len(it)
	}
	out := make([]byte, 0, size+9)
	out = append(out, rlpLength(size, 0xc0)...)
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

// ---------------------------------------------------------------------------
// Legacy (type 0) transaction with EIP-155 replay protection. Every EVM chain
// this package targets accepts it, and it keeps fee handling to one number.
// ---------------------------------------------------------------------------

// LegacyTx is an unsigned legacy transaction.
type LegacyTx struct {
	ChainID  uint64
	Nonce    uint64
	GasPrice *big.Int
	Gas      uint64
	To       Address
	Value    *big.Int
	Data     []byte
}

func (tx LegacyTx) fields() [][]byte {
	return [][]byte{
		rlpUint(new(big.Int).SetUint64(tx.Nonce)),
		rlpUint(tx.GasPrice),
		rlpUint(new(big.Int).SetUint64(tx.Gas)),
		rlpBytes(tx.To[:]),
		rlpUint(tx.Value),
		rlpBytes(tx.Data),
	}
}

// SigningHash is keccak256(rlp([nonce, gasPrice, gas, to, value, data, chainId, 0, 0])).
func (tx LegacyTx) SigningHash() Hash {
	items := append(tx.fields(), rlpUint(new(big.Int).SetUint64(tx.ChainID)), rlpUint(nil), rlpUint(nil))
	return Keccak256(rlpList(items...))
}

// OperatorKey is the gas-only hot key. It deliberately has no method that
// returns the private key and no generic "sign anything" method.
type OperatorKey struct {
	key  *secp256k1.PrivateKey
	addr Address
}

// ParseOperatorKey reads a 32-byte hex private key (with or without 0x).
func ParseOperatorKey(raw string) (*OperatorKey, error) {
	body := strip0x(strings.TrimSpace(raw))
	if len(body) != 64 {
		return nil, errors.New("operator key must be 32 bytes of hex")
	}
	b, err := hex.DecodeString(body)
	if err != nil {
		return nil, errors.New("operator key must be 32 bytes of hex")
	}
	var scalar secp256k1.ModNScalar
	if overflow := scalar.SetByteSlice(b); overflow || scalar.IsZero() {
		return nil, errors.New("operator key is not a valid secp256k1 key")
	}
	key := secp256k1.NewPrivateKey(&scalar)
	return &OperatorKey{key: key, addr: pubKeyAddress(key.PubKey())}, nil
}

func pubKeyAddress(pub *secp256k1.PublicKey) Address {
	uncompressed := pub.SerializeUncompressed() // 0x04 || X || Y
	digest := Keccak256(uncompressed[1:])
	var a Address
	copy(a[:], digest[12:])
	return a
}

// Address is the operator's account address.
func (k *OperatorKey) Address() Address { return k.addr }

// String never prints key material.
func (k *OperatorKey) String() string { return "OperatorKey(" + k.addr.Hex() + ")" }

// errSignerRefused marks a transaction the operator key will not sign.
var errSignerRefused = errors.New("operator signer refused the transaction")

// SignSweep signs a hub sweep transaction and nothing else. The checks below
// are the server-side half of the contract's guarantee: even if a bug or a
// compromised database handed this function arbitrary inputs, the key only
// ever signs a zero-value call of sweepERC20 on the pinned hub.
func (k *OperatorKey) SignSweep(tx LegacyTx, pinnedHub Address) (raw []byte, hash Hash, err error) {
	switch {
	case pinnedHub.IsZero() || tx.To != pinnedHub:
		return nil, Hash{}, fmt.Errorf("%w: destination is not the pinned hub", errSignerRefused)
	case tx.Value != nil && tx.Value.Sign() != 0:
		return nil, Hash{}, fmt.Errorf("%w: value must be zero", errSignerRefused)
	case len(tx.Data) != 4+64 || [4]byte(tx.Data[:4]) != selSweepERC20:
		return nil, Hash{}, fmt.Errorf("%w: calldata is not sweepERC20(bytes32,address)", errSignerRefused)
	case tx.ChainID == 0 || tx.Gas == 0 || tx.GasPrice == nil || tx.GasPrice.Sign() <= 0:
		return nil, Hash{}, fmt.Errorf("%w: incomplete transaction", errSignerRefused)
	}
	return k.signLegacy(tx)
}

func (k *OperatorKey) signLegacy(tx LegacyTx) ([]byte, Hash, error) {
	digest := tx.SigningHash()
	// SignCompact returns [27+recid(+4 if compressed) || R || S] with a
	// deterministic (RFC 6979) nonce and a canonical low S.
	sig := ecdsa.SignCompact(k.key, digest[:], false)
	if len(sig) != 65 || sig[0] < 27 || sig[0] > 30 {
		return nil, Hash{}, errors.New("unexpected signature encoding")
	}
	recid := uint64(sig[0] - 27)
	if recid > 1 {
		// recid 2/3 means R overflowed the group order: never happens in
		// practice and is not representable in an EIP-155 v.
		return nil, Hash{}, errors.New("unsupported signature recovery id")
	}
	v := new(big.Int).SetUint64(tx.ChainID)
	v.Mul(v, big.NewInt(2)).Add(v, new(big.Int).SetUint64(35+recid))
	r := new(big.Int).SetBytes(sig[1:33])
	s := new(big.Int).SetBytes(sig[33:65])

	items := append(tx.fields(), rlpUint(v), rlpUint(r), rlpUint(s))
	raw := rlpList(items...)
	return raw, Keccak256(raw), nil
}
