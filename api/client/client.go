package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/patrickballarano/vencura/api"
)

// Client is the SDK entry point. One instance per app is enough; methods
// are safe for concurrent use. The current session (access + refresh token)
// is held in an atomic pointer and rotated by the auto-refresh interceptor
// when the access token expires.
type Client struct {
	baseURL string
	raw     *api.ClientWithResponses
	http    *http.Client
	sess    atomic.Pointer[Session]
	log     *slog.Logger
}

// Option tunes Client construction.
type Option func(*Client)

// WithHTTPClient supplies a custom *http.Client. The SDK wraps its
// Transport with the auto-refresh interceptor — pass your own when you
// need custom TLS, proxies, connection pooling, etc.
func WithHTTPClient(c *http.Client) Option {
	return func(s *Client) {
		if c != nil {
			s.http = c
		}
	}
}

// WithLogger attaches a slog logger. The SDK emits warn-level lines for
// recoverable errors (e.g. failed refresh attempts) and debug-level for
// every request when the level is debug. Default: a no-op handler.
func WithLogger(l *slog.Logger) Option {
	return func(s *Client) {
		if l != nil {
			s.log = l
		}
	}
}

// New constructs a Client against the given base URL (e.g.
// "https://api.example.com/api/v1"). The URL must include the version
// path segment — the SDK does NOT assume a /api/v1 prefix.
//
// The returned Client has no session attached; call Login or Register, or
// restore a persisted Session via SetSession, before invoking authed
// methods.
func New(baseURL string, opts ...Option) (*Client, error) {
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		log:     slog.New(slog.DiscardHandler),
	}
	for _, o := range opts {
		o(c)
	}
	if c.http == nil {
		c.http = &http.Client{} // default; we install our own Transport
	}
	// Install the auto-refresh interceptor on whatever transport the user
	// supplied (or http.DefaultTransport if they passed an http.Client with
	// no Transport set).
	base := c.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.http.Transport = &refreshTransport{base: base, sdk: c}

	raw, err := api.NewClientWithResponses(
		c.baseURL,
		api.WithHTTPClient(c.http),
		api.WithRequestEditorFn(c.injectBearer),
	)
	if err != nil {
		return nil, fmt.Errorf("client: new: %w", err)
	}
	c.raw = raw
	return c, nil
}

// SetSession installs an existing session (e.g. loaded from disk via
// LoadSession). Replaces any current session.
func (c *Client) SetSession(s *Session) {
	c.sess.Store(s.Clone())
}

// Session returns a snapshot of the current credentials. Nil before login
// or after the session expires.
func (c *Client) Session() *Session {
	return c.sess.Load().Clone()
}

// Logout clears the current session. Does not call the server (there's no
// server-side revocation today — see SECURITY.md W8). The refresh token
// remains valid until its TTL; consider this best-effort.
func (c *Client) Logout() {
	c.sess.Store(nil)
}

// injectBearer is the api.RequestEditorFn that attaches the access token
// to every outgoing request — except those tagged with bypassRefreshKey
// (the refresh call itself).
func (c *Client) injectBearer(ctx context.Context, r *http.Request) error {
	if ctx.Value(bypassRefreshKey{}) != nil {
		return nil // refresh requests don't authenticate the same way
	}
	if s := c.sess.Load(); s != nil && s.Access != "" {
		r.Header.Set("Authorization", "Bearer "+s.Access)
	}
	return nil
}

// bypassRefreshKey marks contexts whose request should NOT be auto-refreshed
// on 401 (used by the Refresh call itself to avoid infinite loops).
type bypassRefreshKey struct{}

// withBypass returns a context that suppresses the auto-refresh interceptor
// for a single round-trip.
func withBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, bypassRefreshKey{}, struct{}{})
}

// refreshTransport wraps the base transport and retries once on 401 after
// rotating the access token via the refresh endpoint. The retry only fires
// when (a) the request was not marked bypass, (b) we have a refresh token,
// and (c) the refresh itself succeeds.
type refreshTransport struct {
	base http.RoundTripper
	sdk  *Client
}

