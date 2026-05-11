package sqlite_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
)

// --- WalletRepo: SetPrimary / FindPrimary / CountByUser ---

func TestWalletRepo_SetPrimary_OnlyOnePrimaryAtATime(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "p@x.co")
	w1 := mkWallet(t, wallets, u.ID)
	w2 := mkWallet(t, wallets, u.ID)
	w3 := mkWallet(t, wallets, u.ID)

	// Initially, none are primary (mkWallet didn't set it).
	require.NoError(t, wallets.SetPrimary(ctx, u.ID, w1.ID))
	got, err := wallets.FindPrimary(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, w1.ID, got.ID)

	require.NoError(t, wallets.SetPrimary(ctx, u.ID, w2.ID))
	got, err = wallets.FindPrimary(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, w2.ID, got.ID)

	// Idempotent: re-setting w2 stays w2.
	require.NoError(t, wallets.SetPrimary(ctx, u.ID, w2.ID))
	got, err = wallets.FindPrimary(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, w2.ID, got.ID)

	require.NoError(t, wallets.SetPrimary(ctx, u.ID, w3.ID))
	got, err = wallets.FindPrimary(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, w3.ID, got.ID)

	// Each previously-primary wallet should be is_primary=false now.
	all, err := wallets.ListByUser(ctx, u.ID)
	require.NoError(t, err)
	primaries := 0
	for _, w := range all {
		if w.IsPrimary {
			primaries++
		}
	}
	require.Equal(t, 1, primaries)
}

func TestWalletRepo_SetPrimary_OwnershipEnforced(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	wA := mkWallet(t, wallets, a.ID)

	err := wallets.SetPrimary(context.Background(), b.ID, wA.ID)
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestWalletRepo_FindPrimary_NotFound(t *testing.T) {
	db := testdb.New(t)
	wallets := sqlite.NewWalletRepo(db)
	_, err := wallets.FindPrimary(context.Background(), "no-such")
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestWalletRepo_CountByUser(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "c@x.co")
	for i := 0; i < 3; i++ {
		mkWallet(t, wallets, u.ID)
	}
	n, err := wallets.CountByUser(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 3, n)
}

// --- FriendshipRepo ---

func TestFriendshipRepo_UpsertGetDelete(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	repo := sqlite.NewFriendshipRepo(db)
	ctx := context.Background()

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	lo, hi := domain.CanonicalPair(a.ID, b.ID)

	require.NoError(t, repo.Upsert(ctx, &domain.Friendship{
		UserA: lo, UserB: hi,
		Status: domain.FriendshipPending, Initiator: a.ID,
	}))
	got, err := repo.Get(ctx, lo, hi)
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipPending, got.Status)
	require.Equal(t, a.ID, got.Initiator)
	require.False(t, got.CreatedAt.IsZero())

	// Update status; CreatedAt preserved.
	createdAt := got.CreatedAt
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, repo.Upsert(ctx, &domain.Friendship{
		UserA: lo, UserB: hi,
		Status: domain.FriendshipAccepted, Initiator: a.ID,
		CreatedAt: createdAt,
	}))
	got, err = repo.Get(ctx, lo, hi)
	require.NoError(t, err)
	require.Equal(t, domain.FriendshipAccepted, got.Status)

	require.NoError(t, repo.Delete(ctx, lo, hi))
	_, err = repo.Get(ctx, lo, hi)
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestFriendshipRepo_ListByUser(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	repo := sqlite.NewFriendshipRepo(db)
	ctx := context.Background()

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	c := mkUser(t, users, "c@x.co")

	mkF := func(x, y *domain.User, st domain.FriendshipStatus) {
		lo, hi := domain.CanonicalPair(x.ID, y.ID)
		require.NoError(t, repo.Upsert(ctx, &domain.Friendship{
			UserA: lo, UserB: hi, Status: st, Initiator: x.ID,
		}))
	}
	mkF(a, b, domain.FriendshipAccepted)
	mkF(a, c, domain.FriendshipPending)

	all, err := repo.ListByUser(ctx, a.ID, "")
	require.NoError(t, err)
	require.Len(t, all, 2)

	accepted, err := repo.ListByUser(ctx, a.ID, domain.FriendshipAccepted)
	require.NoError(t, err)
	require.Len(t, accepted, 1)
}

// --- NotificationRepo ---

