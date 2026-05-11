package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/user"
)

func newSvc(t *testing.T) *user.Service {
	t.Helper()
	db := testdb.New(t)
	return user.New(
		sqlite.NewUserRepo(db),
		auth.NewHasher(bcrypt.MinCost),
		auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour),
	)
}

func TestRegister_HappyPath(t *testing.T) {
	s := newSvc(t)
	u, tokens, err := s.Register(context.Background(), " Alice@Example.com ", "password123")
	require.NoError(t, err)
	require.Equal(t, "alice@example.com", u.Email)
	require.NotEmpty(t, tokens.Access)
	require.NotEmpty(t, tokens.Refresh)
}

func TestRegister_BadEmail(t *testing.T) {
	s := newSvc(t)
	_, _, err := s.Register(context.Background(), "no-at-sign", "password123")
	require.ErrorIs(t, err, domain.ErrInvalid)
}

func TestRegister_ShortPassword(t *testing.T) {
	s := newSvc(t)
	_, _, err := s.Register(context.Background(), "a@b.co", "short")
	require.ErrorIs(t, err, domain.ErrInvalid)
}

func TestRegister_DuplicateEmail(t *testing.T) {
	s := newSvc(t)
	_, _, err := s.Register(context.Background(), "a@b.co", "password123")
	require.NoError(t, err)
	_, _, err = s.Register(context.Background(), "a@b.co", "password123")
	require.ErrorIs(t, err, domain.ErrConflict)
}

func TestLogin_OK_AndWrongPassword(t *testing.T) {
	s := newSvc(t)
	_, _, err := s.Register(context.Background(), "a@b.co", "password123")
	require.NoError(t, err)

	_, tokens, err := s.Login(context.Background(), "A@B.co", "password123")
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Access)

	_, _, err = s.Login(context.Background(), "a@b.co", "wrong-password")
	require.ErrorIs(t, err, domain.ErrUnauthorized)
}

func TestLogin_UnknownEmail(t *testing.T) {
	s := newSvc(t)
	_, _, err := s.Login(context.Background(), "no@one.co", "password123")
	require.ErrorIs(t, err, domain.ErrUnauthorized)
}

func TestRefresh_OK(t *testing.T) {
	s := newSvc(t)
	_, tokens, err := s.Register(context.Background(), "a@b.co", "password123")
	require.NoError(t, err)
	access, err := s.Refresh(context.Background(), tokens.Refresh)
	require.NoError(t, err)
	require.NotEmpty(t, access)
	// Note: a freshly minted access token issued in the same second as the
	// original will have identical claims and therefore identical bytes;
	// don't assert inequality here.
}

func TestRefresh_AccessTokenRejected(t *testing.T) {
	s := newSvc(t)
	_, tokens, err := s.Register(context.Background(), "a@b.co", "password123")
	require.NoError(t, err)
	_, err = s.Refresh(context.Background(), tokens.Access)
	require.ErrorIs(t, err, domain.ErrUnauthorized)
}
