package client

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Session holds the credentials issued by a successful Register or Login.
// The Client attaches them automatically to every authed request and rotates
// the access token via the refresh token when it expires.
//
// Sessions are safe to persist to disk (treat as a bearer secret — anyone
// with the file can act as the user until expiry). Use SaveTo / LoadSession
// for the common "remember-me on a CLI" pattern.
type Session struct {
	UserID   string    `json:"user_id"`
	Email    string    `json:"email"`
	Access   string    `json:"access"`
	Refresh  string    `json:"refresh"`
	IssuedAt time.Time `json:"issued_at"`
}

// Clone returns a deep copy so a caller can hand the Session to disk while
// the Client keeps its own copy in atomic.Pointer.
func (s *Session) Clone() *Session {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

// SaveTo writes the session JSON-encoded to path. Creates parent dirs as
// needed. Permissions are 0600 — secrets shouldn't be world-readable.
func (s *Session) SaveTo(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("session: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("session: marshal: %w", err)
	}
	return os.WriteFile(path, data, 0o600)
}

// LoadSession reads a session previously saved via Session.SaveTo. Returns
// a nil Session and os.ErrNotExist if the path is missing — callers can
// errors.Is-check for that as "no remembered session, run Login".
func LoadSession(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("session: unmarshal %s: %w", path, err)
	}
	return &s, nil
}
