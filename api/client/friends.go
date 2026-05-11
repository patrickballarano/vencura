package client

import (
	"context"
	"fmt"
	"net/http"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/patrickballarano/vencura/api"
)

// SearchUser looks up another user by exact email. Excludes the caller.
// 404 → ErrNotFound; 400 → ErrInvalid for malformed email.
func (c *Client) SearchUser(ctx context.Context, email string) (*api.User, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.SearchUserByEmailWithResponse(ctx, &api.SearchUserByEmailParams{
		Email: openapi_types.Email(email),
	})
	if err != nil {
		return nil, fmt.Errorf("client: SearchUser: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("SearchUser", resp.StatusCode(), resp.Body)
	}
	u := api.User(*resp.JSON200)
	return &u, nil
}

// RequestFriendship sends a friend request by email. If the recipient
// already has a pending request to you, the relationship auto-accepts and
// the returned FriendshipStatus has Status == "accepted".
func (c *Client) RequestFriendship(ctx context.Context, email string) (*api.FriendshipStatus, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{
		Email: openapi_types.Email(email),
	})
	if err != nil {
		return nil, fmt.Errorf("client: RequestFriendship: %w", err)
	}
	switch resp.StatusCode() {
	case http.StatusOK:
		if resp.JSON200 == nil {
			return nil, errFromStatus("RequestFriendship", resp.StatusCode(), resp.Body)
		}
		s := api.FriendshipStatus(*resp.JSON200)
		return &s, nil
	case http.StatusCreated:
		if resp.JSON201 == nil {
			return nil, errFromStatus("RequestFriendship", resp.StatusCode(), resp.Body)
		}
		s := api.FriendshipStatus(*resp.JSON201)
		return &s, nil
	default:
		return nil, errFromStatus("RequestFriendship", resp.StatusCode(), resp.Body)
	}
}

// FriendDirection scopes ListFriendRequests.
type FriendDirection = api.ListFriendRequestsParamsDirection

const (
	FriendIncoming FriendDirection = api.Incoming
	FriendOutgoing FriendDirection = api.Outgoing
)

// ListFriendRequests returns pending friend requests in the given
// direction (incoming = sent to me; outgoing = sent by me).
func (c *Client) ListFriendRequests(ctx context.Context, dir FriendDirection) ([]api.FriendRequest, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.ListFriendRequestsParams{Direction: &dir}
	resp, err := c.raw.ListFriendRequestsWithResponse(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("client: ListFriendRequests: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListFriendRequests", resp.StatusCode(), resp.Body)
	}
	return *resp.JSON200, nil
}

// AcceptFriendRequest accepts a pending request from otherUserID.
func (c *Client) AcceptFriendRequest(ctx context.Context, otherUserID string) (*api.FriendshipStatus, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.AcceptFriendRequestWithResponse(ctx, otherUserID)
	if err != nil {
		return nil, fmt.Errorf("client: AcceptFriendRequest: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("AcceptFriendRequest", resp.StatusCode(), resp.Body)
	}
	s := api.FriendshipStatus(*resp.JSON200)
	return &s, nil
}

// DeclineFriendRequest declines a pending incoming request.
func (c *Client) DeclineFriendRequest(ctx context.Context, otherUserID string) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.DeclineFriendRequestWithResponse(ctx, otherUserID)
	if err != nil {
		return fmt.Errorf("client: DeclineFriendRequest: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return errFromStatus("DeclineFriendRequest", resp.StatusCode(), resp.Body)
	}
	return nil
}

// CancelFriendRequest cancels an outbound request the caller sent.
func (c *Client) CancelFriendRequest(ctx context.Context, otherUserID string) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.CancelFriendRequestWithResponse(ctx, otherUserID)
	if err != nil {
		return fmt.Errorf("client: CancelFriendRequest: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return errFromStatus("CancelFriendRequest", resp.StatusCode(), resp.Body)
	}
	return nil
}

// ListFriends returns the caller's accepted friends with their primary
// wallet addresses (when set).
func (c *Client) ListFriends(ctx context.Context) ([]api.Friend, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.ListFriendsWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("client: ListFriends: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListFriends", resp.StatusCode(), resp.Body)
	}
	return *resp.JSON200, nil
}

// Unfriend removes an accepted friendship. Idempotent: 404 → ErrNotFound
// if there was no relationship to remove.
func (c *Client) Unfriend(ctx context.Context, otherUserID string) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.UnfriendWithResponse(ctx, otherUserID)
	if err != nil {
		return fmt.Errorf("client: Unfriend: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return errFromStatus("Unfriend", resp.StatusCode(), resp.Body)
	}
	return nil
}
