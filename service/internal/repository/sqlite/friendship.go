package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/service/internal/domain"
)

type FriendshipRepo struct{ db *sqlx.DB }

func NewFriendshipRepo(db *sqlx.DB) *FriendshipRepo { return &FriendshipRepo{db: db} }

// Upsert inserts or updates the canonical row. Caller must canonicalize
// (UserA < UserB) via domain.CanonicalPair before calling. UpdatedAt is set
// to "now" on every call; CreatedAt is preserved on update.
func (r *FriendshipRepo) Upsert(ctx context.Context, f *domain.Friendship) error {
	now := time.Now().UTC()
	f.UpdatedAt = now
	if f.CreatedAt.IsZero() {
		f.CreatedAt = now
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO friendships (user_a, user_b, status, initiator, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_a, user_b) DO UPDATE SET
		   status     = excluded.status,
		   initiator  = excluded.initiator,
		   updated_at = excluded.updated_at`,
		f.UserA, f.UserB, f.Status, f.Initiator, f.CreatedAt, f.UpdatedAt,
	)
	return err
}

func (r *FriendshipRepo) Get(ctx context.Context, userA, userB string) (*domain.Friendship, error) {
	var f domain.Friendship
	err := r.db.GetContext(ctx, &f,
		`SELECT user_a, user_b, status, initiator, created_at, updated_at
		 FROM friendships WHERE user_a = ? AND user_b = ?`, userA, userB)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (r *FriendshipRepo) Delete(ctx context.Context, userA, userB string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM friendships WHERE user_a = ? AND user_b = ?`, userA, userB)
	return err
}

// ListByUser returns rows where userID is a member, optionally filtered by
// status. status="" returns all.
func (r *FriendshipRepo) ListByUser(ctx context.Context, userID string, status domain.FriendshipStatus) ([]*domain.Friendship, error) {
	var fs []*domain.Friendship
	if status == "" {
		err := r.db.SelectContext(ctx, &fs,
			`SELECT user_a, user_b, status, initiator, created_at, updated_at
			 FROM friendships WHERE user_a = ? OR user_b = ?
			 ORDER BY updated_at DESC`, userID, userID)
		return fs, err
	}
	err := r.db.SelectContext(ctx, &fs,
		`SELECT user_a, user_b, status, initiator, created_at, updated_at
		 FROM friendships
		 WHERE (user_a = ? OR user_b = ?) AND status = ?
		 ORDER BY updated_at DESC`, userID, userID, status)
	return fs, err
}

