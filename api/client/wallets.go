package client

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"

	"github.com/patrickballarano/vencura/api"
)

// CreateWallet creates a new wallet for the authenticated user. Pass an
// empty name to let the server pick a default. Returns the new wallet
// (no private key — that never leaves the server).
func (c *Client) CreateWallet(ctx context.Context, name string) (*api.Wallet, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	body := api.CreateWalletJSONRequestBody{}
	if name != "" {
		body.Name = &name
	}
	resp, err := c.raw.CreateWalletWithResponse(ctx, body)
	if err != nil {
		return nil, fmt.Errorf("client: CreateWallet: %w", err)
	}
	if resp.StatusCode() != http.StatusCreated || resp.JSON201 == nil {
		return nil, errFromStatus("CreateWallet", resp.StatusCode(), resp.Body)
	}
	w := api.Wallet(*resp.JSON201)
	return &w, nil
}

// ListWallets returns every wallet the authenticated user owns.
func (c *Client) ListWallets(ctx context.Context) ([]api.Wallet, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.ListWalletsWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("client: ListWallets: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListWallets", resp.StatusCode(), resp.Body)
	}
	return *resp.JSON200, nil
}

// GetWallet returns a single wallet by id. 404 → ErrNotFound (and is also
// returned when the wallet exists but belongs to another user — that's
// intentional enumeration defense).
func (c *Client) GetWallet(ctx context.Context, walletID string) (*api.Wallet, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	resp, err := c.raw.GetWalletWithResponse(ctx, walletID)
	if err != nil {
		return nil, fmt.Errorf("client: GetWallet: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("GetWallet", resp.StatusCode(), resp.Body)
	}
	w := api.Wallet(*resp.JSON200)
	return &w, nil
}

// SetPrimaryWallet marks the wallet as the user's primary. Affects who
// receives funds when others use SendToFriend against this account.
func (c *Client) SetPrimaryWallet(ctx context.Context, walletID string) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.SetPrimaryWalletWithResponse(ctx, walletID)
	if err != nil {
		return fmt.Errorf("client: SetPrimaryWallet: %w", err)
	}
	if resp.StatusCode() != http.StatusOK {
		return errFromStatus("SetPrimaryWallet", resp.StatusCode(), resp.Body)
	}
	return nil
}

// WalletBalance returns the balance of a wallet. Pass token="" for native
// ETH; pass an ERC-20 contract address for any tracked token.
func (c *Client) WalletBalance(ctx context.Context, walletID, token string) (*api.Balance, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.GetWalletBalanceParams{}
	if token != "" {
		params.Token = &token
	}
	resp, err := c.raw.GetWalletBalanceWithResponse(ctx, walletID, params)
	if err != nil {
		return nil, fmt.Errorf("client: WalletBalance: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("WalletBalance", resp.StatusCode(), resp.Body)
	}
	b := api.Balance(*resp.JSON200)
	return &b, nil
}

// ListTokensOpts tunes ListWalletTokens.
type ListTokensOpts struct {
	// IncludeZero returns dust-balance tokens too. Default false.
	IncludeZero bool
	// Refresh bypasses the server's TTL cache. Use after a deposit lands.
	Refresh bool
}

// ListWalletTokens returns the auto-detected ERC-20 token holdings for a
// wallet (via Etherscan if configured). Empty list when Etherscan API key
// is not set on the server.
func (c *Client) ListWalletTokens(ctx context.Context, walletID string, opts ListTokensOpts) ([]api.DetectedTokenBalance, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.ListWalletTokensParams{}
	if opts.IncludeZero {
		params.IncludeZero = &opts.IncludeZero
	}
	if opts.Refresh {
		params.Refresh = &opts.Refresh
	}
	resp, err := c.raw.ListWalletTokensWithResponse(ctx, walletID, params)
	if err != nil {
		return nil, fmt.Errorf("client: ListWalletTokens: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListWalletTokens", resp.StatusCode(), resp.Body)
	}
	return *resp.JSON200, nil
}

// SignMessage performs an EIP-191 message signature with the wallet's key
// and returns the hex-decoded signature (0x-prefixed) and the wallet's
// on-chain address.
func (c *Client) SignMessage(ctx context.Context, walletID, message string) (signature []byte, address string, err error) {
	if err := c.requireSession(); err != nil {
		return nil, "", err
	}
	resp, err := c.raw.SignMessageWithResponse(ctx, walletID, api.SignMessageJSONRequestBody{
		Message: message,
	})
	if err != nil {
		return nil, "", fmt.Errorf("client: SignMessage: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, "", errFromStatus("SignMessage", resp.StatusCode(), resp.Body)
	}
	sig := resp.JSON200.Signature
	// Server returns "0x"-prefixed hex; strip and decode for callers.
	if len(sig) >= 2 && sig[:2] == "0x" {
		sig = sig[2:]
	}
	b, decErr := hex.DecodeString(sig)
	if decErr != nil {
		return nil, "", fmt.Errorf("client: SignMessage: decode signature: %w", decErr)
	}
	return b, resp.JSON200.Address, nil
}
