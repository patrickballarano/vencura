package client

import (
	"context"
	"fmt"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/patrickballarano/vencura/api"
)

// Register creates a new account. On success the session is attached to
// the Client automatically AND returned to the caller (for persistence via
// Session.SaveTo). 409 maps to ErrConflict (email already exists); 400 to
// ErrInvalid (malformed email / short password).
func (c *Client) Register(ctx context.Context, email, password string) (*Session, error) {
	resp, err := c.raw.RegisterUserWithResponse(ctx, api.RegisterUserJSONRequestBody{
		Email:    openapi_types.Email(email),
		Password: password,
	})
	if err != nil {
		return nil, fmt.Errorf("client: Register: %w", err)
	}
	if resp.StatusCode() != http.StatusCreated || resp.JSON201 == nil {
		return nil, errFromStatus("Register", resp.StatusCode(), resp.Body)
	}
	sess := sessionFromAuthResp(resp.JSON201)
	c.SetSession(sess)
	return sess.Clone(), nil
}

// Login exchanges credentials for tokens. 401 maps to ErrUnauthorized.
// On success the session is attached to the Client.
func (c *Client) Login(ctx context.Context, email, password string) (*Session, error) {
	resp, err := c.raw.LoginUserWithResponse(ctx, api.LoginUserJSONRequestBody{
		Email:    openapi_types.Email(email),
		Password: password,
	})
	if err != nil {
		return nil, fmt.Errorf("client: Login: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("Login", resp.StatusCode(), resp.Body)
	}
	sess := sessionFromAuthResp(resp.JSON200)
	c.SetSession(sess)
	return sess.Clone(), nil
}

// Refresh manually rotates the access token. Most callers don't need this —
// the auto-refresh interceptor handles 401s transparently — but it's useful
// for tests and for proactively refreshing before a known-slow operation.
func (c *Client) Refresh(ctx context.Context) error {
	return c.doRefresh(ctx)
}

// Me returns the current authenticated user.
func (c *Client) Me(ctx context.Context) (*api.User, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.GetMeWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("client: Me: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("Me", resp.StatusCode(), resp.Body)
	}
	return &resp.JSON200.User, nil
}

func sessionFromAuthResp(r *api.AuthResp) *Session {
	return &Session{
		UserID:   r.User.Id,
		Email:    string(r.User.Email),
		Access:   r.Access,
		Refresh:  r.Refresh,
		IssuedAt: time.Now().UTC(),
	}
}
