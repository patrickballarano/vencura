package auth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/patrickballarano/vencura/service/internal/auth"
)

func TestHasher_RoundTrip(t *testing.T) {
	h := auth.NewHasher(bcrypt.MinCost)
	hash, err := h.Hash("hunter2")
	require.NoError(t, err)
	require.NotEqual(t, "hunter2", hash)

	ok, err := h.Verify(hash, "hunter2")
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = h.Verify(hash, "wrong")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestHasher_EmptyPassword(t *testing.T) {
	h := auth.NewHasher(bcrypt.MinCost)
	_, err := h.Hash("")
	require.Error(t, err)
}

func TestIssuer_AccessRoundTrip(t *testing.T) {
	iss := auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour)
	tok, err := iss.IssueAccess("user-1")
	require.NoError(t, err)
	uid, err := iss.Verify(tok, auth.KindAccess)
	require.NoError(t, err)
	require.Equal(t, "user-1", uid)
}

func TestIssuer_KindMismatchRejected(t *testing.T) {
	iss := auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour)
	tok, _ := iss.IssueRefresh("user-1")
	_, err := iss.Verify(tok, auth.KindAccess)
	require.Error(t, err)
	require.Contains(t, err.Error(), "kind")
}

func TestIssuer_Expired(t *testing.T) {
	iss := auth.NewIssuer(make([]byte, 32), time.Second, time.Hour)
	now := time.Now()
	iss.Now = func() time.Time { return now }
	tok, _ := iss.IssueAccess("user-1")

	// Move time forward past expiry.
	iss.Now = func() time.Time { return now.Add(2 * time.Second) }
	_, err := iss.Verify(tok, auth.KindAccess)
	require.Error(t, err)
}

func TestIssuer_BadSignature(t *testing.T) {
	a := auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour)
	b := auth.NewIssuer(append(make([]byte, 31), 1), time.Minute, time.Hour)
	tok, _ := a.IssueAccess("user-1")
	_, err := b.Verify(tok, auth.KindAccess)
	require.Error(t, err)
}

func TestIssuer_Garbled(t *testing.T) {
	iss := auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour)
	_, err := iss.Verify("not-a-jwt", auth.KindAccess)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "verify"))
}
