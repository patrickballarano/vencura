// Package feed assembles the user's home page: an aggregate, confirmed-only
// stream of transactions belonging to the user or any of their accepted
// friends. Per-tx visibility filters non-self private rows out.
package feed

import (
	"context"
	"time"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

// Item is the public projection of a feed entry.
type Item struct {
	ID              string              `json:"id"`
	Hash            string              `json:"hash"`
	WalletID        string              `json:"wallet_id"`
	WalletName      string              `json:"wallet_name"`
	ActorID         string              `json:"actor_id"`
	ActorEmail      string              `json:"actor_email"`
	From            string              `json:"from"`
	To              string              `json:"to"`
	RecipientUserID *string             `json:"recipient_user_id,omitempty"`
	RecipientEmail  *string             `json:"recipient_email,omitempty"`
	Amount          string              `json:"amount"`
	TokenAddress    *string             `json:"token_address,omitempty"`
	Kind            domain.TxKind       `json:"kind"`
	Status          domain.TxStatus     `json:"status"`
	Visibility      domain.TxVisibility `json:"visibility"`
	BlockNumber     *int64              `json:"block_number,omitempty"`
	Memo            *string             `json:"memo,omitempty"`
	MemoOnChain     bool                `json:"memo_on_chain"`
	CreatedAt       time.Time           `json:"created_at"`
	ConfirmedAt     *time.Time          `json:"confirmed_at,omitempty"`
}

// Page is the paginated response body.
type Page struct {
	Items      []Item `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// FriendCohort is the surface needed to build the cohort. *friend.Service
// satisfies it via a small adapter (so feed doesn't import friend directly).
type FriendCohort interface {
	ListFriendIDs(ctx context.Context, userID string) ([]string, error)
}

type Service struct {
	txs     repository.TxRepo
	friends FriendCohort
}

func New(txs repository.TxRepo, friends FriendCohort) *Service {
	return &Service{txs: txs, friends: friends}
}

// Get returns the user's feed. cohort = self + accepted friends.
func (s *Service) Get(ctx context.Context, userID string, limit int, cursor string) (*Page, error) {
	friendIDs, err := s.friends.ListFriendIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	cohort := append([]string{userID}, friendIDs...)

	rows, err := s.txs.Feed(ctx, userID, cohort, limit, cursor)
	if err != nil {
		return nil, err
	}

	// Dedupe by hash. With v3.2's mirror rows, a single on-chain tx between
	// two cohort members produces two rows (sender + recipient). The feed
	// should show one entry per tx, preferring the sender's perspective so
	// the rendering ("actor sent X to recipient") is consistent. If only the
	// recipient row is in cohort (e.g., stranger → me), we keep that row.
	picks := make(map[string]int, len(rows)) // hash → index in items
	items := make([]Item, 0, len(rows))
	for _, r := range rows {
		// Privacy: a wallet's human-readable name (e.g. "savings") is the
		// owner's internal naming choice and shouldn't leak across users.
		// Surface it only when the viewer IS the actor.
		walletName := ""
		if r.ActorID == userID {
			walletName = r.WalletName
		}
		next := Item{
			ID:              r.Tx.ID,
			Hash:            r.Tx.Hash,
			WalletID:        r.Tx.WalletID,
			WalletName:      walletName,
			ActorID:         r.ActorID,
			ActorEmail:      r.ActorEmail,
			From:            r.Tx.FromAddr,
			To:              r.Tx.ToAddr,
			RecipientUserID: r.RecipientUserID,
			RecipientEmail:  r.RecipientEmail,
			Amount:          r.Tx.Amount,
			TokenAddress:    r.Tx.TokenAddress,
			Kind:            r.Tx.Kind,
			Status:          r.Tx.Status,
			Visibility:      r.Tx.Visibility,
			BlockNumber:     r.Tx.BlockNumber,
			Memo:            r.Tx.Memo,
			MemoOnChain:     r.Tx.MemoOnChain,
			CreatedAt:       r.Tx.CreatedAt,
			ConfirmedAt:     r.Tx.ConfirmedAt,
		}
		if existingIdx, dup := picks[next.Hash]; dup {
			// Prefer non-received (the sender's perspective) when available.
			if items[existingIdx].Kind == domain.TxKindReceived && next.Kind != domain.TxKindReceived {
				items[existingIdx] = next
			}
			continue
		}
		picks[next.Hash] = len(items)
		items = append(items, next)
	}

	page := &Page{Items: items}
	if limit > 0 && len(items) == limit {
		page.NextCursor = items[len(items)-1].ID
	}
	return page, nil
}
