package http

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

type ctxKey string

const (
	ctxUserID    ctxKey = "user_id"
	ctxRequestID ctxKey = "request_id"
)

// UserID returns the authenticated user id from ctx, or "" if absent.
func UserID(ctx context.Context) string {
	v, _ := ctx.Value(ctxUserID).(string)
	return v
}

// RequestID returns the per-request id (or "" if not set).
func RequestID(ctx context.Context) string {
	v, _ := ctx.Value(ctxRequestID).(string)
	return v
}

// requestIDMiddleware attaches a UUID to each request and surfaces it in
// the X-Request-ID response header.
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" {
			id = uuid.NewString()
		}
		ctx := context.WithValue(r.Context(), ctxRequestID, id)
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// recoverMiddleware turns panics into 500s with a stack-trace log.
func recoverMiddleware(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Error("panic recovered",
						"err", rec,
						"path", r.URL.Path,
						"stack", string(debug.Stack()),
					)
					WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// loggerMiddleware emits one INFO log per request after it completes.
// Bodies are not logged. Email is never logged at this layer (handlers may
// log redacted emails when relevant).
func loggerMiddleware(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			log.Info("request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.Status(),
				"bytes", ww.BytesWritten(),
				"dur_ms", time.Since(start).Milliseconds(),
				"req_id", RequestID(r.Context()),
			)
		})
	}
}

// corsMiddleware applies a permissive CORS policy when origins is empty (same-
// origin only) or an allowlist when origins is set.
func corsMiddleware(origins []string) func(http.Handler) http.Handler {
	allow := map[string]struct{}{}
	for _, o := range origins {
		allow[strings.TrimSpace(o)] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" {
				if _, ok := allow[origin]; ok {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Access-Control-Allow-Headers", "Authorization,Content-Type,X-Request-ID")
					w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,OPTIONS")
					w.Header().Set("Access-Control-Max-Age", "300")
				}
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requireAuth verifies the bearer access token and attaches user_id to ctx.
func requireAuth(issuer *auth.Issuer) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := r.Header.Get("Authorization")
			if !strings.HasPrefix(h, "Bearer ") {
				WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing bearer token"})
				return
			}
			tok := strings.TrimPrefix(h, "Bearer ")
			uid, err := issuer.Verify(tok, auth.KindAccess)
			if err != nil {
				WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
				return
			}
			ctx := context.WithValue(r.Context(), ctxUserID, uid)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// requireAuthSSE accepts the access token via either the Bearer header
// (preferred) or a `?access=` query parameter (fallback for browser
// EventSource, which can't set headers). Used only on the SSE stream route
// so the query-param path doesn't widen the token's exposure on other endpoints.
//
// Production note: a hardened deployment would mint a short-lived single-use
// stream token rather than reuse the access token.
func requireAuthSSE(issuer *auth.Issuer) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var tok string
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				tok = strings.TrimPrefix(h, "Bearer ")
			} else {
				tok = r.URL.Query().Get("access")
			}
			if tok == "" {
				WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing token"})
				return
			}
			uid, err := issuer.Verify(tok, auth.KindAccess)
			if err != nil {
				WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
				return
			}
			ctx := context.WithValue(r.Context(), ctxUserID, uid)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// requireWalletOwnership ensures the {walletID} path param refers to a
// wallet owned by the caller. Mounted on routes like /wallets/{walletID}/*.
//
// On miss or mismatch we return 404 (not 403) to avoid enumerating wallet IDs.
func requireWalletOwnership(wallets repository.WalletRepo) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uid := UserID(r.Context())
			id := chi.URLParam(r, "walletID")
			if uid == "" || id == "" {
				WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			wal, err := wallets.FindByID(r.Context(), id)
			if err != nil || wal.UserID != uid {
				WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// (statusFor removed in the OpenAPI rewrite — strict-server handlers return
// typed 4xx response objects directly, so a generic err→status mapper is
// no longer needed.)

// WriteJSON is retained for the small number of pre-routing failure paths
// (auth middleware rejecting before the handler runs, recover panic handler).
// All other JSON output flows through oapi-codegen's typed responses.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
