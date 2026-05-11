// Package user contains the user-account use cases: register, login, refresh.
package user

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

type Service struct {
	users  repository.UserRepo
	hash   *auth.Hasher
	issuer *auth.Issuer
	now    func() time.Time
}

func New(users repository.UserRepo, hash *auth.Hasher, issuer *auth.Issuer) *Service {
	return &Service{users: users, hash: hash, issuer: issuer, now: time.Now}
}

// Tokens is the auth pair returned to the client.
type Tokens struct {
	Access  string
	Refresh string
}

// Register creates a new user. Email is normalized to lowercase. Returns
// domain.ErrConflict if the email is already in use, ErrInvalid for bad
// input.
func (s *Service) Register(ctx context.Context, email, password string) (*domain.User, Tokens, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !looksLikeEmail(email) {
		return nil, Tokens{}, fmt.Errorf("%w: email", domain.ErrInvalid)
	}
	if len(password) < 8 {
		return nil, Tokens{}, fmt.Errorf("%w: password too short (min 8)", domain.ErrInvalid)
	}

	hash, err := s.hash.Hash(password)
	if err != nil {
		return nil, Tokens{}, err
	}
	now := s.now().UTC()
	u := &domain.User{
		ID:           uuid.NewString(),
		Email:        email,
		PasswordHash: hash,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.users.Create(ctx, u); err != nil {
		return nil, Tokens{}, err
	}
	tokens, err := s.issueBoth(u.ID)
	if err != nil {
		return nil, Tokens{}, err
	}
	return u, tokens, nil
}

// Login verifies credentials and returns tokens.
func (s *Service) Login(ctx context.Context, email, password string) (*domain.User, Tokens, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	u, err := s.users.FindByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, Tokens{}, domain.ErrUnauthorized
		}
		return nil, Tokens{}, err
	}
	ok, err := s.hash.Verify(u.PasswordHash, password)
	if err != nil {
		return nil, Tokens{}, err
	}
	if !ok {
		return nil, Tokens{}, domain.ErrUnauthorized
	}
	tokens, err := s.issueBoth(u.ID)
	if err != nil {
		return nil, Tokens{}, err
	}
	return u, tokens, nil
}

// Refresh exchanges a refresh token for a fresh access token.
func (s *Service) Refresh(_ context.Context, refresh string) (string, error) {
	uid, err := s.issuer.Verify(refresh, auth.KindRefresh)
	if err != nil {
		return "", domain.ErrUnauthorized
	}
	return s.issuer.IssueAccess(uid)
}

// Me returns the user record for id.
func (s *Service) Me(ctx context.Context, id string) (*domain.User, error) {
	return s.users.FindByID(ctx, id)
}

func (s *Service) issueBoth(uid string) (Tokens, error) {
	a, err := s.issuer.IssueAccess(uid)
	if err != nil {
		return Tokens{}, err
	}
	r, err := s.issuer.IssueRefresh(uid)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{Access: a, Refresh: r}, nil
}

func looksLikeEmail(s string) bool {
	if len(s) < 3 || len(s) > 254 {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return false
	}
	if strings.IndexByte(s[at+1:], '.') < 0 {
		return false
	}
	return true
}
