package http_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"math/big"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	venhttp "github.com/patrickballarano/vencura/service/internal/http"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/feed"
	"github.com/patrickballarano/vencura/service/pkg/friend"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	tokensPkg "github.com/patrickballarano/vencura/service/internal/tokens"
	"github.com/patrickballarano/vencura/service/pkg/user"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
)

// =============================================================================
// Harness
//
// One generic factory `newHarness(t)` builds the full server with default
// services. Tests that need a custom token detector pass an option.
// `client()` and `client(token)` return typed Go clients generated from the
// OpenAPI spec — `c.RegisterUserWithResponse(ctx, body)` instead of raw HTTP.
// =============================================================================

type harness struct {
	srv   *httptest.Server
	chain *mock.Client
	notif *notification.Service
}

type harnessOpt func(*harnessConfig)
type harnessConfig struct {
	tokenDetector tokensPkg.Detector
}

func withTokenDetector(d tokensPkg.Detector) harnessOpt {
	return func(c *harnessConfig) { c.tokenDetector = d }
}

func newHarness(t *testing.T, opts ...harnessOpt) *harness {
	t.Helper()
	cfg := harnessConfig{tokenDetector: tokensPkg.NoopDetector{}}
	for _, o := range opts {
		o(&cfg)
	}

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
	issuer := auth.NewIssuer(make([]byte, 32), time.Minute, time.Hour)

	notifSvc := notification.New(notifsRepo, log)
	usvc := user.New(users, hash, issuer)
	wsvc := wallet.New(wallets, ch, sealer).WithTokenDetector(cfg.tokenDetector)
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
	return &harness{srv: srv, chain: ch, notif: notifSvc}
}

// anonClient returns a typed client that doesn't attach an Authorization header.
func (h *harness) anonClient(t *testing.T) *api.ClientWithResponses {
	t.Helper()
	c, err := api.NewClientWithResponses(h.srv.URL + "/api/v1")
	require.NoError(t, err)
	return c
}

// client returns a typed client that attaches `Authorization: Bearer <tok>`
// to every request via a RequestEditorFn.
func (h *harness) client(t *testing.T, tok string) *api.ClientWithResponses {
	t.Helper()
	c, err := api.NewClientWithResponses(h.srv.URL+"/api/v1",
		api.WithRequestEditorFn(func(_ context.Context, r *nethttp.Request) error {
			r.Header.Set("Authorization", "Bearer "+tok)
			return nil
		}),
	)
	require.NoError(t, err)
	return c
}

// register is the most-repeated test setup step. Returns a typed authed client.
func (h *harness) register(t *testing.T, email, password string) (*api.ClientWithResponses, string, string) {
	t.Helper()
	resp, err := h.anonClient(t).RegisterUserWithResponse(context.Background(),
		api.RegisterUserJSONRequestBody{Email: openapi_types.Email(email), Password: password},
	)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, resp.StatusCode())
	require.NotNil(t, resp.JSON201)
	return h.client(t, resp.JSON201.Access), resp.JSON201.Access, resp.JSON201.User.Id
}

// =============================================================================
// Auth
// =============================================================================

func TestRegisterLoginMe(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	anon := h.anonClient(t)

	reg, err := anon.RegisterUserWithResponse(ctx, api.RegisterUserJSONRequestBody{
		Email: "alice@x.co", Password: "password1234",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, reg.StatusCode())
	require.NotEmpty(t, reg.JSON201.Access)

	authed := h.client(t, reg.JSON201.Access)
	me, err := authed.GetMeWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, me.StatusCode())
	require.Equal(t, openapi_types.Email("alice@x.co"), me.JSON200.User.Email)

	// /me without token → 401
	noauth, err := anon.GetMeWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusUnauthorized, noauth.StatusCode())

	// duplicate register → 409
	dup, err := anon.RegisterUserWithResponse(ctx, api.RegisterUserJSONRequestBody{
		Email: "alice@x.co", Password: "password1234",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusConflict, dup.StatusCode())

	// login wrong password → 401
	wrong, err := anon.LoginUserWithResponse(ctx, api.LoginUserJSONRequestBody{
		Email: "alice@x.co", Password: "nope",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusUnauthorized, wrong.StatusCode())
}

func TestRefreshFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	anon := h.anonClient(t)

	reg, err := anon.RegisterUserWithResponse(ctx, api.RegisterUserJSONRequestBody{
		Email: "x@y.co", Password: "password1234",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, reg.StatusCode())

	rr, err := anon.RefreshTokenWithResponse(ctx, api.RefreshTokenJSONRequestBody{
		Refresh: reg.JSON201.Refresh,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, rr.StatusCode())
	require.NotEmpty(t, rr.JSON200.Access)

	// New access token works on /me.
	authed := h.client(t, rr.JSON200.Access)
	me, err := authed.GetMeWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, me.StatusCode())
}

// =============================================================================
// Wallets
// =============================================================================

func TestWalletCreateBalanceSign(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w, err := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, w.StatusCode())
	require.NotEmpty(t, w.JSON201.Address)

	h.chain.SetBalance(common.HexToAddress(w.JSON201.Address), big.NewInt(123_000_000))
	bal, err := authed.GetWalletBalanceWithResponse(ctx, w.JSON201.Id, &api.GetWalletBalanceParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, bal.StatusCode())
	require.Equal(t, "123000000", bal.JSON200.Amount)
	require.Equal(t, "ETH", bal.JSON200.Symbol)

	sig, err := authed.SignMessageWithResponse(ctx, w.JSON201.Id, api.SignMessageJSONRequestBody{Message: "hello"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, sig.StatusCode())
	require.Equal(t, w.JSON201.Address, sig.JSON200.Address)
	require.Len(t, sig.JSON200.Signature, 2+65*2)
}

func TestWalletOwnership_404(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")
	b, _, _ := h.register(t, "bob@x.co", "password1234")

	w, err := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("a")})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, w.StatusCode())

	got, err := b.GetWalletWithResponse(ctx, w.JSON201.Id)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, got.StatusCode())
}

