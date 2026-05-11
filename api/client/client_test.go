package client_test

// Stdlib + net/http/httptest only. Keeps api/go.mod free of testify.
// Each test stubs only the endpoints it exercises; everything else 404s.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	vencura "github.com/patrickballarano/vencura/api/client"
)

// ─── Auth ─────────────────────────────────────────────────────────────────

func TestRegister_AttachesSession(t *testing.T) {
	srv := stubServer(t, map[string]http.HandlerFunc{
		"POST /auth/register": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusCreated, map[string]any{
				"user":    map[string]any{"id": "u1", "email": "a@x.co", "created_at": time.Now()},
				"access":  "acc-1",
				"refresh": "ref-1",
			})
		},
	})
	defer srv.Close()

	cli := newCli(t, srv.URL)
	sess, err := cli.Register(context.Background(), "a@x.co", "password1234")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if sess.Access != "acc-1" || sess.Refresh != "ref-1" {
		t.Fatalf("tokens not parsed: %+v", sess)
	}
	if cli.Session() == nil || cli.Session().Access != "acc-1" {
		t.Fatalf("session not attached: %+v", cli.Session())
	}
}

func TestLogin_BadCreds(t *testing.T) {
	srv := stubServer(t, map[string]http.HandlerFunc{
		"POST /auth/login": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		},
	})
	defer srv.Close()

	cli := newCli(t, srv.URL)
	_, err := cli.Login(context.Background(), "a@x.co", "wrong")
	if !errors.Is(err, vencura.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	var ae *vencura.APIError
	if !errors.As(err, &ae) || ae.StatusCode != 401 {
		t.Fatalf("APIError missing or wrong: %v", err)
	}
}

// ─── Auto-refresh ─────────────────────────────────────────────────────────

func TestAutoRefresh_RetriesAfter401(t *testing.T) {
	var (
		walletsCalls int32
		refreshCalls int32
	)

	srv := stubServer(t, map[string]http.HandlerFunc{
		"GET /wallets": func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&walletsCalls, 1)
			// First call: stale token → 401. Second call: must carry the new token.
			tok := r.Header.Get("Authorization")
			if n == 1 {
				if tok != "Bearer stale" {
					t.Errorf("first call: got auth=%q, want stale", tok)
				}
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "expired"})
				return
			}
			if tok != "Bearer fresh" {
				t.Errorf("retry: got auth=%q, want fresh", tok)
			}
			writeJSON(w, http.StatusOK, []map[string]any{})
		},
		"POST /auth/refresh": func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&refreshCalls, 1)
			writeJSON(w, http.StatusOK, map[string]string{"access": "fresh"})
		},
	})
	defer srv.Close()

	cli := newCli(t, srv.URL)
	cli.SetSession(&vencura.Session{Access: "stale", Refresh: "ref-1"})

	ws, err := cli.ListWallets(context.Background())
	if err != nil {
		t.Fatalf("ListWallets: %v", err)
	}
	if len(ws) != 0 {
		t.Errorf("len=%d", len(ws))
	}
	if got := atomic.LoadInt32(&walletsCalls); got != 2 {
		t.Errorf("wallet calls = %d, want 2 (initial 401 + retry)", got)
	}
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Errorf("refresh calls = %d, want 1", got)
	}
	if cli.Session().Access != "fresh" {
		t.Errorf("session not rotated: %s", cli.Session().Access)
	}
}

func TestAutoRefresh_FailureClearsSession(t *testing.T) {
	srv := stubServer(t, map[string]http.HandlerFunc{
		"GET /wallets": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "expired"})
		},
		"POST /auth/refresh": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "refresh expired too"})
		},
	})
	defer srv.Close()

	cli := newCli(t, srv.URL)
	cli.SetSession(&vencura.Session{Access: "stale", Refresh: "ref-1"})

	_, err := cli.ListWallets(context.Background())
	if !errors.Is(err, vencura.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	if cli.Session() != nil {
		t.Errorf("session should be cleared after refresh failure: %+v", cli.Session())
	}
}

// ─── Error mapping ────────────────────────────────────────────────────────

func TestErrorMapping_PerStatus(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{http.StatusBadRequest, vencura.ErrInvalid},
		{http.StatusForbidden, vencura.ErrForbidden},
		{http.StatusNotFound, vencura.ErrNotFound},
		{http.StatusConflict, vencura.ErrConflict},
		{http.StatusUnprocessableEntity, vencura.ErrChainRejected},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
			srv := stubServer(t, map[string]http.HandlerFunc{
				"GET /wallets/w1": func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, tc.status, map[string]string{"error": "boom"})
				},
			})
			defer srv.Close()

			cli := newCli(t, srv.URL)
			cli.SetSession(&vencura.Session{Access: "tok", Refresh: "ref"})
			_, err := cli.GetWallet(context.Background(), "w1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("status %d: err = %v, want errors.Is %v", tc.status, err, tc.want)
			}
		})
	}
}

