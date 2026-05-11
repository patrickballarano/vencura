// Package testharness wires the full VenCura app in-process for integration
// tests. It lives outside _test.go files so multiple test packages can share
// the same setup; it lives inside service/internal so it isn't exported as
// part of the public API surface.
//
// Use Boot to spin up a server with mock chain, real notification service,
// and a confirmation worker on a fast tick. The server is automatically torn
// down at the end of the test.
package testharness

import (
	"context"
	"crypto/rand"
	nethttp "net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"io"
	"log/slog"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/pkg/feed"
	"github.com/patrickballarano/vencura/service/pkg/friend"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/user"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	venhttp "github.com/patrickballarano/vencura/service/internal/http"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/internal/tokens"
)

// Stack is the integration-test fixture: full server + mock chain + notification
// service + optional fake token detector + a confirmation worker on a fast tick.
type Stack struct {
	Srv      *httptest.Server
	Chain    *mock.Client
	Notif    *notification.Service
	Detector *FakeDetector
}

// FakeDetector lets tests stub the ERC-20 detection result for any address.
type FakeDetector struct {
	Tokens []tokens.Token
}

// DetectedTokens implements tokens.Detector — returns the configured fixture.
func (f *FakeDetector) DetectedTokens(_ context.Context, _ common.Address) ([]tokens.Token, error) {
	return f.Tokens, nil
}

// Boot constructs the full server in-process. The httptest.Server is closed
// and the worker context is cancelled automatically via t.Cleanup.
//
// The confirmation worker ticks every 30ms (vs 5s in prod) so tests can wait
// on tx terminal status without sleeping for seconds.
func Boot(t *testing.T) *Stack {
	t.Helper()
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	friendships := sqlite.NewFriendshipRepo(db)
	notifsRepo := sqlite.NewNotificationRepo(db)

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	sealer, err := vencrypto.NewSealer(kek)
	require.NoError(t, err)

	ch := mock.NewClient()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hash := auth.NewHasher(bcrypt.MinCost)
	issuer := auth.NewIssuer(make([]byte, 32), 5*time.Minute, time.Hour)

	detector := &FakeDetector{}
	notifSvc := notification.New(notifsRepo, log)
	usvc := user.New(users, hash, issuer)
	wsvc := wallet.New(wallets, ch, sealer).WithTokenDetector(detector)
	fsvc := friend.New(users, wallets, friendships, notifSvc)
	feedSvc := feed.New(txs, fsvc)
	tsvc := tx.New(wallets, txs, ch, sealer, log).WithFriends(fsvc, wallets)

	router := venhttp.NewRouter(venhttp.RouterDeps{
		DB: db, Chain: ch, WalletRepo: wallets,
		UserService: usvc, WalletSvc: wsvc, TxSvc: tsvc,
		FriendSvc: fsvc, FeedSvc: feedSvc, NotifSvc: notifSvc,
		JWTIssuer: issuer, Logger: log,
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	worker := tx.NewConfirmationWorker(txs, wallets, users, ch, notifSvc, log,
		30*time.Millisecond, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go worker.Run(ctx)

	return &Stack{Srv: srv, Chain: ch, Notif: notifSvc, Detector: detector}
}

// AuthedClient registers a fresh user and returns a typed client tied to the
// resulting access token, the raw access token (for SSE auth), and the new
// user's ID.
func (s *Stack) AuthedClient(t *testing.T, email, password string) (*api.ClientWithResponses, string, string) {
	t.Helper()
	anon, err := api.NewClientWithResponses(s.Srv.URL + "/api/v1")
	require.NoError(t, err)
	reg, err := anon.RegisterUserWithResponse(context.Background(), api.RegisterUserJSONRequestBody{
		Email: openapi_types.Email(email), Password: password,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, reg.StatusCode())
	tok := reg.JSON201.Access
	c, err := api.NewClientWithResponses(s.Srv.URL+"/api/v1",
		api.WithRequestEditorFn(func(_ context.Context, r *nethttp.Request) error {
			r.Header.Set("Authorization", "Bearer "+tok)
			return nil
		}))
	require.NoError(t, err)
	return c, tok, reg.JSON201.User.Id
}

// Ptr returns a pointer to v. Convenience for the many *string / *bool / *int
// fields the generated API request types use for optional values.
func Ptr[T any](v T) *T { return &v }
