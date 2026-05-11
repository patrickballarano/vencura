package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/service/internal/domain"
)

type NotificationRepo struct{ db *sqlx.DB }

func NewNotificationRepo(db *sqlx.DB) *NotificationRepo { return &NotificationRepo{db: db} }

func (r *NotificationRepo) Create(ctx context.Context, n *domain.Notification) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO notifications (id, user_id, kind, payload, read_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		n.ID, n.UserID, n.Kind, n.Payload, n.ReadAt, n.CreatedAt,
	)
	return err
}

func (r *NotificationRepo) FindByID(ctx context.Context, id string) (*domain.Notification, error) {
	var n domain.Notification
	err := r.db.GetContext(ctx, &n,
		`SELECT id, user_id, kind, payload, read_at, created_at
		 FROM notifications WHERE id = ?`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (r *NotificationRepo) List(ctx context.Context, userID string, limit int, cursor string, unreadOnly bool) ([]*domain.Notification, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, user_id, kind, payload, read_at, created_at
	      FROM notifications WHERE user_id = ?`
	args := []any{userID}
	if unreadOnly {
		q += ` AND read_at IS NULL`
	}
	if cursor != "" {
		q += ` AND (created_at, id) < (SELECT created_at, id FROM notifications WHERE id = ?)`
		args = append(args, cursor)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	var ns []*domain.Notification
	if err := r.db.SelectContext(ctx, &ns, q, args...); err != nil {
		return nil, err
	}
	return ns, nil
}

func (r *NotificationRepo) UnreadCount(ctx context.Context, userID string) (int, error) {
	var n int
	err := r.db.GetContext(ctx, &n,
		`SELECT COUNT(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID)
	return n, err
}

func (r *NotificationRepo) MarkRead(ctx context.Context, userID, id string) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE notifications SET read_at = ?
		 WHERE id = ? AND user_id = ? AND read_at IS NULL`,
		now, id, userID,
	)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		// Either already read, doesn't exist, or wrong owner. Verify which to
		// pick the right error.
		var owner string
		err := r.db.GetContext(ctx, &owner, `SELECT user_id FROM notifications WHERE id = ?`, id)
		if errors.Is(err, sql.ErrNoRows) || owner != userID {
			return domain.ErrNotFound
		}
		// Already read — silent success.
	}
	return nil
}

func (r *NotificationRepo) MarkAllRead(ctx context.Context, userID string) error {
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx,
		`UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`,
		now, userID,
	)
	return err
}
