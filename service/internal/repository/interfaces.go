// Package repository defines the persistence interfaces consumed by the
// service layer. Implementations live in repository/sqlite.
package repository

import (
	"context"
	"time"

	"github.com/patrickballarano/vencura/service/internal/domain"
)

// UserRepo persists users. Email uniqueness is enforced at the DB level;
// repos return domain.ErrConflict on violation.
type UserRepo interface {
	Create(ctx context.Context, u *domain.User) error
	FindByEmail(ctx context.Context, email string) (*domain.User, error)
	FindByID(ctx context.Context, id string) (*domain.User, error)
}

// WalletRepo persists user wallets, including their encrypted key envelope.
type WalletRepo interface {
	Create(ctx context.Context, w *domain.Wallet) error
	FindByID(ctx context.Context, id string) (*domain.Wallet, error)
	ListByUser(ctx context.Context, userID string) ([]*domain.Wallet, error)
	FindPrimary(ctx context.Context, userID string) (*domain.Wallet, error)
	// SetPrimary atomically clears the existing primary for userID and marks
	// walletID as primary. Returns ErrNotFound if walletID doesn't belong to userID.
	SetPrimary(ctx context.Context, userID, walletID string) error
	// CountByUser returns the number of wallets owned by userID. Used to decide
	// whether a newly created wallet should auto-become primary.
	CountByUser(ctx context.Context, userID string) (int, error)
	// FindByAddress returns the wallet matching the given on-chain address.
	// Comparison is case-insensitive (Ethereum addresses are checksum-cased).
	// Returns ErrNotFound if no wallet matches.
	FindByAddress(ctx context.Context, addr string) (*domain.Wallet, error)
}

// TxRepo persists transactions and their lifecycle status.
type TxRepo interface {
	Create(ctx context.Context, tx *domain.Tx) error
	FindByHash(ctx context.Context, hash string) (*domain.Tx, error)
	ListByWallet(ctx context.Context, walletID string, limit int, beforeID string) ([]*domain.Tx, error)
	ListPending(ctx context.Context) ([]*domain.Tx, error)
	UpdateStatus(ctx context.Context, hash string, patch StatusPatch) error

	// Feed returns confirmed transactions for the cohort (caller + friends),
	// honoring per-tx visibility: callerID always sees their own private txs;
	// other cohort members' private txs are excluded. Newest first; cursor is
	// the last id of the previous page.
	Feed(ctx context.Context, callerID string, cohort []string, limit int, cursor string) ([]*FeedRow, error)
}

// FeedRow is a transaction enriched with actor + recipient context for the feed.
type FeedRow struct {
	domain.Tx
	ActorID         string  `db:"actor_id"`
	ActorEmail      string  `db:"actor_email"`
	WalletName      string  `db:"wallet_name"`
	RecipientUserID *string `db:"recipient_user_id"`
	RecipientEmail  *string `db:"recipient_email"`
}

// StatusPatch is the partial update applied by the confirmation worker.
type StatusPatch struct {
	Status      domain.TxStatus
	BlockNumber *int64
	GasUsed     *int64
	FeeWei      *string
	Error       *string
	ConfirmedAt *time.Time
}

// FriendshipRepo persists pair-keyed friendship rows.
type FriendshipRepo interface {
	// Upsert inserts or updates the canonical row for the pair. Caller passes
	// a *domain.Friendship with UserA < UserB already canonicalized. UpdatedAt
	// is overwritten to "now" by the impl.
	Upsert(ctx context.Context, f *domain.Friendship) error
	// Get returns the row for the canonical pair, or ErrNotFound.
	Get(ctx context.Context, userA, userB string) (*domain.Friendship, error)
	// Delete removes the row for the canonical pair. No-op if missing.
	Delete(ctx context.Context, userA, userB string) error
	// ListByUser returns all rows where userID is a member, optionally filtered
	// by status. status="" returns all.
	ListByUser(ctx context.Context, userID string, status domain.FriendshipStatus) ([]*domain.Friendship, error)
}

// NotificationRepo persists user notifications.
type NotificationRepo interface {
	Create(ctx context.Context, n *domain.Notification) error
	List(ctx context.Context, userID string, limit int, cursor string, unreadOnly bool) ([]*domain.Notification, error)
	UnreadCount(ctx context.Context, userID string) (int, error)
	MarkRead(ctx context.Context, userID, id string) error
	MarkAllRead(ctx context.Context, userID string) error
	FindByID(ctx context.Context, id string) (*domain.Notification, error)
}