func TestSend_202(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	h.chain.SetBalance(common.HexToAddress(w.JSON201.Address), big.NewInt(1_000_000_000_000))

	send, err := authed.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1000",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())
	require.NotEmpty(t, send.JSON202.TxHash)
	require.Equal(t, "pending", send.JSON202.Status)
}

func TestSend_BadInput_400(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")
	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})

	// "to" is not a hex address.
	resp, err := authed.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "not-an-address", Amount: "1",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusBadRequest, resp.StatusCode())
}

// TestSend_WithMemo_RoundTrip: memo on the request body lands on the
// persisted Tx and is exposed back through the typed API surface.
func TestSend_WithMemo_RoundTrip(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	h.chain.SetBalance(common.HexToAddress(w.JSON201.Address), big.NewInt(1_000_000_000_000))

	memo := "pizza 🍕"
	send, err := authed.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1000",
		Memo: &memo,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())

	got, err := authed.GetTransactionByHashWithResponse(ctx, send.JSON202.TxHash)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, got.StatusCode())
	require.NotNil(t, got.JSON200.Memo)
	require.Equal(t, memo, *got.JSON200.Memo)
	require.True(t, got.JSON200.MemoOnChain)
}

// TestSend_MemoTooLong_400: oversize memos rejected at the HTTP boundary.
func TestSend_MemoTooLong_400(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")
	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})

	huge := make([]byte, 257)
	for i := range huge {
		huge[i] = 'a'
	}
	memo := string(huge)
	resp, err := authed.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1",
		Memo: &memo,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusBadRequest, resp.StatusCode())
}

func TestSetPrimary(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w1, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("first")})
	require.True(t, w1.JSON201.IsPrimary, "first wallet auto-primary")
	w2, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("second")})
	require.False(t, w2.JSON201.IsPrimary)

	prim, err := authed.SetPrimaryWalletWithResponse(ctx, w2.JSON201.Id)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, prim.StatusCode())

	list, _ := authed.ListWalletsWithResponse(ctx)
	for _, w := range *list.JSON200 {
		if w.Id == w2.JSON201.Id {
			require.True(t, w.IsPrimary)
		} else {
			require.False(t, w.IsPrimary)
		}
	}
}

// =============================================================================
// Health
// =============================================================================

func TestHealthz(t *testing.T) {
	h := newHarness(t)
	resp, err := nethttp.Get(h.srv.URL + "/healthz")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, nethttp.StatusOK, resp.StatusCode)
}

func TestReadyz_OK(t *testing.T) {
	h := newHarness(t)
	resp, err := nethttp.Get(h.srv.URL + "/readyz")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, nethttp.StatusOK, resp.StatusCode)
}

// =============================================================================
// Users + Friends
// =============================================================================

