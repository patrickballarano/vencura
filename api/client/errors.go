package client

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Sentinel errors. Every SDK method that surfaces an HTTP error wraps one of
// these via APIError, so callers can switch on them with errors.Is.
//
//	if _, err := cli.Send(ctx, walletID, opts); errors.Is(err, client.ErrChainRejected) { ... }
var (
	ErrUnauthorized      = errors.New("client: unauthorized")
	ErrSessionExpired    = errors.New("client: session expired (refresh failed; re-login required)")
	ErrForbidden         = errors.New("client: forbidden")
	ErrNotFound          = errors.New("client: not found")
	ErrConflict          = errors.New("client: conflict")
	ErrInvalid           = errors.New("client: invalid input")
	ErrChainRejected     = errors.New("client: chain rejected transaction")
	ErrFriendHasNoWallet = errors.New("client: friend has no wallet yet")
	ErrNoSession         = errors.New("client: no session (call Login or Register first)")
	ErrTimeout           = errors.New("client: timed out waiting for terminal state")
)

// APIError is returned for non-2xx HTTP responses. It wraps a sentinel so
// `errors.Is(err, ErrNotFound)` etc. work, and preserves the operation
// name, status code, and server-supplied message for logging / debugging.
type APIError struct {
	// Op is the SDK method that produced this error (e.g. "Send", "Login").
	Op string
	// StatusCode is the HTTP status code returned by the server.
	StatusCode int
	// Message is the server-supplied error string from the JSON body,
	// or a short stdlib status text if the body wasn't JSON-shaped.
	Message string
	// underlying is the sentinel this error matches via errors.Is.
	underlying error
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("client: %s: %d %s", e.Op, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("client: %s: %d", e.Op, e.StatusCode)
}

// Unwrap exposes the matching sentinel so errors.Is works without callers
// having to type-assert.
func (e *APIError) Unwrap() error { return e.underlying }

// errFromStatus translates an HTTP response into an APIError wrapping the
// right sentinel. The op string is the SDK method name; body is the raw
// response body (we attempt to parse {"error": "..."} for the message).
//
// 422 maps to ErrChainRejected by default, but if the message contains the
// "friend has no wallet" string we map it more specifically. This mirrors
// what the server's http handler does (see service/internal/http/server.go).
func errFromStatus(op string, statusCode int, body []byte) error {
	msg := extractErrorMessage(body)
	var sentinel error
	switch statusCode {
	case 400:
		sentinel = ErrInvalid
	case 401:
		sentinel = ErrUnauthorized
	case 403:
		sentinel = ErrForbidden
	case 404:
		sentinel = ErrNotFound
	case 409:
		sentinel = ErrConflict
	case 422:
		// The server returns 422 for both "chain rejected" and "friend has no
		// wallet" — distinguish by message so callers can route on the more
		// specific sentinel.
		if msg == "friend has no wallet yet" || contains(msg, "no wallet") {
			sentinel = ErrFriendHasNoWallet
		} else {
			sentinel = ErrChainRejected
		}
	default:
		sentinel = fmt.Errorf("client: unexpected status %d", statusCode)
	}
	return &APIError{
		Op:         op,
		StatusCode: statusCode,
		Message:    msg,
		underlying: sentinel,
	}
}

// extractErrorMessage tries to parse the standard {"error": "..."} body the
// server returns; on miss, falls back to a trimmed raw body or empty string.
func extractErrorMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var env struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error != "" {
		return env.Error
	}
	// Not JSON-shaped — surface the raw body trimmed.
	s := string(body)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// contains is a tiny substring helper (avoiding strings.Contains keeps the
// import block in this file zero-cost for a leaf utility).
func contains(haystack, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	if len(haystack) < len(needle) {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
