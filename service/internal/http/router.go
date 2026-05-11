package http

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jmoiron/sqlx"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/chain"
	"github.com/patrickballarano/vencura/service/internal/repository"
	"github.com/patrickballarano/vencura/service/pkg/feed"
	"github.com/patrickballarano/vencura/service/pkg/friend"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/user"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
)

// RouterDeps groups everything NewRouter needs.
type RouterDeps struct {
	DB          *sqlx.DB
	Chain       chain.ChainClient
	WalletRepo  repository.WalletRepo
	UserService *user.Service
	WalletSvc   *wallet.Service
	TxSvc       *tx.Service
	FriendSvc   *friend.Service
	FeedSvc     *feed.Service
	NotifSvc    *notification.Service
	JWTIssuer   *auth.Issuer
	Logger      *slog.Logger
	CORSOrigins []string
	StaticFS    fs.FS
}

// NewRouter assembles the full chi router. Almost every operation is mounted
// via oapi-codegen's generated handler from internal/api; the SSE stream and
// the health probes are the two manual carve-outs (OpenAPI 3 doesn't model
// streaming responses cleanly, and health probes belong outside /api/v1).
func NewRouter(d RouterDeps) nethttp.Handler {
	r := chi.NewRouter()
	r.Use(requestIDMiddleware)
	r.Use(recoverMiddleware(d.Logger))
	r.Use(loggerMiddleware(d.Logger))
	r.Use(corsMiddleware(d.CORSOrigins))

	// Health probes — root-level, no auth, not in the spec (they're for
	// load balancers + Fly's checker, not API consumers).
	r.Get("/healthz", healthLive)
	r.Get("/readyz", readyHandler(d.DB, d.Chain))

	r.Route("/api/v1", func(r chi.Router) {
		// SSE carve-out: query-param auth + manual streaming. Mounted before
		// the auth/ownership middleware below so it doesn't get blocked by
		// the bearer-only auth.
		r.With(requireAuthSSE(d.JWTIssuer)).Get("/notifications/stream", sseStream(d.NotifSvc))

		// Optional: serve the embedded spec for self-describing API.
		r.Get("/openapi.json", openAPISpecHandler())

		r.Group(func(r chi.Router) {
			// Auth middleware skips public /auth/* paths.
			r.Use(requireAuthExceptPublic(d.JWTIssuer))
			// Wallet-ownership middleware no-ops when {walletID} isn't in the path.
			r.Use(requireWalletOwnershipIfPresent(d.WalletRepo))

			// Mount the generated strict-server handler. We're already inside
			// /api/v1 via r.Route, so baseURL is empty — the generated paths
			// (e.g. /auth/login) compose with the parent route to /api/v1/auth/login.
			impl := &Server{
				Users:  d.UserService,
				Wallet: d.WalletSvc,
				Tx:     d.TxSvc,
				Friend: d.FriendSvc,
				Feed:   d.FeedSvc,
				Notif:  d.NotifSvc,
				Chain:  d.Chain,
			}
			strict := api.NewStrictHandler(impl, nil)
			api.HandlerFromMux(strict, r)
		})
	})

	if d.StaticFS != nil {
		r.Handle("/*", nethttp.FileServer(nethttp.FS(d.StaticFS)))
	}
	return r
}

// requireAuthExceptPublic gates every operation except the three public
// auth endpoints. Path comparison uses chi's matched RoutePattern so it's
// robust to URL encoding / trailing slashes.
func requireAuthExceptPublic(issuer *auth.Issuer) func(nethttp.Handler) nethttp.Handler {
	auth := requireAuth(issuer)
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			if isPublicAPIPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			auth(next).ServeHTTP(w, r)
		})
	}
}

// isPublicAPIPath returns true for the three /auth/ endpoints that don't
// require a bearer token. /openapi.json is also public; checked here so the
// list reads at a glance. Any other paths under /api/v1 require auth.
func isPublicAPIPath(path string) bool {
	switch path {
	case "/api/v1/auth/register",
		"/api/v1/auth/login",
		"/api/v1/auth/refresh",
		"/api/v1/openapi.json":
		return true
	}
	return strings.HasPrefix(path, "/api/v1/notifications/stream") // SSE has its own auth
}

// requireWalletOwnershipIfPresent runs requireWalletOwnership only when the
// matched route includes a {walletID} parameter — otherwise it no-ops. This
// lets us register a single chi.Use(...) for the entire api group instead of
// nesting routes per-resource, which oapi-codegen's flat HandlerFromMux
// doesn't allow anyway.
func requireWalletOwnershipIfPresent(walletRepo repository.WalletRepo) func(nethttp.Handler) nethttp.Handler {
	mw := requireWalletOwnership(walletRepo)
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			if chi.URLParam(r, "walletID") == "" {
				next.ServeHTTP(w, r)
				return
			}
			mw(next).ServeHTTP(w, r)
		})
	}
}

// healthLive is a 200/ok liveness probe.
func healthLive(w nethttp.ResponseWriter, _ *nethttp.Request) {
	WriteJSON(w, nethttp.StatusOK, map[string]string{"status": "ok"})
}

// readyHandler reports DB + chain reachability.
func readyHandler(db *sqlx.DB, ch chain.ChainClient) nethttp.HandlerFunc {
	return func(w nethttp.ResponseWriter, r *nethttp.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			WriteJSON(w, nethttp.StatusServiceUnavailable,
				map[string]string{"status": "db_unhealthy", "error": err.Error()})
			return
		}
		if _, err := ch.ChainID(ctx); err != nil {
			WriteJSON(w, nethttp.StatusServiceUnavailable,
				map[string]string{"status": "chain_unhealthy", "error": err.Error()})
			return
		}
		WriteJSON(w, nethttp.StatusOK, map[string]string{"status": "ready"})
	}
}

// openAPISpecHandler serves the embedded spec so external clients can codegen
// against what we ship. Hosted under /api/v1/openapi.json.
func openAPISpecHandler() nethttp.HandlerFunc {
	return func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		swagger, err := api.GetSwagger()
		if err != nil {
			WriteJSON(w, nethttp.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(swagger)
	}
}