func TestUserSearch(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")
	_, _, _ = h.register(t, "bob@x.co", "password1234")

	hit, err := a.SearchUserByEmailWithResponse(ctx, &api.SearchUserByEmailParams{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, hit.StatusCode())

	self, err := a.SearchUserByEmailWithResponse(ctx, &api.SearchUserByEmailParams{Email: "alice@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, self.StatusCode())

	miss, err := a.SearchUserByEmailWithResponse(ctx, &api.SearchUserByEmailParams{Email: "ghost@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, miss.StatusCode())
}

func TestFriendsFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, aID := h.register(t, "alice@x.co", "password1234")
	b, _, bID := h.register(t, "bob@x.co", "password1234")

	req, err := a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, req.StatusCode())

	in, err := b.ListFriendRequestsWithResponse(ctx,
		&api.ListFriendRequestsParams{Direction: dirPtr(api.Incoming)})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, in.StatusCode())
	require.Len(t, *in.JSON200, 1)
	require.Equal(t, aID, (*in.JSON200)[0].OtherUserId)

	acc, err := b.AcceptFriendRequestWithResponse(ctx, aID)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, acc.StatusCode())

	list, err := a.ListFriendsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, list.StatusCode())
	require.Len(t, *list.JSON200, 1)
	require.Equal(t, bID, (*list.JSON200)[0].UserId)

	un, err := b.UnfriendWithResponse(ctx, aID)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNoContent, un.StatusCode())

	post, _ := a.ListFriendsWithResponse(ctx)
	require.Empty(t, *post.JSON200)
}

func TestFriendsFlow_MutualAutoAccept(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")
	b, _, _ := h.register(t, "bob@x.co", "password1234")

	one, err := a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, one.StatusCode())

	two, err := b.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "alice@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, two.StatusCode(), "mutual pending → auto-accepted")
}

func TestFriendsRequest_AlreadyFriends_409(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, aID := h.register(t, "alice@x.co", "password1234")
	b, _, _ := h.register(t, "bob@x.co", "password1234")

	_, _ = a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	_, _ = b.AcceptFriendRequestWithResponse(ctx, aID)

	again, err := a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusConflict, again.StatusCode())
}

// =============================================================================
// SendToFriend
// =============================================================================

func TestSendToFriend_HappyPath_AndNoFriendForbidden(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")
	b, _, bID := h.register(t, "bob@x.co", "password1234")

	wA, _ := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	h.chain.SetBalance(common.HexToAddress(wA.JSON201.Address), big.NewInt(1_000_000_000_000))
	_, _ = b.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})

	// Not friends yet → 403.
	stranger, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: bID, Amount: "1",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusForbidden, stranger.StatusCode())

	// Friend up.
	_, _ = a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	in, _ := b.ListFriendRequestsWithResponse(ctx,
		&api.ListFriendRequestsParams{Direction: dirPtr(api.Incoming)})
	_, _ = b.AcceptFriendRequestWithResponse(ctx, (*in.JSON200)[0].OtherUserId)

	send, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: bID, Amount: "100",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())
}

func TestSendToFriend_AcceptsDecimalAmount(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")
	b, _, bID := h.register(t, "bob@x.co", "password1234")

	wA, _ := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	h.chain.SetBalance(common.HexToAddress(wA.JSON201.Address), big.NewInt(1_000_000_000_000_000))
	_, _ = b.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})

	// Friend up (using helper inline).
	_, _ = a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	in, _ := b.ListFriendRequestsWithResponse(ctx,
		&api.ListFriendRequestsParams{Direction: dirPtr(api.Incoming)})
	_, _ = b.AcceptFriendRequestWithResponse(ctx, (*in.JSON200)[0].OtherUserId)

	// 0.001 ETH (decimal) should be accepted; backend converts to wei.
	ok, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: bID, Amount: "0.001",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, ok.StatusCode())

	// 19 fractional digits exceeds ETH's 18-decimal precision → 400.
	bad, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: bID, Amount: "0.0000000000000000005",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusBadRequest, bad.StatusCode())
}

// =============================================================================
// Notifications
// =============================================================================

func TestNotifications_ListMarkRead(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, uid := h.register(t, "alice@x.co", "password1234")

	_, err := h.notif.Publish(ctx, uid, domain.NotifTxTerminal, map[string]string{"hash": "0xabc"})
	require.NoError(t, err)

	page, err := authed.ListNotificationsWithResponse(ctx, &api.ListNotificationsParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, page.StatusCode())
	require.Len(t, page.JSON200.Items, 1)
	require.Equal(t, 1, page.JSON200.UnreadCount)

	id := page.JSON200.Items[0].Id
	mark, err := authed.MarkNotificationReadWithResponse(ctx, id)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNoContent, mark.StatusCode())

	unread, _ := authed.ListNotificationsWithResponse(ctx,
		&api.ListNotificationsParams{UnreadOnly: boolPtr(true)})
	require.Empty(t, unread.JSON200.Items)
}

// =============================================================================
// SSE — kept manual since EventSource isn't typed-client friendly
// =============================================================================

