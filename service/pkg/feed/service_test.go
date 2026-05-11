package feed_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/feed"
)

type fakeCohort struct{ ids []string }

func (f *fakeCohort) ListFriendIDs(_ context.Context, _ string) ([]string, error) {
	return f.ids, nil
}

func TestFeed_OnlyConfirmedSelfAndFriends(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	c := mkUser(t, users, "c@x.co") // not a friend
	wA := mkWallet(t, wallets, a.ID)
	wB := mkWallet(t, wallets, b.ID)
	wC := mkWallet(t, wallets, c.ID)

	mk := func(w *domain.Wallet, st domain.TxStatus, vis domain.TxVisibility) {
		t.Helper()
		require.NoError(t, txs.Create(context.Background(), &domain.Tx{
			ID: uuid.NewString(), WalletID: w.ID,
			Hash: uuid.NewString(),
			FromAddr: w.Address, ToAddr: "0x", Amount: "1",
			Kind: domain.TxKindSend, Status: st, Visibility: vis,
			CreatedAt: time.Now().UTC(),
		}))
	}
	mk(wA, domain.TxConfirmed, domain.VisibilityFriends)  // self confirmed
	mk(wA, domain.TxPending, domain.VisibilityFriends)    // self pending → excluded
	mk(wA, domain.TxConfirmed, domain.VisibilityPrivate)  // self private → visible to A
	mk(wB, domain.TxConfirmed, domain.VisibilityFriends)  // friend confirmed
	mk(wB, domain.TxConfirmed, domain.VisibilityPrivate)  // friend private → excluded
	mk(wB, domain.TxFailed, domain.VisibilityFriends)     // friend failed → excluded
	mk(wC, domain.TxConfirmed, domain.VisibilityFriends)  // stranger → excluded

	svc := feed.New(txs, &fakeCohort{ids: []string{b.ID}})
	page, err := svc.Get(context.Background(), a.ID, 50, "")
	require.NoError(t, err)

	// Expect 3: self confirmed (friends), self confirmed (private), friend confirmed (friends).
	require.Len(t, page.Items, 3)
	for _, it := range page.Items {
		require.Equal(t, domain.TxConfirmed, it.Status)
	}
}

// TestFeed_PrivateMirrorHiddenFromRecipient covers the privacy fix: when
// the sender broadcasts a private tx, the mirror row on the recipient's
// wallet must NOT appear in the recipient's feed (their wallet history is
// the right surface for it). The sender still sees their own private rows.
func TestFeed_PrivateMirrorHiddenFromRecipient(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	a := mkUser(t, users, "alice@x.co")
	b := mkUser(t, users, "bob@x.co")
	wA := mkWallet(t, wallets, a.ID)
	wB := mkWallet(t, wallets, b.ID)

	hash := "0xprivate"
	now := time.Now().UTC()
	// Sender row: alice → bob, private.
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wA.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address, Amount: "1",
		Kind: domain.TxKindSend, Status: domain.TxConfirmed, Visibility: domain.VisibilityPrivate,
		CreatedAt: now,
	}))
	// Mirror row: bob's perspective.
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wB.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address, Amount: "1",
		Kind: domain.TxKindReceived, Status: domain.TxConfirmed, Visibility: domain.VisibilityPrivate,
		CreatedAt: now,
	}))

	// Bob's feed (cohort = bob + alice as friend) — should NOT contain the
	// private tx, even though Bob owns the mirror row.
	svc := feed.New(txs, &fakeCohort{ids: []string{a.ID}})
	bPage, err := svc.Get(context.Background(), b.ID, 50, "")
	require.NoError(t, err)
	require.Empty(t, bPage.Items, "private mirror must not appear in recipient's feed")

	// Alice's feed (cohort = alice + bob) — should contain the sender row.
	aPage, err := svc.Get(context.Background(), a.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, aPage.Items, 1, "actor still sees their own private send")
	require.NotEqual(t, domain.TxKindReceived, aPage.Items[0].Kind)
}

