// Package notification persists and fans out user-facing events.
//
// Architecture: every Publish call writes a row to NotificationRepo (the
// authoritative store) and then fans the event out to any in-process
// subscribers for that user. Subscribers come and go (one per active SSE
// connection); a slow or absent subscriber never blocks Publish — events
// for offline users sit in the DB and get pulled by the next /notifications
// request.
//
// Single-instance only. Multi-replica deploys would need Redis pub/sub or
// NATS to fan events across nodes; this is documented in the README v2.
package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

// Notifier is the small surface other services depend on. Letting them depend
// on this (rather than *Service) keeps tests trivial — a fake Notifier with a
// counter is ~10 lines.
type Notifier interface {
	Publish(ctx context.Context, userID string, kind domain.NotificationKind, payload any) (*domain.Notification, error)
}

type Service struct {
	repo repository.NotificationRepo
	log  *slog.Logger

	mu   sync.Mutex
	subs map[string][]chan *domain.Notification // userID → list of active channels
}

func New(repo repository.NotificationRepo, log *slog.Logger) *Service {
	return &Service{
		repo: repo,
		log:  log,
		subs: map[string][]chan *domain.Notification{},
	}
}

// Publish persists a notification, then fans out to any active subscribers
// for the user. Returns the persisted row.
func (s *Service) Publish(ctx context.Context, userID string, kind domain.NotificationKind, payload any) (*domain.Notification, error) {
	bytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	n := &domain.Notification{
		ID:        uuid.NewString(),
		UserID:    userID,
		Kind:      kind,
		Payload:   string(bytes),
		CreatedAt: time.Now().UTC(),
	}
	if err := s.repo.Create(ctx, n); err != nil {
		return nil, fmt.Errorf("persist: %w", err)
	}
	s.fanOut(userID, n)
	return n, nil
}

// fanOut sends to every active subscriber, dropping if a buffer is full so
// publish never blocks.
func (s *Service) fanOut(userID string, n *domain.Notification) {
	s.mu.Lock()
	subs := append([]chan *domain.Notification(nil), s.subs[userID]...)
	s.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- n:
		default:
			// Subscriber's buffer is full. They'll see the row on the next
			// /notifications poll. Log at debug since this can be noisy.
			s.log.Debug("notification dropped (buffer full)", "user_id", userID, "kind", n.Kind)
		}
	}
}

// Subscribe returns a channel that receives notifications for userID until
// ctx is cancelled. The channel is buffered; bursty publishes during a slow
// consumer drop into oblivion (the consumer will refetch on reconnect).
func (s *Service) Subscribe(ctx context.Context, userID string) <-chan *domain.Notification {
	ch := make(chan *domain.Notification, 32)
	s.mu.Lock()
	s.subs[userID] = append(s.subs[userID], ch)
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		s.unsubscribe(userID, ch)
		close(ch)
	}()
	return ch
}

func (s *Service) unsubscribe(userID string, target chan *domain.Notification) {
	s.mu.Lock()
	defer s.mu.Unlock()
	subs := s.subs[userID]
	for i, ch := range subs {
		if ch == target {
			s.subs[userID] = append(subs[:i], subs[i+1:]...)
			break
		}
	}
	if len(s.subs[userID]) == 0 {
		delete(s.subs, userID)
	}
}

// List returns persisted notifications for the user, newest first.
func (s *Service) List(ctx context.Context, userID string, limit int, cursor string, unreadOnly bool) ([]*domain.Notification, error) {
	return s.repo.List(ctx, userID, limit, cursor, unreadOnly)
}

// UnreadCount returns the number of unread notifications for the user.
func (s *Service) UnreadCount(ctx context.Context, userID string) (int, error) {
	return s.repo.UnreadCount(ctx, userID)
}

// MarkRead marks one notification read; ErrNotFound if it doesn't belong to userID.
func (s *Service) MarkRead(ctx context.Context, userID, id string) error {
	return s.repo.MarkRead(ctx, userID, id)
}

// MarkAllRead marks all of the user's unread notifications as read.
func (s *Service) MarkAllRead(ctx context.Context, userID string) error {
	return s.repo.MarkAllRead(ctx, userID)
}

// SubCount returns the number of active subscribers for a user. Useful in
// tests; not used by production code.
func (s *Service) SubCount(userID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs[userID])
}

// Compile-time check.
var _ Notifier = (*Service)(nil)