func TestNotificationsStream(t *testing.T) {
	h := newHarness(t)
	_, accessTok, uid := h.register(t, "alice@x.co", "password1234")

	url := h.srv.URL + "/api/v1/notifications/stream?access=" + accessTok
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := nethttp.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := nethttp.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, nethttp.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	require.Eventually(t, func() bool { return h.notif.SubCount(uid) == 1 },
		time.Second, 20*time.Millisecond)
	_, err = h.notif.Publish(context.Background(), uid, domain.NotifFriendRequestReceived,
		map[string]string{"from_email": "x@y.co"})
	require.NoError(t, err)

	scanner := bufio.NewScanner(resp.Body)
	deadline := time.Now().Add(2 * time.Second)
	var sawEvent, sawData bool
	for scanner.Scan() && time.Now().Before(deadline) {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: friend_request_received") {
			sawEvent = true
		}
		if strings.HasPrefix(line, "data:") {
			sawData = true
		}
		if sawEvent && sawData {
			return
		}
	}
	t.Fatalf("did not receive expected SSE event (event=%v data=%v)", sawEvent, sawData)
}

func TestNotificationsStream_RejectsMissingToken(t *testing.T) {
	h := newHarness(t)
	resp, err := nethttp.Get(h.srv.URL + "/api/v1/notifications/stream")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, nethttp.StatusUnauthorized, resp.StatusCode)
}

// =============================================================================
// Feed + Tokens
// =============================================================================

func TestFeed_OwnAndFriends(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a, _, _ := h.register(t, "alice@x.co", "password1234")

	wA, _ := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	h.chain.SetBalance(common.HexToAddress(wA.JSON201.Address), big.NewInt(1_000_000))
	h.chain.NextHash = common.HexToHash("0xa1b2c3")
	_, _ = a.SendTransactionWithResponse(ctx, wA.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1",
	})

	// Pending tx → not in feed yet.
	feed, err := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
	require.NoError(t, err)
	require.Empty(t, feed.JSON200.Items)
}

func TestTokens_NoDetector_ReturnsEmpty(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	resp, err := authed.ListWalletTokensWithResponse(ctx, w.JSON201.Id, &api.ListWalletTokensParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusOK, resp.StatusCode())
	require.Empty(t, *resp.JSON200)
}

func TestTokens_WithDetector(t *testing.T) {
	usdc := common.HexToAddress("0x000000000000000000000000000000000000beef")
	weth := common.HexToAddress("0x000000000000000000000000000000000000feed")
	det := &fakeDetector{out: []tokensPkg.Token{
		{Address: usdc, Symbol: "USDC", Name: "USD Coin", Decimals: 6},
		{Address: weth, Symbol: "WETH", Name: "Wrapped Ether", Decimals: 18},
	}}
	h := newHarness(t, withTokenDetector(det))
	ctx := context.Background()
	authed, _, _ := h.register(t, "alice@x.co", "password1234")

	w, _ := authed.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: ptr("main")})
	addr := common.HexToAddress(w.JSON201.Address)
	h.chain.SetERC20Balance(usdc, addr, big.NewInt(123_000_000), 6, "USDC")
	h.chain.SetERC20Balance(weth, addr, big.NewInt(0), 18, "WETH")

	def, err := authed.ListWalletTokensWithResponse(ctx, w.JSON201.Id, &api.ListWalletTokensParams{})
	require.NoError(t, err)
	require.Len(t, *def.JSON200, 1)
	require.Equal(t, "USDC", (*def.JSON200)[0].Symbol)

	all, err := authed.ListWalletTokensWithResponse(ctx, w.JSON201.Id,
		&api.ListWalletTokensParams{IncludeZero: boolPtr(true)})
	require.NoError(t, err)
	require.Len(t, *all.JSON200, 2)

	// Ownership: foreign user gets 404.
	other, _, _ := h.register(t, "bob@x.co", "password1234")
	bad, err := other.ListWalletTokensWithResponse(ctx, w.JSON201.Id, &api.ListWalletTokensParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, bad.StatusCode())
}

// =============================================================================
// Helpers
// =============================================================================

type fakeDetector struct {
	out []tokensPkg.Token
}

func (f *fakeDetector) DetectedTokens(_ context.Context, _ common.Address) ([]tokensPkg.Token, error) {
	return f.out, nil
}

func ptr[T any](v T) *T { return &v }

func boolPtr(b bool) *bool { return &b }

func dirPtr(d api.ListFriendRequestsParamsDirection) *api.ListFriendRequestsParamsDirection {
	return &d
}