// TestFeed_WalletNameHiddenFromOthers covers the privacy fix: a wallet's
// human-readable name (e.g. "savings") is the owner's internal naming choice,
// so it must NOT appear on feed items where the actor is someone other than
// the viewing user. The owner still sees their own wallet name on their own
// feed entries.
func TestFeed_WalletNameHiddenFromOthers(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	a := mkUser(t, users, "alice@x.co")
	b := mkUser(t, users, "bob@x.co")
	wA := mkNamedWallet(t, wallets, a.ID, "alice-savings")
	wB := mkNamedWallet(t, wallets, b.ID, "bob-checking")

	hash := "0xnamedtx"
	now := time.Now().UTC()
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wA.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address, Amount: "1",
		Kind: domain.TxKindFriend, Status: domain.TxConfirmed,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wB.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address, Amount: "1",
		Kind: domain.TxKindReceived, Status: domain.TxConfirmed,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))

	// Alice's own feed: she's the actor, so her wallet name comes through.
	svc := feed.New(txs, &fakeCohort{ids: []string{b.ID}})
	aPage, err := svc.Get(context.Background(), a.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, aPage.Items, 1)
	require.Equal(t, "alice-savings", aPage.Items[0].WalletName,
		"actor sees their own wallet name")

	// Bob's feed: same tx (after dedupe, sender perspective wins) — but he
	// must NOT see Alice's wallet label.
	svcB := feed.New(txs, &fakeCohort{ids: []string{a.ID}})
	bPage, err := svcB.Get(context.Background(), b.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, bPage.Items, 1)
	require.Equal(t, "", bPage.Items[0].WalletName,
		"non-actor must not see the source wallet's name")
	require.Equal(t, a.ID, bPage.Items[0].ActorID,
		"after dedupe the sender's perspective wins, but name is still hidden")
}

// TestFeed_DedupesByHash covers v3.2's mirror behavior: when a friend tx has
// both a sender row (kind=friend) and a recipient row (kind=received) under
// the same hash, the feed must show exactly one entry, preferring the
// sender's perspective.
func TestFeed_DedupesByHash(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	a := mkUser(t, users, "a@x.co")
	b := mkUser(t, users, "b@x.co")
	wA := mkWallet(t, wallets, a.ID)
	wB := mkWallet(t, wallets, b.ID)

	hash := "0xshareddedupe"
	now := time.Now().UTC()
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wA.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address,
		Amount: "100", Kind: domain.TxKindFriend, Status: domain.TxConfirmed,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wB.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address,
		Amount: "100", Kind: domain.TxKindReceived, Status: domain.TxConfirmed,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))

	svc := feed.New(txs, &fakeCohort{ids: []string{b.ID}})
	page, err := svc.Get(context.Background(), a.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1, "mirror row should be deduped")
	require.NotEqual(t, domain.TxKindReceived, page.Items[0].Kind,
		"should prefer the sender's perspective")
}

func TestFeed_CursorPagination(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	u := mkUser(t, users, "u@x.co")
	w := mkWallet(t, wallets, u.ID)

	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		require.NoError(t, txs.Create(context.Background(), &domain.Tx{
			ID: uuid.NewString(), WalletID: w.ID,
			Hash: uuid.NewString(),
			FromAddr: w.Address, ToAddr: "0x", Amount: "1",
			Kind: domain.TxKindSend, Status: domain.TxConfirmed, Visibility: domain.VisibilityFriends,
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}))
	}

	svc := feed.New(txs, &fakeCohort{ids: nil})
	p1, err := svc.Get(context.Background(), u.ID, 2, "")
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	require.NotEmpty(t, p1.NextCursor)

	p2, err := svc.Get(context.Background(), u.ID, 2, p1.NextCursor)
	require.NoError(t, err)
	require.Len(t, p2.Items, 2)
	require.NotEqual(t, p1.Items[0].ID, p2.Items[0].ID)

	p3, err := svc.Get(context.Background(), u.ID, 2, p2.NextCursor)
	require.NoError(t, err)
	require.Len(t, p3.Items, 1)
	require.Empty(t, p3.NextCursor) // last page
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
	return mkNamedWallet(t, repo, userID, "x")
}

func mkNamedWallet(t *testing.T, repo *sqlite.WalletRepo, userID, name string) *domain.Wallet {
	t.Helper()
	w := &domain.Wallet{
		ID: uuid.NewString(), UserID: userID, Name: name,
		Address: "0x" + uuid.New().String()[:12],
		EncryptedPrivKey: []byte("ct"), KeyNonce: []byte("kn"),
		WrappedDEK: []byte("wd"), DEKNonce: []byte("dn"),
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), w))
	return w
}
