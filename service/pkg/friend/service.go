// Package friend implements friend requests and friendships.
//
// Identity model: a friendship is a single canonical row keyed by
// (user_a, user_b) with user_a < user_b. Endpoints take the *other* user's
// id; the service canonicalizes internally before talking to the repo.
//
// Request flow:
//   1. Caller submits an email.
//   2. Lookup target user (ErrNoSuchUser if not registered).
//   3. Inspect existing canonical row:
//      - none                          → insert pending; notify recipient.
//      - already accepted              → ErrAlreadyFriends.
//      - pending, caller is initiator  → ErrConflict (already requested).
//      - pending, *other* is initiator → mutual intent → auto-accept;
//                                         notify the original initiator.
//      - declined                      → re-request; notify recipient.
package friend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
	"github.com/patrickballarano/vencura/service/pkg/notification"
)

// Friend is the public projection returned to the SPA.
type Friend struct {
	UserID         string     `json:"user_id"`
	Email          string     `json:"email"`
	PrimaryAddress *string    `json:"primary_address,omitempty"`
	Since          time.Time  `json:"since"`
}

// Request is the public projection of a pending request (incoming or outgoing).
type Request struct {
	OtherUserID string    `json:"other_user_id"`
	Email       string    `json:"email"`
	CreatedAt   time.Time `json:"created_at"`
}

type Service struct {
	users   repository.UserRepo
	wallets repository.WalletRepo
	friends repository.FriendshipRepo
	notif   notification.Notifier
	now     func() time.Time
}

func New(
	users repository.UserRepo,
	wallets repository.WalletRepo,
	friends repository.FriendshipRepo,
	notif notification.Notifier,
) *Service {
	return &Service{users: users, wallets: wallets, friends: friends, notif: notif, now: time.Now}
}

// Request handles the "send friend request by email" flow. See package doc
// for the case matrix. Returns the resulting Friendship row; caller inspects
// .Status to decide between 201 (pending) and 200 (auto-accepted).
func (s *Service) Request(ctx context.Context, fromUserID, toEmail string) (*domain.Friendship, error) {
	toEmail = strings.ToLower(strings.TrimSpace(toEmail))
	if toEmail == "" {
		return nil, fmt.Errorf("%w: email required", domain.ErrInvalid)
	}

	target, err := s.users.FindByEmail(ctx, toEmail)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrNoSuchUser
	}
	if err != nil {
		return nil, err
	}
	if target.ID == fromUserID {
		return nil, domain.ErrSelfFriend
	}

	lo, hi := domain.CanonicalPair(fromUserID, target.ID)
	existing, err := s.friends.Get(ctx, lo, hi)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}

	switch {
	case existing == nil:
		// Fresh row.
		f := &domain.Friendship{
			UserA: lo, UserB: hi,
			Status: domain.FriendshipPending, Initiator: fromUserID,
		}
		if err := s.friends.Upsert(ctx, f); err != nil {
			return nil, err
		}
		s.notifyRequestReceived(ctx, target.ID, fromUserID)
		return f, nil

	case existing.Status == domain.FriendshipAccepted:
		return nil, domain.ErrAlreadyFriends

	case existing.Status == domain.FriendshipPending && existing.Initiator == fromUserID:
		return nil, domain.ErrConflict

	case existing.Status == domain.FriendshipPending && existing.Initiator != fromUserID:
		// Mutual pending → auto-accept.
		existing.Status = domain.FriendshipAccepted
		if err := s.friends.Upsert(ctx, existing); err != nil {
			return nil, err
		}
		// Both sides care: notify the *other* (the original initiator).
		s.notifyRequestAccepted(ctx, target.ID, fromUserID)
		return existing, nil

	case existing.Status == domain.FriendshipDeclined:
		// Re-request after a decline. Reset initiator and status; bump updated_at.
		existing.Status = domain.FriendshipPending
		existing.Initiator = fromUserID
		if err := s.friends.Upsert(ctx, existing); err != nil {
			return nil, err
		}
		s.notifyRequestReceived(ctx, target.ID, fromUserID)
		return existing, nil
	}

	return nil, fmt.Errorf("unexpected friendship state: %s", existing.Status)
}

// Accept turns a pending request into an accepted friendship. callerID must
// be the *recipient* of the original request, not the initiator.
func (s *Service) Accept(ctx context.Context, callerID, otherUserID string) (*domain.Friendship, error) {
	f, err := s.loadPending(ctx, callerID, otherUserID)
	if err != nil {
		return nil, err
	}
	if f.Initiator == callerID {
		return nil, fmt.Errorf("%w: cannot accept your own request", domain.ErrInvalid)
	}
	f.Status = domain.FriendshipAccepted
	if err := s.friends.Upsert(ctx, f); err != nil {
		return nil, err
	}
	s.notifyRequestAccepted(ctx, f.Initiator, callerID)
	return f, nil
}

// Decline marks a pending request as declined. callerID must be the recipient.
func (s *Service) Decline(ctx context.Context, callerID, otherUserID string) error {
	f, err := s.loadPending(ctx, callerID, otherUserID)
	if err != nil {
		return err
	}
	if f.Initiator == callerID {
		return fmt.Errorf("%w: cannot decline your own request", domain.ErrInvalid)
	}
	f.Status = domain.FriendshipDeclined
	return s.friends.Upsert(ctx, f)
}

// Cancel removes a pending outgoing request. callerID must be the initiator.
func (s *Service) Cancel(ctx context.Context, callerID, otherUserID string) error {
	f, err := s.loadPending(ctx, callerID, otherUserID)
	if err != nil {
		return err
	}
	if f.Initiator != callerID {
		return fmt.Errorf("%w: not your request to cancel", domain.ErrForbidden)
	}
	return s.friends.Delete(ctx, f.UserA, f.UserB)
}

