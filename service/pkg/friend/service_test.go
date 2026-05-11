package friend_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/friend"
)

// fakeNotifier records every Publish call.
type fakeNotifier struct {
	mu   sync.Mutex
	logs []notifLog
}
type notifLog struct {
	UserID string
	Kind   domain.NotificationKind
	// Payload omitted for brevity.
}

func (f *fakeNotifier) Publish(_ context.Context, userID string, kind domain.NotificationKind, _ any) (*domain.Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, notifLog{UserID: userID, Kind: kind})
	return &domain.Notification{ID: uuid.NewString(), UserID: userID, Kind: kind}, nil
}

type fixture struct {
	svc      *friend.Service
	users    *sqlite.UserRepo
	wallets  *sqlite.WalletRepo
	notifier *fakeNotifier
	a, b, c  *domain.User
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	friends := sqlite.NewFriendshipRepo(db)
	notifier := &fakeNotifier{}

	svc := friend.New(users, wallets, friends, notifier)

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	c := mkUser(t, users, "c@x.co")

	return &fixture{svc: svc, users: users, wallets: wallets, notifier: notifier, a: a, b: b, c: c}
}

func TestRequest_FreshPending(t *testing.T) {
	f := newFixture(t)
	got, err := f.svc.Request(context.Background(), f.a.ID, "B@X.co")
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipPending, got.Status)
	require.Equal(t, f.a.ID, got.Initiator)

	require.Len(t, f.notifier.logs, 1)
	require.Equal(t, domain.NotifFriendRequestReceived, f.notifier.logs[0].Kind)
	require.Equal(t, f.b.ID, f.notifier.logs[0].UserID)
}

func TestRequest_SelfFriendRejected(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Request(context.Background(), f.a.ID, "a@x.co")
	require.ErrorIs(t, err, domain.ErrSelfFriend)
}

func TestRequest_UnknownEmail(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Request(context.Background(), f.a.ID, "ghost@x.co")
	require.ErrorIs(t, err, domain.ErrNoSuchUser)
}

func TestRequest_DuplicatePending(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.NoError(t, err)
	_, err = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.ErrorIs(t, err, domain.ErrConflict)
}

func TestRequest_MutualPending_AutoAccepts(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.NoError(t, err)
	got, err := f.svc.Request(context.Background(), f.b.ID, "a@x.co")
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipAccepted, got.Status)

	// Notifications: A→B request, B→A accepted (auto).
	kinds := map[domain.NotificationKind]int{}
	for _, l := range f.notifier.logs {
		kinds[l.Kind]++
	}
	require.Equal(t, 1, kinds[domain.NotifFriendRequestReceived])
	require.Equal(t, 1, kinds[domain.NotifFriendRequestAccepted])

	yes, err := f.svc.AreFriends(context.Background(), f.a.ID, f.b.ID)
	require.NoError(t, err)
	require.True(t, yes)
}

func TestRequest_AlreadyFriends(t *testing.T) {
	f := newFixture(t)
	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	_, _ = f.svc.Accept(context.Background(), f.b.ID, f.a.ID)
	_, err := f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.ErrorIs(t, err, domain.ErrAlreadyFriends)
}

func TestRequest_AfterDecline_ReRequest(t *testing.T) {
	f := newFixture(t)
	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.NoError(t, f.svc.Decline(context.Background(), f.b.ID, f.a.ID))
	got, err := f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipPending, got.Status)
}

func TestAccept_OnlyRecipient(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	require.NoError(t, err)
	// Initiator can't accept their own.
	_, err = f.svc.Accept(context.Background(), f.a.ID, f.b.ID)
	require.ErrorIs(t, err, domain.ErrInvalid)

	got, err := f.svc.Accept(context.Background(), f.b.ID, f.a.ID)
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipAccepted, got.Status)
}

func TestCancel_OnlyInitiator(t *testing.T) {
	f := newFixture(t)
	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	// Recipient can't cancel.
	err := f.svc.Cancel(context.Background(), f.b.ID, f.a.ID)
	require.ErrorIs(t, err, domain.ErrForbidden)
	require.NoError(t, f.svc.Cancel(context.Background(), f.a.ID, f.b.ID))

	yes, _ := f.svc.AreFriends(context.Background(), f.a.ID, f.b.ID)
	require.False(t, yes)
}

func TestUnfriend(t *testing.T) {
	f := newFixture(t)
	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	_, _ = f.svc.Accept(context.Background(), f.b.ID, f.a.ID)
	require.NoError(t, f.svc.Unfriend(context.Background(), f.a.ID, f.b.ID))
	yes, _ := f.svc.AreFriends(context.Background(), f.a.ID, f.b.ID)
	require.False(t, yes)
}

func TestFindByEmail_ExcludesSelf(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.FindByEmail(context.Background(), f.a.ID, "a@x.co")
	require.ErrorIs(t, err, domain.ErrNoSuchUser)
	got, err := f.svc.FindByEmail(context.Background(), f.a.ID, "B@X.co")
	require.NoError(t, err)
	require.Equal(t, f.b.ID, got.ID)
}

func TestListIncomingOutgoing(t *testing.T) {
	f := newFixture(t)
	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	_, _ = f.svc.Request(context.Background(), f.c.ID, "a@x.co")

	in, err := f.svc.ListIncoming(context.Background(), f.a.ID)
	require.NoError(t, err)
	require.Len(t, in, 1)
	require.Equal(t, f.c.ID, in[0].OtherUserID)

	out, err := f.svc.ListOutgoing(context.Background(), f.a.ID)
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, f.b.ID, out[0].OtherUserID)
}

func TestListFriends_IncludesPrimaryAddress(t *testing.T) {
	f := newFixture(t)
	// Make B's primary wallet.
	w := mkWallet(t, f.wallets, f.b.ID)
	require.NoError(t, f.wallets.SetPrimary(context.Background(), f.b.ID, w.ID))

	_, _ = f.svc.Request(context.Background(), f.a.ID, "b@x.co")
	_, _ = f.svc.Accept(context.Background(), f.b.ID, f.a.ID)

	list, err := f.svc.ListFriends(context.Background(), f.a.ID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, f.b.ID, list[0].UserID)
	require.NotNil(t, list[0].PrimaryAddress)
	require.Equal(t, w.Address, *list[0].PrimaryAddress)
}

// helpers

func mkUser(t *testing.T, repo *sqlite.UserRepo, email string) *domain.User {
	t.Helper()
	u := &domain.User{
		ID: uuid.NewString(), Email: email, PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), u))
	return u
}

func mkWallet(t *testing.T, repo *sqlite.WalletRepo, userID string) *domain.Wallet {
	t.Helper()
	w := &domain.Wallet{
		ID: uuid.NewString(), UserID: userID, Name: "x",
		Address: "0x" + uuid.New().String()[:12],
		EncryptedPrivKey: []byte("ct"), KeyNonce: []byte("kn"),
		WrappedDEK: []byte("wd"), DEKNonce: []byte("dn"),
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), w))
	return w
}
