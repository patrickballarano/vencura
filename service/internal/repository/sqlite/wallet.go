package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/service/internal/domain"
)

type WalletRepo struct{ db *sqlx.DB }

func NewWalletRepo(db *sqlx.DB) *WalletRepo { return &WalletRepo{db: db} }

func (r *WalletRepo) Create(ctx context.Context, w *domain.Wallet) error {
	primary := 0
	if w.IsPrimary {
		primary = 1
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO wallets
		 (id, user_id, name, address, encrypted_priv_key, key_nonce, wrapped_dek, dek_nonce, is_primary, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.UserID, w.Name, w.Address,
		w.EncryptedPrivKey, w.KeyNonce, w.WrappedDEK, w.DEKNonce,
		primary, w.CreatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.ErrConflict
		}
		return err
	}
	return nil
}

func (r *WalletRepo) FindByID(ctx context.Context, id string) (*domain.Wallet, error) {
	var w domain.Wallet
	err := r.db.GetContext(ctx, &w,
		`SELECT id, user_id, name, address, encrypted_priv_key, key_nonce, wrapped_dek, dek_nonce, is_primary, created_at
		 FROM wallets WHERE id = ?`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &w, nil
}

func (r *WalletRepo) ListByUser(ctx context.Context, userID string) ([]*domain.Wallet, error) {
	var ws []*domain.Wallet
	err := r.db.SelectContext(ctx, &ws,
		`SELECT id, user_id, name, address, encrypted_priv_key, key_nonce, wrapped_dek, dek_nonce, is_primary, created_at
		 FROM wallets WHERE user_id = ? ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	return ws, nil
}

// FindPrimary returns the user's primary wallet, or ErrNotFound if none.
func (r *WalletRepo) FindPrimary(ctx context.Context, userID string) (*domain.Wallet, error) {
	var w domain.Wallet
	err := r.db.GetContext(ctx, &w,
		`SELECT id, user_id, name, address, encrypted_priv_key, key_nonce, wrapped_dek, dek_nonce, is_primary, created_at
		 FROM wallets WHERE user_id = ? AND is_primary = 1`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &w, nil
}

// SetPrimary atomically clears the existing primary and marks walletID as
// primary. Returns ErrNotFound if walletID doesn't belong to userID.
func (r *WalletRepo) SetPrimary(ctx context.Context, userID, walletID string) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Verify ownership.
	var owner string
	err = tx.GetContext(ctx, &owner, `SELECT user_id FROM wallets WHERE id = ?`, walletID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return err
	}
	if owner != userID {
		return domain.ErrNotFound
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE wallets SET is_primary = 0 WHERE user_id = ? AND is_primary = 1`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE wallets SET is_primary = 1 WHERE id = ?`, walletID); err != nil {
		return err
	}
	return tx.Commit()
}

// CountByUser returns the number of wallets owned by userID.
func (r *WalletRepo) CountByUser(ctx context.Context, userID string) (int, error) {
	var n int
	err := r.db.GetContext(ctx, &n, `SELECT COUNT(*) FROM wallets WHERE user_id = ?`, userID)
	return n, err
}

// FindByAddress returns the wallet at the given on-chain address. Address
// comparison is case-insensitive since wallets store their checksum-cased
// representation but on-chain `to`/`from` fields may have different casing.
func (r *WalletRepo) FindByAddress(ctx context.Context, addr string) (*domain.Wallet, error) {
	var w domain.Wallet
	err := r.db.GetContext(ctx, &w,
		`SELECT id, user_id, name, address, encrypted_priv_key, key_nonce, wrapped_dek, dek_nonce, is_primary, created_at
		 FROM wallets WHERE LOWER(address) = LOWER(?)`, addr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &w, nil
}
