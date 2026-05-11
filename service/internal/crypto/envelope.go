// Package crypto implements envelope encryption for wallet private keys.
//
// Each wallet gets a fresh 32-byte data encryption key (DEK) drawn from
// crypto/rand. The private key is encrypted with AES-256-GCM under the DEK.
// The DEK itself is encrypted with AES-256-GCM under a master key encryption
// key (KEK) loaded from MASTER_KEK_B64. Both ciphertexts and nonces are
// persisted on the wallet row.
//
// Why envelope (vs direct KEK encryption): rotating the master KEK only
// requires re-encrypting the wrapped DEKs (one row each), not every wallet's
// priv-key ciphertext.
//
// In production the KEK would live in KMS / CloudHSM and never enter app
// memory. Real custody (Fireblocks) goes further: MPC, where the key is
// never reconstructed in one place.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// Envelope is the cipher state stored on a wallet row.
type Envelope struct {
	Ciphertext []byte // priv key encrypted under DEK
	KeyNonce   []byte // 12 bytes
	WrappedDEK []byte // DEK encrypted under KEK
	DEKNonce   []byte // 12 bytes
}

// Sealer encrypts and decrypts wallet private keys using a master KEK.
type Sealer struct {
	kek cipher.AEAD
}

// NewSealer constructs a Sealer from a 32-byte master KEK.
func NewSealer(kek []byte) (*Sealer, error) {
	if len(kek) != 32 {
		return nil, fmt.Errorf("kek must be 32 bytes, got %d", len(kek))
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("gcm: %w", err)
	}
	return &Sealer{kek: aead}, nil
}

// Seal encrypts plaintext, producing an Envelope.
//
// The caller is expected to wipe plaintext after calling.
func (s *Sealer) Seal(plaintext []byte) (Envelope, error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return Envelope{}, fmt.Errorf("rand dek: %w", err)
	}
	defer wipe(dek)

	dekBlock, err := aes.NewCipher(dek)
	if err != nil {
		return Envelope{}, fmt.Errorf("aes(dek): %w", err)
	}
	dekAEAD, err := cipher.NewGCM(dekBlock)
	if err != nil {
		return Envelope{}, fmt.Errorf("gcm(dek): %w", err)
	}

	keyNonce := make([]byte, dekAEAD.NonceSize())
	if _, err := rand.Read(keyNonce); err != nil {
		return Envelope{}, fmt.Errorf("rand keynonce: %w", err)
	}
	ciphertext := dekAEAD.Seal(nil, keyNonce, plaintext, nil)

	dekNonce := make([]byte, s.kek.NonceSize())
	if _, err := rand.Read(dekNonce); err != nil {
		return Envelope{}, fmt.Errorf("rand deknonce: %w", err)
	}
	wrappedDEK := s.kek.Seal(nil, dekNonce, dek, nil)

	return Envelope{
		Ciphertext: ciphertext,
		KeyNonce:   keyNonce,
		WrappedDEK: wrappedDEK,
		DEKNonce:   dekNonce,
	}, nil
}

// Open decrypts the envelope and returns the plaintext private key.
//
// Callers MUST wipe the returned slice with Wipe as soon as they're done
// with it. Recommended pattern:
//
//	pk, err := sealer.Open(env)
//	if err != nil { ... }
//	defer crypto.Wipe(pk)
func (s *Sealer) Open(env Envelope) ([]byte, error) {
	if len(env.WrappedDEK) == 0 || len(env.DEKNonce) == 0 ||
		len(env.Ciphertext) == 0 || len(env.KeyNonce) == 0 {
		return nil, errors.New("envelope: empty field")
	}
	if len(env.DEKNonce) != s.kek.NonceSize() {
		return nil, fmt.Errorf("envelope: dek nonce size %d, want %d", len(env.DEKNonce), s.kek.NonceSize())
	}
	dek, err := s.kek.Open(nil, env.DEKNonce, env.WrappedDEK, nil)
	if err != nil {
		return nil, fmt.Errorf("unwrap dek: %w", err)
	}
	defer wipe(dek)

	dekBlock, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	dekAEAD, err := cipher.NewGCM(dekBlock)
	if err != nil {
		return nil, err
	}
	if len(env.KeyNonce) != dekAEAD.NonceSize() {
		return nil, fmt.Errorf("envelope: key nonce size %d, want %d", len(env.KeyNonce), dekAEAD.NonceSize())
	}
	pt, err := dekAEAD.Open(nil, env.KeyNonce, env.Ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt key: %w", err)
	}
	return pt, nil
}

// Wipe overwrites b with zeros. Use to clear plaintext key material.
func Wipe(b []byte) { wipe(b) }

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
