// Package auth handles password hashing and JWT issue/verify.
//
// Password hashing uses bcrypt; the cost is injectable so tests can use
// MinCost while production uses 12.
package auth

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// Hasher hashes and verifies passwords.
type Hasher struct{ Cost int }

// NewHasher returns a Hasher using the given bcrypt cost.
func NewHasher(cost int) *Hasher { return &Hasher{Cost: cost} }

// Hash returns the bcrypt hash of password. Empty passwords are rejected.
func (h *Hasher) Hash(password string) (string, error) {
	if password == "" {
		return "", errors.New("empty password")
	}
	b, err := bcrypt.GenerateFromPassword([]byte(password), h.Cost)
	if err != nil {
		return "", fmt.Errorf("bcrypt: %w", err)
	}
	return string(b), nil
}

// Verify reports whether password matches hash. A non-nil error means a
// real failure (corrupt hash); a false bool with nil error means mismatch.
func (h *Hasher) Verify(hash, password string) (bool, error) {
	err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}
	return false, err
}
