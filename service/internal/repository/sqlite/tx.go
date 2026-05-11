package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

type TxRepo struct{ db *sqlx.DB }

func NewTxRepo(db *sqlx.DB) *TxRepo { return &TxRepo{db: db} }

func (r *TxRepo) Create(ctx context.Context, t *domain.Tx) error {
	if t.Visibility == "" {
		t.Visibility = domain.VisibilityFriends
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO transactions
		 (id, wallet_id, hash, from_addr, to_addr, amount, token_address,
		  kind, status, visibility, block_number, gas_used, fee_wei, error,
		  memo, memo_on_chain,
		  created_at, confirmed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.WalletID, t.Hash, t.FromAddr, t.ToAddr, t.Amount,
		t.TokenAddress, t.Kind, t.Status, t.Visibility,
		t.BlockNumber, t.GasUsed, t.FeeWei, t.Error,
		t.Memo, t.MemoOnChain,
		t.CreatedAt, t.ConfirmedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.ErrConflict
		}
		return err
	}
	return nil
}

func (r *TxRepo) FindByHash(ctx context.Context, hash string) (*domain.Tx, error) {
	var t domain.Tx
	err := r.db.GetContext(ctx, &t,
		`SELECT id, wallet_id, hash, from_addr, to_addr, amount, token_address,
		        kind, status, visibility, block_number, gas_used, fee_wei, error,
		        memo, memo_on_chain,
		        created_at, confirmed_at
		 FROM transactions WHERE hash = ?`, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListByWallet returns transactions for the wallet ordered newest-first.
// beforeID is a cursor: pass the last id from the previous page (or "" for first).
func (r *TxRepo) ListByWallet(ctx context.Context, walletID string, limit int, beforeID string) ([]*domain.Tx, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var ts []*domain.Tx
	if beforeID == "" {
		err := r.db.SelectContext(ctx, &ts,
			`SELECT id, wallet_id, hash, from_addr, to_addr, amount, token_address,
			        kind, status, visibility, block_number, gas_used, fee_wei, error,
			        memo, memo_on_chain,
			        created_at, confirmed_at
			 FROM transactions WHERE wallet_id = ?
			 ORDER BY created_at DESC, id DESC
			 LIMIT ?`, walletID, limit)
		if err != nil {
			return nil, err
		}
		return ts, nil
	}
	err := r.db.SelectContext(ctx, &ts,
		`SELECT id, wallet_id, hash, from_addr, to_addr, amount, token_address,
		        kind, status, visibility, block_number, gas_used, fee_wei, error,
		        memo, memo_on_chain,
		        created_at, confirmed_at
		 FROM transactions
		 WHERE wallet_id = ?
		   AND (created_at, id) < (
		     SELECT created_at, id FROM transactions WHERE id = ?
		   )
		 ORDER BY created_at DESC, id DESC
		 LIMIT ?`, walletID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	return ts, nil
}

func (r *TxRepo) ListPending(ctx context.Context) ([]*domain.Tx, error) {
	var ts []*domain.Tx
	err := r.db.SelectContext(ctx, &ts,
		`SELECT id, wallet_id, hash, from_addr, to_addr, amount, token_address,
		        kind, status, visibility, block_number, gas_used, fee_wei, error,
		        memo, memo_on_chain,
		        created_at, confirmed_at
		 FROM transactions WHERE status = ?
		 ORDER BY created_at ASC`, domain.TxPending)
	if err != nil {
		return nil, err
	}
	return ts, nil
}

func (r *TxRepo) UpdateStatus(ctx context.Context, hash string, p repository.StatusPatch) error {
	sets := []string{"status = ?"}
	args := []any{p.Status}
	if p.BlockNumber != nil {
		sets = append(sets, "block_number = ?")
		args = append(args, *p.BlockNumber)
	}
	if p.GasUsed != nil {
		sets = append(sets, "gas_used = ?")
		args = append(args, *p.GasUsed)
	}
	if p.FeeWei != nil {
		sets = append(sets, "fee_wei = ?")
		args = append(args, *p.FeeWei)
	}
	if p.Error != nil {
		sets = append(sets, "error = ?")
		args = append(args, *p.Error)
	}
	if p.ConfirmedAt != nil {
		sets = append(sets, "confirmed_at = ?")
		args = append(args, *p.ConfirmedAt)
	}
	args = append(args, hash)
	q := fmt.Sprintf("UPDATE transactions SET %s WHERE hash = ?", strings.Join(sets, ", "))
	res, err := r.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// Feed returns confirmed transactions for the cohort (callerID + their friends),
// joined with the actor's email and the recipient's email when the recipient is
// a known cohort member with a wallet. Newest first; cursor is the last id of
// the previous page.
//
// Visibility rules:
//   - callerID's own private SENDER rows are included.
//   - private MIRROR rows (kind=received) are excluded for everyone — the
//     sender's privacy intent applies to the recipient's feed too. The
//     recipient still sees the row in their wallet history, which is their
//     personal ledger and lives outside this query.
//   - public + friends rows are included for the whole cohort.
func (r *TxRepo) Feed(ctx context.Context, callerID string, cohort []string, limit int, cursor string) ([]*repository.FeedRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(cohort) == 0 {
		cohort = []string{callerID}
	}
	cohortInClause, cohortArgs := inClause(cohort)

	// SELECT list and joins are shared between cursor / no-cursor branches.
	baseSelect := `
SELECT
  t.id, t.wallet_id, t.hash, t.from_addr, t.to_addr, t.amount, t.token_address,
  t.kind, t.status, t.visibility, t.block_number, t.gas_used, t.fee_wei, t.error,
  t.memo, t.memo_on_chain,
  t.created_at, t.confirmed_at,
  u.id    AS actor_id,
  u.email AS actor_email,
  w.name  AS wallet_name,
  ru.id    AS recipient_user_id,
  ru.email AS recipient_email
FROM transactions t
JOIN wallets w  ON w.id = t.wallet_id
JOIN users   u  ON u.id = w.user_id
LEFT JOIN wallets rw ON LOWER(rw.address) = LOWER(t.to_addr) AND rw.user_id IN (` + cohortInClause + `)
LEFT JOIN users   ru ON ru.id = rw.user_id
WHERE w.user_id IN (` + cohortInClause + `)
  AND t.status = 'confirmed'
  AND (
        t.visibility != 'private'
     OR (w.user_id = ? AND t.kind != 'received')
  )
`
	args := []any{}
	args = append(args, cohortArgs...) // for the LEFT JOIN cohort
	args = append(args, cohortArgs...) // for the WHERE cohort
	args = append(args, callerID)      // own-private exception

	q := baseSelect
	if cursor != "" {
		q += ` AND (t.created_at, t.id) < (
				SELECT created_at, id FROM transactions WHERE id = ?
			)
`
		args = append(args, cursor)
	}
	q += ` ORDER BY t.created_at DESC, t.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.QueryxContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*repository.FeedRow
	for rows.Next() {
		var r repository.FeedRow
		if err := rows.StructScan(&r); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// inClause returns "?,?,?" for n items and the args slice.
func inClause(ss []string) (string, []any) {
	if len(ss) == 0 {
		return "NULL", nil
	}
	parts := make([]string, len(ss))
	args := make([]any, len(ss))
	for i, s := range ss {
		parts[i] = "?"
		args[i] = s
	}
	return strings.Join(parts, ","), args
}
