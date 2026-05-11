package auth

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TokenKind distinguishes access from refresh tokens. Refresh tokens cannot
// be used to call protected APIs; access tokens cannot be used to mint new
// tokens. Mismatched kinds are rejected by Verify.
type TokenKind string

const (
	KindAccess  TokenKind = "access"
	KindRefresh TokenKind = "refresh"
)

// Claims is the JWT body for VenCura tokens.
type Claims struct {
	Kind TokenKind `json:"kind"`
	jwt.RegisteredClaims
}

// Issuer mints and verifies tokens with HMAC-SHA256.
type Issuer struct {
	Secret     []byte
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	Now        func() time.Time // injectable for tests
}

// NewIssuer constructs an Issuer. Use auth.WithNow for tests.
func NewIssuer(secret []byte, accessTTL, refreshTTL time.Duration) *Issuer {
	if len(secret) < 16 {
		panic("auth: jwt secret too short")
	}
	return &Issuer{
		Secret: secret, AccessTTL: accessTTL, RefreshTTL: refreshTTL,
		Now: time.Now,
	}
}

// IssueAccess returns a signed access token for userID.
func (i *Issuer) IssueAccess(userID string) (string, error) {
	return i.issue(userID, KindAccess, i.AccessTTL)
}

// IssueRefresh returns a signed refresh token for userID.
func (i *Issuer) IssueRefresh(userID string) (string, error) {
	return i.issue(userID, KindRefresh, i.RefreshTTL)
}

func (i *Issuer) issue(userID string, kind TokenKind, ttl time.Duration) (string, error) {
	now := i.Now()
	claims := Claims{
		Kind: kind,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Issuer:    "vencura",
		},
	}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return t.SignedString(i.Secret)
}

// Verify parses and validates a token, returning the user ID. The expected
// kind ensures access/refresh tokens aren't used interchangeably.
func (i *Issuer) Verify(tokenStr string, expect TokenKind) (string, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer("vencura"),
		jwt.WithTimeFunc(i.Now),
	)
	var claims Claims
	t, err := parser.ParseWithClaims(tokenStr, &claims, func(t *jwt.Token) (any, error) {
		return i.Secret, nil
	})
	if err != nil {
		return "", fmt.Errorf("verify: %w", err)
	}
	if !t.Valid {
		return "", errors.New("token invalid")
	}
	if claims.Kind != expect {
		return "", fmt.Errorf("token kind = %q, want %q", claims.Kind, expect)
	}
	if claims.Subject == "" {
		return "", errors.New("missing subject")
	}
	return claims.Subject, nil
}
