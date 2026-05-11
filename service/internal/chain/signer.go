package chain

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// GenerateKey returns a fresh secp256k1 private key (32 raw bytes) and its
// derived address. Caller should Wipe the bytes after use.
func GenerateKey() ([]byte, common.Address, error) {
	pk, err := crypto.GenerateKey()
	if err != nil {
		return nil, common.Address{}, fmt.Errorf("generate key: %w", err)
	}
	addr := crypto.PubkeyToAddress(pk.PublicKey)
	return crypto.FromECDSA(pk), addr, nil
}

// AddressFromKey derives the Ethereum address from raw 32-byte private key bytes.
func AddressFromKey(privKey []byte) (common.Address, error) {
	pk, err := crypto.ToECDSA(privKey)
	if err != nil {
		return common.Address{}, err
	}
	return crypto.PubkeyToAddress(pk.PublicKey), nil
}

// SignMessage signs an arbitrary byte string per EIP-191 (personal_sign).
//
//	keccak256("\x19Ethereum Signed Message:\n" + len(msg) + msg)
//
// The returned signature is 65 bytes: R(32) || S(32) || V(1) where V is
// adjusted to {27,28} for compatibility with eth_sign verifiers.
func SignMessage(privKey []byte, msg []byte) ([]byte, error) {
	pk, err := crypto.ToECDSA(privKey)
	if err != nil {
		return nil, fmt.Errorf("parse key: %w", err)
	}
	defer zeroKey(pk)

	hash := PersonalSignHash(msg)
	sig, err := crypto.Sign(hash, pk)
	if err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	if len(sig) != 65 {
		return nil, fmt.Errorf("unexpected signature length %d", len(sig))
	}
	if sig[64] < 27 {
		sig[64] += 27
	}
	return sig, nil
}

// PersonalSignHash returns the EIP-191 hash for msg.
func PersonalSignHash(msg []byte) []byte {
	prefix := fmt.Sprintf("\x19Ethereum Signed Message:\n%d", len(msg))
	return crypto.Keccak256([]byte(prefix), msg)
}

// SignTx signs an EIP-1559 (or legacy) transaction with privKey using the
// signer appropriate for chainID.
func SignTx(privKey []byte, tx *types.Transaction, chainID *big.Int) (*types.Transaction, error) {
	if chainID == nil {
		return nil, errors.New("nil chainID")
	}
	pk, err := crypto.ToECDSA(privKey)
	if err != nil {
		return nil, fmt.Errorf("parse key: %w", err)
	}
	defer zeroKey(pk)
	signer := types.LatestSignerForChainID(chainID)
	signed, err := types.SignTx(tx, signer, pk)
	if err != nil {
		return nil, fmt.Errorf("sign tx: %w", err)
	}
	return signed, nil
}

// EncodeTx returns the RLP encoding of a signed transaction, ready for
// eth_sendRawTransaction.
func EncodeTx(tx *types.Transaction) ([]byte, error) {
	return tx.MarshalBinary()
}

// VerifyMessage recovers the signer of an EIP-191 signature. Returns the
// recovered address (helpful in tests). Signature must be 65 bytes.
func VerifyMessage(msg, sig []byte) (common.Address, error) {
	if len(sig) != 65 {
		return common.Address{}, fmt.Errorf("signature must be 65 bytes, got %d", len(sig))
	}
	// crypto.SigToPub expects V in {0,1}. Normalise back from {27,28}.
	s := make([]byte, 65)
	copy(s, sig)
	if s[64] >= 27 {
		s[64] -= 27
	}
	pub, err := crypto.SigToPub(PersonalSignHash(msg), s)
	if err != nil {
		return common.Address{}, fmt.Errorf("recover: %w", err)
	}
	return crypto.PubkeyToAddress(*pub), nil
}

// zeroKey clears a *ecdsa.PrivateKey's D scalar best-effort.
//
// Go's GC and big.Int's internal layout make true wiping infeasible without
// unsafe; setting D to zero at least removes the value from the struct so a
// post-use heap dump won't surface it via the obvious pointer.
func zeroKey(pk *ecdsa.PrivateKey) {
	if pk == nil || pk.D == nil {
		return
	}
	pk.D.SetInt64(0)
}