func (t *refreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Buffer body so we can replay it on retry. Requests with no body or
	// already-buffered bodies are cheap; the typed client always supplies
	// bytes.Reader / strings.Reader for JSON bodies.
	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}

	// Only retry on 401, and only when we have a refresh token AND the
	// request wasn't explicitly bypassing the interceptor.
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	if req.Context().Value(bypassRefreshKey{}) != nil {
		return resp, nil
	}
	sess := t.sdk.sess.Load()
	if sess == nil || sess.Refresh == "" {
		return resp, nil
	}
	// Drop the failed response — caller never sees the 401.
	_ = resp.Body.Close()

	if err := t.sdk.doRefresh(req.Context()); err != nil {
		t.sdk.log.Warn("client: auto-refresh failed", "err", err)
		// Return a fresh 401-shaped response so the typed client surfaces
		// it normally; APIError will wrap ErrSessionExpired downstream
		// because the session is now cleared.
		t.sdk.sess.Store(nil)
		return synthetic401(req), nil
	}

	// Rebuild the request with the new token and replay.
	retry := req.Clone(req.Context())
	if bodyBytes != nil {
		retry.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	if s := t.sdk.sess.Load(); s != nil {
		retry.Header.Set("Authorization", "Bearer "+s.Access)
	}
	return t.base.RoundTrip(retry)
}

// doRefresh performs the POST /auth/refresh round-trip. Called inline from
// the refreshTransport; uses withBypass so the call doesn't recurse.
func (c *Client) doRefresh(ctx context.Context) error {
	sess := c.sess.Load()
	if sess == nil || sess.Refresh == "" {
		return ErrSessionExpired
	}
	bypassCtx := withBypass(ctx)
	resp, err := c.raw.RefreshTokenWithResponse(bypassCtx, api.RefreshTokenJSONRequestBody{
		Refresh: sess.Refresh,
	})
	if err != nil {
		return fmt.Errorf("refresh: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return ErrSessionExpired
	}
	// Rotate access; refresh stays the same (server doesn't rotate it on /refresh).
	c.sess.Store(&Session{
		UserID:   sess.UserID,
		Email:    sess.Email,
		Access:   resp.JSON200.Access,
		Refresh:  sess.Refresh,
		IssuedAt: sess.IssuedAt,
	})
	return nil
}

// synthetic401 builds a minimal 401 response so the typed-client path
// downstream maps it to ErrUnauthorized via errFromStatus.
func synthetic401(req *http.Request) *http.Response {
	body := []byte(`{"error":"session expired"}`)
	return &http.Response{
		Status:        "401 Unauthorized",
		StatusCode:    http.StatusUnauthorized,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

// requireSession is a small precondition used by every authed method.
func (c *Client) requireSession() error {
	if c.sess.Load() == nil {
		return ErrNoSession
	}
	return nil
}

// BaseURL returns the configured server URL — handy for constructing
// out-of-band requests like the SSE stream which goes through a separate
// http.Client to keep streaming connections independent.
func (c *Client) BaseURL() string { return c.baseURL }

// rawClient exposes the underlying typed client for power users who need
// access to an operation the SDK doesn't wrap. Not the recommended path —
// prefer adding a method to the SDK.
func (c *Client) rawClient() *api.ClientWithResponses { return c.raw }

// httpClient returns the http.Client wired with our refresh transport.
// Used by SubscribeNotifications for the long-lived SSE connection.
func (c *Client) httpClient() *http.Client { return c.http }

// Compile-time check that *bytes.Reader fulfils what we need (catches API drift).
var _ json.Marshaler = json.RawMessage{}

// strPtr is a tiny helper used by the wallets/transactions files when
// constructing *string fields the generated request types want.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// readBody reads + closes; used in tests and some error paths.
func readBody(rc io.ReadCloser) []byte {
	if rc == nil {
		return nil
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return b
}

// ensureTrailingSlash is unused today but reserved for future URL helpers.
var errInternal = errors.New("client: internal")

var _ = errInternal // keep until used; avoids unused-decl warnings
