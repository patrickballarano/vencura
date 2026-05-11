package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
)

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
		ID: uuid.NewString(), UserID: userID, Name: "main",
		Address:          "0x" + uuid.New().String()[:8],
		EncryptedPrivKey: []byte("ct"), KeyNonce: []byte("kn"),
		WrappedDEK: []byte("wd"), DEKNonce: []byte("dn"),
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), w))
	return w
}

func TestUserRepo_CreateAndFind(t *testing.T) {
	db := testdb.New(t)
	repo := sqlite.NewUserRepo(db)
	ctx := context.Background()

	u := mkUser(t, repo, "alice@example.com")
	got, err := repo.FindByEmail(ctx, "alice@example.com")
	require.NoError(t, err)
	require.Equal(t, u.ID, got.ID)

	got2, err := repo.FindByID(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, u.Email, got2.Email)
}

func TestUserRepo_DuplicateEmailIsConflict(t *testing.T) {
	db := testdb.New(t)
	repo := sqlite.NewUserRepo(db)

	mkUser(t, repo, "bob@example.com")
	dup := &domain.User{
		ID: uuid.NewString(), Email: "bob@example.com", PasswordHash: "y",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	err := repo.Create(context.Background(), dup)
	require.ErrorIs(t, err, domain.ErrConflict)
}

func TestUserRepo_NotFound(t *testing.T) {
	db := testdb.New(t)
	repo := sqlite.NewUserRepo(db)
	_, err := repo.FindByEmail(context.Background(), "nope@example.com")
	require.ErrorIs(t, err, domain.ErrNotFound)
	_, err = repo.FindByID(context.Background(), "no-such-id")
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestWalletRepo_CRUD(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "carol@example.com")
	w1 := mkWallet(t, wallets, u.ID)
	w2 := mkWallet(t, wallets, u.ID)

	got, err := wallets.FindByID(ctx, w1.ID)
	require.NoError(t, err)
	require.Equal(t, w1.Address, got.Address)
	require.Equal(t, w1.EncryptedPrivKey, got.EncryptedPrivKey)

	list, err := wallets.ListByUser(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, w1.ID, list[0].ID) // ASC by created_at
	require.Equal(t, w2.ID, list[1].ID)
}

func TestWalletRepo_NotFound(t *testing.T) {
	db := testdb.New(t)
	wallets := sqlite.NewWalletRepo(db)
	_, err := wallets.FindByID(context.Background(), "no-such")
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestTxRepo_CreateFindList(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "dave@example.com")
	w := mkWallet(t, wallets, u.ID)

	mk := func(hash string, status domain.TxStatus) *domain.Tx {
		return &domain.Tx{
			ID: uuid.NewString(), WalletID: w.ID,
			Hash: hash, FromAddr: w.Address, ToAddr: "0xabc",
			Amount: "1000", Kind: domain.TxKindSend, Status: status,
			CreatedAt: time.Now().UTC(),
		}
	}
	t1 := mk("0x1", domain.TxConfirmed)
	t1.CreatedAt = time.Now().UTC().Add(-2 * time.Hour)
	t2 := mk("0x2", domain.TxPending)
	t2.CreatedAt = time.Now().UTC().Add(-1 * time.Hour)
	t3 := mk("0x3", domain.TxPending)
	t3.CreatedAt = time.Now().UTC()
	for _, tx := range []*domain.Tx{t1, t2, t3} {
		require.NoError(t, txs.Create(ctx, tx))
	}

	got, err := txs.FindByHash(ctx, "0x2")
	require.NoError(t, err)
	require.Equal(t, t2.ID, got.ID)

	list, err := txs.ListByWallet(ctx, w.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, list, 3)
	require.Equal(t, "0x3", list[0].Hash) // newest first

	pend, err := txs.ListPending(ctx)
	require.NoError(t, err)
	require.Len(t, pend, 2)
}

func TestTxRepo_ListByWallet_CursorPagination(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "eve@example.com")
	w := mkWallet(t, wallets, u.ID)

	base := time.Now().UTC().Add(-10 * time.Hour)
	for i := 0; i < 5; i++ {
		require.NoError(t, txs.Create(ctx, &domain.Tx{
			ID: uuid.NewString(), WalletID: w.ID,
			Hash:      uuid.NewString(),
			FromAddr:  w.Address, ToAddr: "0x",
			Amount:    "1",
			Kind:      domain.TxKindSend,
			Status:    domain.TxConfirmed,
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}))
	}

	page1, err := txs.ListByWallet(ctx, w.ID, 2, "")
	require.NoError(t, err)
	require.Len(t, page1, 2)

	page2, err := txs.ListByWallet(ctx, w.ID, 2, page1[len(page1)-1].ID)
	require.NoError(t, err)
	require.Len(t, page2, 2)
	// No overlap between pages
	require.NotEqual(t, page1[0].ID, page2[0].ID)

	page3, err := txs.ListByWallet(ctx, w.ID, 2, page2[len(page2)-1].ID)
	require.NoError(t, err)
	require.Len(t, page3, 1)
}