// Unfriend removes an accepted friendship. Either party can call.
func (s *Service) Unfriend(ctx context.Context, callerID, otherUserID string) error {
	lo, hi := domain.CanonicalPair(callerID, otherUserID)
	f, err := s.friends.Get(ctx, lo, hi)
	if err != nil {
		return err // ErrNotFound bubbles up
	}
	if f.Status != domain.FriendshipAccepted {
		return domain.ErrNotFound
	}
	if callerID != f.UserA && callerID != f.UserB {
		return domain.ErrNotFound
	}
	return s.friends.Delete(ctx, lo, hi)
}

// ListFriendIDs returns the user IDs of all accepted friends. Used by the
// feed service to build its cohort.
func (s *Service) ListFriendIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.friends.ListByUser(ctx, userID, domain.FriendshipAccepted)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, f := range rows {
		ids = append(ids, f.Other(userID))
	}
	return ids, nil
}

// AreFriends reports whether a and b are accepted friends.
func (s *Service) AreFriends(ctx context.Context, a, b string) (bool, error) {
	if a == b {
		return false, nil
	}
	lo, hi := domain.CanonicalPair(a, b)
	f, err := s.friends.Get(ctx, lo, hi)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return f.Status == domain.FriendshipAccepted, nil
}

// FindByEmail returns the user with the given email, or ErrNoSuchUser if none.
// Excludes the caller (you don't search for yourself).
func (s *Service) FindByEmail(ctx context.Context, callerID, email string) (*domain.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, fmt.Errorf("%w: email required", domain.ErrInvalid)
	}
	u, err := s.users.FindByEmail(ctx, email)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrNoSuchUser
	}
	if err != nil {
		return nil, err
	}
	if u.ID == callerID {
		return nil, domain.ErrNoSuchUser
	}
	return u, nil
}

// ListFriends returns the user's accepted friends, enriched with email and
// (when present) primary wallet address.
func (s *Service) ListFriends(ctx context.Context, userID string) ([]Friend, error) {
	rows, err := s.friends.ListByUser(ctx, userID, domain.FriendshipAccepted)
	if err != nil {
		return nil, err
	}
	out := make([]Friend, 0, len(rows))
	for _, f := range rows {
		other := f.Other(userID)
		u, err := s.users.FindByID(ctx, other)
		if err != nil {
			continue // user deleted; skip
		}
		view := Friend{UserID: u.ID, Email: u.Email, Since: f.UpdatedAt}
		if pw, err := s.wallets.FindPrimary(ctx, other); err == nil {
			addr := pw.Address
			view.PrimaryAddress = &addr
		}
		out = append(out, view)
	}
	return out, nil
}

// ListIncoming returns pending requests where the caller is the *recipient*.
func (s *Service) ListIncoming(ctx context.Context, userID string) ([]Request, error) {
	return s.listPending(ctx, userID, false)
}

// ListOutgoing returns pending requests where the caller is the *initiator*.
func (s *Service) ListOutgoing(ctx context.Context, userID string) ([]Request, error) {
	return s.listPending(ctx, userID, true)
}

func (s *Service) listPending(ctx context.Context, userID string, initiated bool) ([]Request, error) {
	rows, err := s.friends.ListByUser(ctx, userID, domain.FriendshipPending)
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, f := range rows {
		if initiated && f.Initiator != userID {
			continue
		}
		if !initiated && f.Initiator == userID {
			continue
		}
		other := f.Other(userID)
		u, err := s.users.FindByID(ctx, other)
		if err != nil {
			continue
		}
		out = append(out, Request{
			OtherUserID: u.ID, Email: u.Email, CreatedAt: f.CreatedAt,
		})
	}
	return out, nil
}

// loadPending loads the canonical row and asserts pending state. Returns
// ErrNotFound for any state that isn't pending (so callers can't probe).
func (s *Service) loadPending(ctx context.Context, callerID, otherUserID string) (*domain.Friendship, error) {
	if callerID == otherUserID {
		return nil, domain.ErrNotFound
	}
	lo, hi := domain.CanonicalPair(callerID, otherUserID)
	f, err := s.friends.Get(ctx, lo, hi)
	if err != nil {
		return nil, err
	}
	if f.Status != domain.FriendshipPending {
		return nil, domain.ErrNotFound
	}
	if callerID != f.UserA && callerID != f.UserB {
		return nil, domain.ErrNotFound
	}
	return f, nil
}

// notify helpers — best-effort; log-and-ignore in real impl if it fails.

func (s *Service) notifyRequestReceived(ctx context.Context, recipientID, fromID string) {
	if s.notif == nil {
		return
	}
	from, _ := s.users.FindByID(ctx, fromID)
	payload := map[string]string{"from_user_id": fromID}
	if from != nil {
		payload["from_email"] = from.Email
	}
	_, _ = s.notif.Publish(ctx, recipientID, domain.NotifFriendRequestReceived, payload)
}

func (s *Service) notifyRequestAccepted(ctx context.Context, initiatorID, accepterID string) {
	if s.notif == nil {
		return
	}
	acc, _ := s.users.FindByID(ctx, accepterID)
	payload := map[string]string{"by_user_id": accepterID}
	if acc != nil {
		payload["by_email"] = acc.Email
	}
	_, _ = s.notif.Publish(ctx, initiatorID, domain.NotifFriendRequestAccepted, payload)
}
