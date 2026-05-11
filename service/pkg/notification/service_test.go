package notification_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/notification"
)

func newSvc(t *testing.T) (*notification.Service, *sqlite.UserRepo) {
	t.Helper()
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	repo := sqlite.NewNotificationRepo(db)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return notification.New(repo, log), users
}

func mkU(t *testing.T, users *sqlite.UserRepo, email string) *domain.User {
	t.Helper()
	u := &domain.User{
		ID: uuid.NewString(), Email: email, PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, users.Create(context.Background(), u))
	return u
}

func TestPublish_PersistsAndFansOut(t *testing.T) {
	svc, users := newSvc(t)
	u := mkU(t, users, "a@x.co")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := svc.Subscribe(ctx, u.ID)

	n, err := svc.Publish(context.Background(), u.ID, domain.NotifTxTerminal,
		map[string]string{"hash": "0xabc"})
	require.NoError(t, err)
	require.NotEmpty(t, n.ID)

	select {
	case got := <-ch:
		require.Equal(t, n.ID, got.ID)
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive notification")
	}

	// Persisted as well.
	list, err := svc.List(context.Background(), u.ID, 50, "", false)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, n.ID, list[0].ID)
}

func TestSubscribe_UnsubscribeOnContextCancel(t *testing.T) {
	svc, users := newSvc(t)
	u := mkU(t, users, "a@x.co")
	ctx, cancel := context.WithCancel(context.Background())
	ch := svc.Subscribe(ctx, u.ID)
	require.Equal(t, 1, svc.SubCount(u.ID))

	cancel()
	// Wait for the channel close goroutine.
	select {
	case _, ok := <-ch:
		require.False(t, ok, "channel should be closed")
	case <-time.After(time.Second):
		t.Fatal("channel not closed within timeout")
	}
	require.Eventually(t, func() bool { return svc.SubCount(u.ID) == 0 },
		time.Second, 10*time.Millisecond)
}

func TestPublish_ConcurrentSubscribersAllReceive(t *testing.T) {
	svc, users := newSvc(t)
	u := mkU(t, users, "a@x.co")

	const subscribers = 5
	const publishes = 10

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var counts [subscribers]atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < subscribers; i++ {
		i := i
		ch := svc.Subscribe(ctx, u.ID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range ch {
				_ = n
				counts[i].Add(1)
				if counts[i].Load() == publishes {
					return
				}
			}
		}()
	}

	for i := 0; i < publishes; i++ {
		_, err := svc.Publish(context.Background(), u.ID, domain.NotifTxTerminal, map[string]int{"i": i})
		require.NoError(t, err)
	}

	require.Eventually(t, func() bool {
		for i := 0; i < subscribers; i++ {
			if counts[i].Load() != publishes {
				return false
			}
		}
		return true
	}, 2*time.Second, 10*time.Millisecond)

	cancel()
	wg.Wait()
}

func TestPublish_DoesNotBlockOnSlowSubscriber(t *testing.T) {
	svc, users := newSvc(t)
	u := mkU(t, users, "a@x.co")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Subscribe but never read.
	_ = svc.Subscribe(ctx, u.ID)

	// Publish far more events than the buffer (32). Should not block.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			_, err := svc.Publish(context.Background(), u.ID, domain.NotifTxTerminal, i)
			require.NoError(t, err)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked by slow subscriber")
	}
}

func TestList_UnreadOnlyFilter(t *testing.T) {
	svc, users := newSvc(t)
	u := mkU(t, users, "a@x.co")

	a, _ := svc.Publish(context.Background(), u.ID, domain.NotifTxTerminal, "1")
	b, _ := svc.Publish(context.Background(), u.ID, domain.NotifTxTerminal, "2")

	require.NoError(t, svc.MarkRead(context.Background(), u.ID, a.ID))
	unread, err := svc.List(context.Background(), u.ID, 50, "", true)
	require.NoError(t, err)
	require.Len(t, unread, 1)
	require.Equal(t, b.ID, unread[0].ID)

	count, _ := svc.UnreadCount(context.Background(), u.ID)
	require.Equal(t, 1, count)

	require.NoError(t, svc.MarkAllRead(context.Background(), u.ID))
	count, _ = svc.UnreadCount(context.Background(), u.ID)
	require.Zero(t, count)
}
