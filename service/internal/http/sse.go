package http

import (
	"encoding/json"
	"fmt"
	nethttp "net/http"
	"time"

	"github.com/patrickballarano/vencura/service/pkg/notification"
)

// sseStream is the Server-Sent Events handler for /api/v1/notifications/stream.
// OpenAPI 3.x doesn't model streaming responses cleanly, so this handler is
// hand-written and mounted manually on the chi router (see router.go) — the
// only operation outside the generated strict server.
//
// Auth: handled by requireAuthSSE upstream so the access token can come via
// the ?access= query param (EventSource can't set custom headers).
//
// Output format: each event is `event: <kind>\ndata: <json>\n\n`. We also
// emit a `: ping` comment line every 25s as a heartbeat to keep proxies and
// load balancers from idling the connection out.
func sseStream(svc *notification.Service) nethttp.HandlerFunc {
	return func(w nethttp.ResponseWriter, r *nethttp.Request) {
		uid := UserID(r.Context())
		if uid == "" {
			writeJSONError(w, nethttp.StatusUnauthorized, "unauthorized")
			return
		}

		flusher, ok := w.(nethttp.Flusher)
		if !ok {
			writeJSONError(w, nethttp.StatusInternalServerError, "streaming unsupported")
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no") // disable proxy buffering
		w.WriteHeader(nethttp.StatusOK)
		flusher.Flush()

		ch := svc.Subscribe(r.Context(), uid)
		heartbeat := time.NewTicker(25 * time.Second)
		defer heartbeat.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case n, ok := <-ch:
				if !ok {
					return
				}
				payload, err := json.Marshal(n)
				if err != nil {
					continue
				}
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", n.Kind, payload); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

// writeJSONError is a small helper used only by SSE pre-flight failures
// (after the response is upgraded we can't write JSON anymore). Everything
// else uses the typed error responses from api.gen.go.
func writeJSONError(w nethttp.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, msg)
}