func TestTxRepo_UpdateStatus(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "frank@example.com")
	w := mkWallet(t, wallets, u.ID)
	tx := &domain.Tx{
		ID: uuid.NewString(), WalletID: w.ID,
		Hash: "0xabc", FromAddr: w.Address, ToAddr: "0x",
		Amount: "1", Kind: domain.TxKindSend, Status: domain.TxPending,
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, txs.Create(ctx, tx))

	bn := int64(123)
	gas := int64(21000)
	fee := "1000000000000"
	now := time.Now().UTC()
	require.NoError(t, txs.UpdateStatus(ctx, tx.Hash, repository.StatusPatch{
		Status: domain.TxConfirmed, BlockNumber: &bn, GasUsed: &gas,
		FeeWei: &fee, ConfirmedAt: &now,
	}))

	got, err := txs.FindByHash(ctx, tx.Hash)
	require.NoError(t, err)
	require.Equal(t, domain.TxConfirmed, got.Status)
	require.NotNil(t, got.BlockNumber)
	require.Equal(t, bn, *got.BlockNumber)
}

func TestTxRepo_MemoRoundTrip(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	ctx := context.Background()

	u := mkUser(t, users, "memo@example.com")
	w := mkWallet(t, wallets, u.ID)

	memo := "pizza 🍕"
	row := &domain.Tx{
		ID: uuid.NewString(), WalletID: w.ID,
		Hash: "0xmemo", FromAddr: w.Address, ToAddr: "0xabc",
		Amount: "1", Kind: domain.TxKindSend, Status: domain.TxPending,
		Memo: &memo, MemoOnChain: true,
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, txs.Create(ctx, row))

	got, err := txs.FindByHash(ctx, row.Hash)
	require.NoError(t, err)
	require.NotNil(t, got.Memo)
	require.Equal(t, memo, *got.Memo)
	require.True(t, got.MemoOnChain)

	// A row written without a memo should round-trip with Memo=nil and
	// MemoOnChain=false (the column default).
	bare := &domain.Tx{
		ID: uuid.NewString(), WalletID: w.ID,
		Hash: "0xbare", FromAddr: w.Address, ToAddr: "0xabc",
		Amount: "1", Kind: domain.TxKindSend, Status: domain.TxPending,
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, txs.Create(ctx, bare))
	gotBare, err := txs.FindByHash(ctx, bare.Hash)
	require.NoError(t, err)
	require.Nil(t, gotBare.Memo)
	require.False(t, gotBare.MemoOnChain)
}

func TestTxRepo_UpdateStatus_NotFound(t *testing.T) {
	db := testdb.New(t)
	txs := sqlite.NewTxRepo(db)
	err := txs.UpdateStatus(context.Background(), "0xnope",
		repository.StatusPatch{Status: domain.TxConfirmed})
	require.True(t, errors.Is(err, domain.ErrNotFound))
}