func TestErrorMapping_FriendHasNoWallet(t *testing.T) {
	srv := stubServer(t, map[string]http.HandlerFunc{
		"POST /wallets/w1/send-to-friend": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "friend has no wallet yet"})
		},
	})
	defer srv.Close()
	cli := newCli(t, srv.URL)
	cli.SetSession(&vencura.Session{Access: "tok", Refresh: "ref"})
	_, err := cli.SendToFriend(context.Background(), "w1", "u-bob", vencura.SendOpts{Amount: "1"})
	if !errors.Is(err, vencura.ErrFriendHasNoWallet) {
		t.Fatalf("err = %v, want ErrFriendHasNoWallet", err)
	}
}

func TestNoSession(t *testing.T) {
	cli := newCli(t, "http://unused.invalid")
	_, err := cli.ListWallets(context.Background())
	if !errors.Is(err, vencura.ErrNoSession) {
		t.Fatalf("err = %v, want ErrNoSession", err)
	}
}

// ─── SSE ──────────────────────────────────────────────────────────────────

func TestSubscribeNotifications_DecodesFrames(t *testing.T) {
	// Server that writes three SSE frames + a heartbeat, then closes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/notifications/stream" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("access") != "tok" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)

		// The real server emits each frame as the full *domain.Notification
		// wrapper. Mirror that exactly so the test exercises the SDK's
		// real unmarshalling path.
		writeFrame := func(event, innerPayload string) {
			wrapper := map[string]any{
				"id":         "n-" + event,
				"kind":       event,
				"payload":    innerPayload, // JSON-encoded string
				"created_at": "2026-05-10T00:00:00Z",
			}
			wrapBytes, _ := json.Marshal(wrapper)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, wrapBytes)
			flusher.Flush()
		}

		writeFrame("tx_terminal", `{"hash":"0xabc","status":"confirmed","amount":"1000","to":"0xbeef","from":"0xface","wallet_id":"w1","kind":"send"}`)
		fmt.Fprint(w, ": ping\n\n") // heartbeat
		flusher.Flush()
		writeFrame("tx_received", `{"hash":"0xdef","status":"confirmed","amount":"500","to":"0xface","from":"0xbeef","wallet_id":"w2","kind":"received","from_email":"alice@x.co"}`)
		writeFrame("friend_request_accepted", `{"by_user_id":"u2","by_email":"bob@x.co"}`)
		// Let the consumer drain — close after a short delay.
		time.Sleep(80 * time.Millisecond)
	}))
	defer srv.Close()

	cli := newCli(t, srv.URL)
	cli.SetSession(&vencura.Session{Access: "tok", Refresh: "ref"})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	events, err := cli.SubscribeNotifications(ctx, vencura.SubscribeOpts{ReconnectBackoff: false})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	got := make([]vencura.Event, 0, 3)
	deadline := time.After(1500 * time.Millisecond)
	for len(got) < 3 {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("channel closed early; got %d events", len(got))
			}
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("timed out; got %d events", len(got))
		}
	}

	if got[0].Kind != vencura.EventTxTerminal || got[0].TxTerminal == nil ||
		got[0].TxTerminal.Hash != "0xabc" || got[0].TxTerminal.Status != "confirmed" {
		t.Errorf("event 0 wrong: %+v / payload=%+v", got[0], got[0].TxTerminal)
	}
	if got[1].Kind != vencura.EventTxReceived || got[1].TxReceived == nil ||
		got[1].TxReceived.FromEmail != "alice@x.co" {
		t.Errorf("event 1 wrong: %+v / payload=%+v", got[1], got[1].TxReceived)
	}
	if got[2].Kind != vencura.EventFriendRequestAccepted ||
		got[2].FriendRequestAccepted == nil ||
		got[2].FriendRequestAccepted.ByEmail != "bob@x.co" {
		t.Errorf("event 2 wrong: %+v / payload=%+v", got[2], got[2].FriendRequestAccepted)
	}
}

// ─── helpers ──────────────────────────────────────────────────────────────

// stubServer returns an httptest.Server that routes "METHOD /path" lines
// to handlers. The /api/v1 prefix is stripped automatically (the SDK base
// URL includes it). Unknown routes return 404.
func stubServer(t *testing.T, routes map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")
		key := r.Method + " " + path
		if h, ok := routes[key]; ok {
			h(w, r)
			return
		}
		http.NotFound(w, r)
	}))
}

func newCli(t *testing.T, baseURL string) *vencura.Client {
	t.Helper()
	cli, err := vencura.New(baseURL + "/api/v1")
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
