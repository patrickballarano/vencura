package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/patrickballarano/vencura/api"
)

// SendOpts describes a transfer. Amount is a decimal string in the token's
// smallest unit (wei for ETH, 10^-6 for USDC, etc.) — matching the HTTP
// API. The SDK does NOT parse "1.5 ETH" into wei; callers should do that
// upstream (a helper may come later).
type SendOpts struct {
	// To is the destination address (0x-prefixed hex). Required for Send.
	// Ignored by SendToFriend (which uses FriendUserID).
	To string
	// Amount is the smallest-unit value as a decimal string, e.g. "1000".
	Amount string
	// Token is the ERC-20 contract address. Empty = native ETH transfer.
	Token string
	// Memo is an optional UTF-8 note ≤256 bytes. Embedded in tx.Data
	// on-chain when possible (native always; ERC-20 with pre-flight).
	Memo string
	// Visibility tags the tx for the social feed. Empty = server default
	// ("friends" for /send, "private" for /internal-transfer).
	Visibility api.Visibility
}

func (o SendOpts) toSendBody() api.SendTransactionJSONRequestBody {
	body := api.SendTransactionJSONRequestBody{
		To:     o.To,
		Amount: o.Amount,
	}
	body.Token = strPtr(o.Token)
	body.Memo = strPtr(o.Memo)
	if o.Visibility != "" {
		v := o.Visibility
		body.Visibility = &v
	}
	return body
}

// Send broadcasts a transfer from walletID to opts.To. Returns the broadcast
// hash + initial pending status; use WaitForTx to block until terminal.
//
// Error mapping:
//   - 400 → ErrInvalid (bad address, bad memo, etc.)
//   - 404 → ErrNotFound (wallet not owned by caller)
//   - 422 → ErrChainRejected (chain rejected the tx; see APIError.Message)
func (c *Client) Send(ctx context.Context, walletID string, opts SendOpts) (*api.SendResp, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.SendTransactionWithResponse(ctx, walletID, opts.toSendBody())
	if err != nil {
		return nil, fmt.Errorf("client: Send: %w", err)
	}
	if resp.StatusCode() != http.StatusAccepted || resp.JSON202 == nil {
		return nil, errFromStatus("Send", resp.StatusCode(), resp.Body)
	}
	r := api.SendResp(*resp.JSON202)
	return &r, nil
}

// SendToFriend sends to a known friend's primary wallet. The friend lookup,
// ownership check, and primary-wallet resolution all happen server-side;
// pass the friend's user_id (from ListFriends or SearchUser).
//
// 403 → ErrForbidden (not friends), 422 → ErrFriendHasNoWallet when the
// friend hasn't created a wallet yet.
func (c *Client) SendToFriend(ctx context.Context, walletID, friendUserID string, opts SendOpts) (*api.SendResp, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	body := api.SendToFriendJSONRequestBody{
		FriendUserId: friendUserID,
		Amount:       opts.Amount,
	}
	body.Token = strPtr(opts.Token)
	body.Memo = strPtr(opts.Memo)
	if opts.Visibility != "" {
		v := opts.Visibility
		body.Visibility = &v
	}
	resp, err := c.raw.SendToFriendWithResponse(ctx, walletID, body)
	if err != nil {
		return nil, fmt.Errorf("client: SendToFriend: %w", err)
	}
	if resp.StatusCode() != http.StatusAccepted || resp.JSON202 == nil {
		return nil, errFromStatus("SendToFriend", resp.StatusCode(), resp.Body)
	}
	r := api.SendResp(*resp.JSON202)
	return &r, nil
}

// InternalTransfer moves funds between two of the caller's own wallets.
// Same on-chain mechanics as a regular send (it IS broadcast); the API
// just records the relationship between the two wallets so wallet history
// shows it as kind="internal".
func (c *Client) InternalTransfer(ctx context.Context, fromWalletID, toWalletID string, opts SendOpts) (*api.SendResp, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	body := api.InternalTransferJSONRequestBody{
		ToWalletId: toWalletID,
		Amount:     opts.Amount,
	}
	body.Token = strPtr(opts.Token)
	body.Memo = strPtr(opts.Memo)
	if opts.Visibility != "" {
		v := opts.Visibility
		body.Visibility = &v
	}
	resp, err := c.raw.InternalTransferWithResponse(ctx, fromWalletID, body)
	if err != nil {
		return nil, fmt.Errorf("client: InternalTransfer: %w", err)
	}
	if resp.StatusCode() != http.StatusAccepted || resp.JSON202 == nil {
		return nil, errFromStatus("InternalTransfer", resp.StatusCode(), resp.Body)
	}
	r := api.SendResp(*resp.JSON202)
	return &r, nil
}

// GetTx looks up a transaction by hash. Returns the current status.
func (c *Client) GetTx(ctx context.Context, hash string) (*api.Tx, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.GetTransactionByHashWithResponse(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("client: GetTx: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("GetTx", resp.StatusCode(), resp.Body)
	}
	t := api.Tx(*resp.JSON200)
	return &t, nil
}

// ListTxsOpts tunes ListWalletTxs.
type ListTxsOpts struct {
	// Cursor is the pagination cursor — pass NextCursor from a previous page.
	Cursor string
	// Limit caps the number of rows per page (1..200; default server-side).
	Limit int
}

// ListWalletTxs returns one page of transactions for the wallet (newest
// first). For exhaustive iteration use IterWalletTxs (planned) or loop on
// NextCursor manually.
func (c *Client) ListWalletTxs(ctx context.Context, walletID string, opts ListTxsOpts) (*api.TxHistoryPage, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.ListWalletTransactionsParams{}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	resp, err := c.raw.ListWalletTransactionsWithResponse(ctx, walletID, params)
	if err != nil {
		return nil, fmt.Errorf("client: ListWalletTxs: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListWalletTxs", resp.StatusCode(), resp.Body)
	}
	p := api.TxHistoryPage(*resp.JSON200)
	return &p, nil
}

// WaitOpts tunes WaitForTx.
type WaitOpts struct {
	// Timeout caps the total wait. Default 5 minutes. Use ctx for shorter.
	Timeout time.Duration
	// Poll is the interval between GetTx calls. Default 2 seconds.
	Poll time.Duration
}

// WaitForTx polls GetTx until the transaction's status is no longer
// "pending", then returns. On confirmed status returns (tx, nil); on
// failed/dropped returns (tx, ErrChainRejected) so callers can errors.Is
// without losing the tx details.
//
// Returns ErrTimeout if the deadline or context expires before terminal
// status. The default poll interval (2s) is well below Sepolia's ~12s
// block time and the server's worker tick (5s); tuning lower than 1s
// just hammers the server.
func (c *Client) WaitForTx(ctx context.Context, hash string, opts WaitOpts) (*api.Tx, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Minute
	}
	if opts.Poll <= 0 {
		opts.Poll = 2 * time.Second
	}
	deadline := time.Now().Add(opts.Timeout)
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	t := time.NewTicker(opts.Poll)
	defer t.Stop()

	for {
		tx, err := c.GetTx(waitCtx, hash)
		if err != nil {
			// Don't error out on transient ErrNotFound — the row may not have
			// been visible yet to the read path; retry until deadline.
			if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
		} else if tx.Status != "pending" {
			if tx.Status == "confirmed" {
				return tx, nil
			}
			return tx, &APIError{
				Op:         "WaitForTx",
				StatusCode: 0,
				Message:    "terminal status: " + tx.Status,
				underlying: ErrChainRejected,
			}
		}
		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return nil, ErrTimeout
			}
			return nil, waitCtx.Err()
		case <-t.C:
		}
	}
}
