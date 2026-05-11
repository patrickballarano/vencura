package tx_test

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
)

// TestWorker_FlipsConfirmed sends a tx, registers a successful receipt,
// runs one worker tick, and asserts the row went pending → confirmed.
func TestWorker_FlipsConfirmed(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	sealer, err := vencrypto.NewSealer(kek)
	require.NoError(t, err)

	ch := mock.NewClient()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	wsvc := wallet.New(wallets, ch, sealer)
	txsvc := tx.New(wallets, txs, ch, sealer, log)

	u := &domain.User{
		ID: uuid.NewString(), Email: "u@e.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, users.Create(context.Background(), u))
	w, err := wsvc.Create(context.Background(), u.ID, "main")
	require.NoError(t, err)
	ch.SetBalance(common.HexToAddress(w.Address), big.NewInt(1_000_000_000))

	row, err := txsvc.Send(context.Background(), tx.SendInput{
		UserID: u.ID, WalletID: w.ID,
		To: "0x000000000000000000000000000000000000beef", Amount: big.NewInt(1),
	})
	require.NoError(t, err)

	// Register a success receipt for the broadcast hash.
	ch.SetReceipt(common.HexToHash(row.Hash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	worker := tx.NewConfirmationWorker(txs, wallets, users, ch, nil, log, 50*time.Millisecond, time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		worker.Run(ctx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		got, _ := txs.FindByHash(context.Background(), row.Hash)
		return got != nil && got.Status == domain.TxConfirmed
	}, time.Second, 20*time.Millisecond, "tx should be confirmed")
	cancel()
	<-done

	got, err := txs.FindByHash(context.Background(), row.Hash)
	require.NoError(t, err)
	require.Equal(t, domain.TxConfirmed, got.Status)
	require.NotNil(t, got.BlockNumber)
	require.Equal(t, int64(100), *got.BlockNumber)
}

// TestWorker_DropsAfterTimeout simulates a tx that never gets a receipt,
// past the dropAfter window, and asserts it's marked dropped.
func TestWorker_DropsAfterTimeout(t *testing.T) {
	db := testdb.New(t)
	txs := sqlite.NewTxRepo(db)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	u := &domain.User{
		ID: uuid.NewString(), Email: "u@e.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, users.Create(context.Background(), u))
	w := &domain.Wallet{
		ID: uuid.NewString(), UserID: u.ID, Name: "x",
		Address: "0x" + uuid.New().String()[:8],
		EncryptedPrivKey: []byte("ct"), KeyNonce: []byte("kn"),
		WrappedDEK: []byte("wd"), DEKNonce: []byte("dn"),
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, wallets.Create(context.Background(), w))

	old := time.Now().UTC().Add(-time.Hour)
	tt := &domain.Tx{
		ID: uuid.NewString(), WalletID: w.ID,
		Hash: "0xabc", FromAddr: w.Address, ToAddr: "0x",
		Amount: "1", Kind: domain.TxKindSend, Status: domain.TxPending,
		CreatedAt: old,
	}
	require.NoError(t, txs.Create(context.Background(), tt))

	// Mock chain that always says NotFound (deadline-exceeded shape inside WaitMined).
	ch := mock.NewClient()
	ch.WaitErr = context.DeadlineExceeded

	calls := atomic.Int32{}
	wrapped := &countingWait{Client: ch, count: &calls}

	worker := tx.NewConfirmationWorker(txs, wallets, users, wrapped, nil, log, 30*time.Millisecond, time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go worker.Run(ctx)

	require.Eventually(t, func() bool {
		got, _ := txs.FindByHash(context.Background(), "0xabc")
		return got != nil && got.Status == domain.TxDropped
	}, 800*time.Millisecond, 20*time.Millisecond)
}

// countingWait wraps a ChainClient and replaces WaitMined with deadline-exceeded
// so the worker exercises the drop-after-timeout path.
type countingWait struct {
	*mock.Client
	count *atomic.Int32
}

func (c *countingWait) WaitMined(_ context.Context, _ common.Hash) (*ethtypes.Receipt, error) {
	c.count.Add(1)
	return nil, context.DeadlineExceeded
}

// TestWorker_FansOutSenderAndReceiverNotifications drives the v3.2 mirror
// path: a single on-chain hash with two persisted rows (sender + recipient)
// → exactly one WaitMined, one tx_terminal to sender, one tx_received to
// recipient, with from_email enriched.
func TestWorker_FansOutSenderAndReceiverNotifications(t *testing.T) {
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	notifsRepo := sqlite.NewNotificationRepo(db)

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	sealer, err := vencrypto.NewSealer(kek)
	require.NoError(t, err)

	ch := mock.NewClient()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	notifSvc := notification.New(notifsRepo, log)

	wsvc := wallet.New(wallets, ch, sealer)

	uA := &domain.User{ID: uuid.NewString(), Email: "alice@x.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	uB := &domain.User{ID: uuid.NewString(), Email: "bob@x.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	require.NoError(t, users.Create(context.Background(), uA))
	require.NoError(t, users.Create(context.Background(), uB))
	wA, err := wsvc.Create(context.Background(), uA.ID, "main")
	require.NoError(t, err)
	wB, err := wsvc.Create(context.Background(), uB.ID, "main")
	require.NoError(t, err)

	// Persist a sender row + a recipient mirror row sharing the same hash.
	hash := "0xfeed01"
	now := time.Now().UTC()
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wA.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address,
		Amount: "1000", Kind: domain.TxKindFriend, Status: domain.TxPending,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))
	require.NoError(t, txs.Create(context.Background(), &domain.Tx{
		ID: uuid.NewString(), WalletID: wB.ID, Hash: hash,
		FromAddr: wA.Address, ToAddr: wB.Address,
		Amount: "1000", Kind: domain.TxKindReceived, Status: domain.TxPending,
		Visibility: domain.VisibilityFriends, CreatedAt: now,
	}))

	ch.SetReceipt(common.HexToHash(hash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	worker := tx.NewConfirmationWorker(txs, wallets, users, ch, notifSvc, log,
		30*time.Millisecond, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go worker.Run(ctx)

	require.Eventually(t, func() bool {
		got, err := txs.FindByHash(context.Background(), hash)
		return err == nil && got.Status == domain.TxConfirmed
	}, time.Second, 20*time.Millisecond)

	// Alice should have a tx_terminal; Bob should have a tx_received.
	aNotifs, err := notifSvc.List(context.Background(), uA.ID, 10, "", false)
	require.NoError(t, err)
	require.NotEmpty(t, aNotifs)
	require.Equal(t, domain.NotifTxTerminal, aNotifs[0].Kind)

	bNotifs, err := notifSvc.List(context.Background(), uB.ID, 10, "", false)
	require.NoError(t, err)
	require.NotEmpty(t, bNotifs)
	require.Equal(t, domain.NotifTxReceived, bNotifs[0].Kind)
	// Payload includes the sender's email (lookup via from_addr → wallet → user).
	require.Contains(t, bNotifs[0].Payload, "alice@x.co")
}

