package tx

import (
	"context"
	"errors"
	"log/slog"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/patrickballarano/vencura/service/internal/chain"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
	"github.com/patrickballarano/vencura/service/pkg/notification"
)

// ConfirmationWorker polls pending transactions, calls WaitMined, and writes
// the resulting status (confirmed / failed / dropped) back to the DB.
//
// Mirror-row aware: with v3.2's per-recipient mirror rows, multiple persisted
// rows may share a hash (one for the sender, one for the recipient). The
// worker dedupes pending rows by hash for a single WaitMined call per hash,
// then publishes a per-row notification — sender rows get `tx_terminal`,
// recipient rows (kind=received) get `tx_received` so the bell can render
// distinct text.
//
// One goroutine is sufficient for the demo. A multi-instance deploy would
// add coordination — leader election or per-instance shard.
type ConfirmationWorker struct {
	txs       repository.TxRepo
	wallets   repository.WalletRepo
	users     repository.UserRepo // sender lookup for tx_received payloads
	chain     chain.ChainClient
	notif     notification.Notifier
	log       *slog.Logger
	interval  time.Duration
	dropAfter time.Duration
	now       func() time.Time
}

// NewConfirmationWorker constructs a worker. Notifier may be nil — events are
// dropped silently in that case (handy for the integration test that doesn't
// care about notifications).
func NewConfirmationWorker(
	txs repository.TxRepo,
	wallets repository.WalletRepo,
	users repository.UserRepo,
	ch chain.ChainClient,
	notif notification.Notifier,
	log *slog.Logger,
	interval, dropAfter time.Duration,
) *ConfirmationWorker {
	return &ConfirmationWorker{
		txs: txs, wallets: wallets, users: users,
		chain: ch, notif: notif, log: log,
		interval: interval, dropAfter: dropAfter,
		now: time.Now,
	}
}

// Run blocks until ctx is cancelled, ticking on the configured interval.
func (w *ConfirmationWorker) Run(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			w.log.Info("confirmation worker stopping")
			return
		case <-t.C:
			w.tick(ctx)
		}
	}
}

func (w *ConfirmationWorker) tick(ctx context.Context) {
	pending, err := w.txs.ListPending(ctx)
	if err != nil {
		w.log.Error("list pending", "err", err)
		return
	}
	// Group by hash so each on-chain tx is queried once even with mirrors.
	byHash := make(map[string][]*domain.Tx, len(pending))
	for _, p := range pending {
		byHash[p.Hash] = append(byHash[p.Hash], p)
	}
	for _, rows := range byHash {
		w.advance(ctx, rows)
	}
}

// advance checks one on-chain hash, applies the result to every persisted
// row sharing it, and emits a per-row notification.
func (w *ConfirmationWorker) advance(parent context.Context, rows []*domain.Tx) {
	if len(rows) == 0 {
		return
	}
	hash := rows[0].Hash
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()

	receipt, err := w.chain.WaitMined(ctx, common.HexToHash(hash))
	if err == nil {
		w.applyReceipt(parent, rows, receipt)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		// Use the OLDEST row's age as the drop-after reference — the mirror
		// may have been inserted seconds after the sender row but should
		// drop in lockstep with it.
		var oldest time.Time
		for _, r := range rows {
			if oldest.IsZero() || r.CreatedAt.Before(oldest) {
				oldest = r.CreatedAt
			}
		}
		if w.now().UTC().Sub(oldest) > w.dropAfter {
			msg := "no receipt within timeout"
			if err := w.txs.UpdateStatus(parent, hash, repository.StatusPatch{
				Status: domain.TxDropped,
				Error:  &msg,
			}); err != nil {
				w.log.Error("mark dropped", "hash", hash, "err", err)
				return
			}
			for _, r := range rows {
				w.publishForRow(parent, r, domain.TxDropped, &msg)
			}
		}
		return
	}
	// Hard error from RPC; log and try again next tick.
	w.log.Warn("wait mined error", "hash", hash, "err", err)
}

func (w *ConfirmationWorker) applyReceipt(ctx context.Context, rows []*domain.Tx, r *types.Receipt) {
	now := w.now().UTC()
	patch := repository.StatusPatch{ConfirmedAt: &now}
	if r.BlockNumber != nil {
		bn := r.BlockNumber.Int64()
		patch.BlockNumber = &bn
	}
	gu := int64(r.GasUsed)
	patch.GasUsed = &gu

	// Effective gas price * gas used = fee.
	if r.EffectiveGasPrice != nil && r.GasUsed > 0 {
		fee := new(big.Int).Mul(r.EffectiveGasPrice, new(big.Int).SetUint64(r.GasUsed))
		s := fee.String()
		patch.FeeWei = &s
	}

	var errMsg *string
	if r.Status == types.ReceiptStatusSuccessful {
		patch.Status = domain.TxConfirmed
	} else {
		patch.Status = domain.TxFailed
		msg := "execution reverted"
		patch.Error = &msg
		errMsg = &msg
	}
	if err := w.txs.UpdateStatus(ctx, rows[0].Hash, patch); err != nil {
		w.log.Error("apply receipt", "hash", rows[0].Hash, "err", err)
		return
	}
	for _, t := range rows {
		w.publishForRow(ctx, t, patch.Status, errMsg)
	}
}

// publishForRow emits the right notification kind for the row's perspective:
//
//   - sender rows (kind != received) → tx_terminal: "Your transaction <status>"
//   - recipient rows (kind = received) → tx_received: "Received X from <email>"
//
// Best-effort; logs and continues on failure so one bad lookup never wedges
// the worker.
func (w *ConfirmationWorker) publishForRow(ctx context.Context, t *domain.Tx, status domain.TxStatus, errMsg *string) {
	if w.notif == nil {
		return
	}
	wal, err := w.wallets.FindByID(ctx, t.WalletID)
	if err != nil {
		w.log.Warn("notify lookup wallet", "err", err)
		return
	}
	payload := map[string]any{
		"hash":      t.Hash,
		"wallet_id": t.WalletID,
		"status":    string(status),
		"to":        t.ToAddr,
		"from":      t.FromAddr,
		"amount":    t.Amount,
		"kind":      string(t.Kind),
	}
	if t.TokenAddress != nil {
		payload["token_address"] = *t.TokenAddress
	}
	if errMsg != nil {
		payload["error"] = *errMsg
	}

	kind := domain.NotifTxTerminal
	if t.Kind == domain.TxKindReceived {
		kind = domain.NotifTxReceived
		// Best-effort: enrich payload with sender's email.
		if w.users != nil {
			if senderWal, err := w.wallets.FindByAddress(ctx, t.FromAddr); err == nil {
				if u, err := w.users.FindByID(ctx, senderWal.UserID); err == nil {
					payload["from_email"] = u.Email
				}
			}
		}
	}

	if _, err := w.notif.Publish(ctx, wal.UserID, kind, payload); err != nil {
		w.log.Warn("notify publish", "err", err)
	}
}