func TestNotificationRepo_CreateListMarkRead(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	notifs := sqlite.NewNotificationRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "n@x.co")
	mk := func(kind domain.NotificationKind) string {
		id := uuid.NewString()
		require.NoError(t, notifs.Create(ctx, &domain.Notification{
			ID: id, UserID: u.ID, Kind: kind,
			Payload: `{}`, CreatedAt: time.Now().UTC(),
		}))
		return id
	}
	id1 := mk(domain.NotifFriendRequestReceived)
	time.Sleep(time.Millisecond)
	id2 := mk(domain.NotifTxTerminal)

	all, err := notifs.List(ctx, u.ID, 50, "", false)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Equal(t, id2, all[0].ID) // newest first

	count, err := notifs.UnreadCount(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 2, count)

	require.NoError(t, notifs.MarkRead(ctx, u.ID, id1))
	unread, err := notifs.List(ctx, u.ID, 50, "", true)
	require.NoError(t, err)
	require.Len(t, unread, 1)
	require.Equal(t, id2, unread[0].ID)

	require.NoError(t, notifs.MarkAllRead(ctx, u.ID))
	count, _ = notifs.UnreadCount(ctx, u.ID)
	require.Zero(t, count)
}

func TestNotificationRepo_MarkRead_WrongOwner(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	notifs := sqlite.NewNotificationRepo(db)
	ctx := context.Background()

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	id := uuid.NewString()
	require.NoError(t, notifs.Create(ctx, &domain.Notification{
		ID: id, UserID: a.ID, Kind: domain.NotifTxTerminal,
		Payload: `{}`, CreatedAt: time.Now().UTC(),
	}))
	err := notifs.MarkRead(ctx, b.ID, id)
	require.ErrorIs(t, err, domain.ErrNotFound)
}

// --- TxRepo.Feed ---

func TestTxRepo_Feed_VisibilityAndStatus(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	wA := mkWallet(t, wallets, a.ID)
	wB := mkWallet(t, wallets, b.ID)

	mkTx := func(w *domain.Wallet, status domain.TxStatus, vis domain.TxVisibility, hash string) {
		t.Helper()
		require.NoError(t, txs.Create(ctx, &domain.Tx{
			ID: uuid.NewString(), WalletID: w.ID,
			Hash: hash, FromAddr: w.Address, ToAddr: "0xabc",
			Amount: "1", Kind: domain.TxKindSend,
			Status: status, Visibility: vis,
			CreatedAt: time.Now().UTC(),
		}))
	}
	mkTx(wA, domain.TxConfirmed, domain.VisibilityFriends, "0x1") // A's confirmed friends-visible
	mkTx(wA, domain.TxConfirmed, domain.VisibilityPrivate, "0x2") // A's confirmed private (own → visible to A)
	mkTx(wA, domain.TxPending, domain.VisibilityFriends, "0x3")   // A's pending → excluded
	mkTx(wB, domain.TxConfirmed, domain.VisibilityFriends, "0x4") // B's confirmed friends-visible
	mkTx(wB, domain.TxConfirmed, domain.VisibilityPrivate, "0x5") // B's private (not visible to A)
	mkTx(wB, domain.TxFailed, domain.VisibilityFriends, "0x6")    // B's failed → excluded

	// A's feed includes A and B.
	feed, err := txs.Feed(ctx, a.ID, []string{a.ID, b.ID}, 50, "")
	require.NoError(t, err)
	hashes := map[string]bool{}
	for _, r := range feed {
		hashes[r.Hash] = true
	}
	require.True(t, hashes["0x1"])
	require.True(t, hashes["0x2"]) // A's own private
	require.False(t, hashes["0x3"], "pending excluded")
	require.True(t, hashes["0x4"])
	require.False(t, hashes["0x5"], "B's private not visible to A")
	require.False(t, hashes["0x6"], "failed excluded")
}

func TestTxRepo_Feed_RecipientEmailJoin(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	wA := mkWallet(t, wallets, a.ID)
	wB := mkWallet(t, wallets, b.ID)

	// Tx from A → B's address. Should resolve recipient.
	require.NoError(t, txs.Create(ctx, &domain.Tx{
		ID: uuid.NewString(), WalletID: wA.ID,
		Hash:     "0xfeed",
		FromAddr: wA.Address,
		ToAddr:   strings.ToLower(wB.Address), // case-insensitive match
		Amount:   "1", Kind: domain.TxKindFriend,
		Status: domain.TxConfirmed, Visibility: domain.VisibilityFriends,
		CreatedAt: time.Now().UTC(),
	}))

	feed, err := txs.Feed(ctx, a.ID, []string{a.ID, b.ID}, 50, "")
	require.NoError(t, err)
	require.Len(t, feed, 1)
	require.NotNil(t, feed[0].RecipientEmail)
	require.Equal(t, "b@x.co", *feed[0].RecipientEmail)
}
