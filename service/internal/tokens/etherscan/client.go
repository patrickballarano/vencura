// Package etherscan implements tokens.Detector against the Etherscan API.
//
// Uses Etherscan's V2 unified API (https://api.etherscan.io/v2/api). V1's
// per-chain hostnames (e.g. api-sepolia.etherscan.io) were deprecated by
// Etherscan in 2024–25; new API keys generally only work against V2. The
// chainid query parameter selects the chain (11155111 = Sepolia by default).
//
// We call `module=account&action=tokentx` to enumerate every ERC-20 transfer
// touching the wallet. Etherscan returns name/symbol/decimals alongside the
// contract address, so a single HTTP round-trip resolves the full token set
// + metadata for free. Live balances are fetched on-chain elsewhere (we
// never trust an indexer's cached balance).
package etherscan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"golang.org/x/time/rate"

	"github.com/patrickballarano/vencura/service/internal/tokens"
)

// Client is the HTTP-backed tokens.Detector.
type Client struct {
	apiKey  string
	baseURL string
	chainID int
	http    *http.Client
	lim     *rate.Limiter
	log     *slog.Logger
}

// Config configures Client. Empty BaseURL defaults to V2; ChainID defaults
// to Sepolia (11155111); RPS defaults to 5.
type Config struct {
	APIKey   string
	BaseURL  string
	ChainID  int
	RPS      int
	HTTPClient *http.Client
	Logger   *slog.Logger
}

// New constructs a Client.
func New(cfg Config) *Client {
	if cfg.RPS < 1 {
		cfg.RPS = 1
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.etherscan.io/v2"
	}
	if !strings.HasPrefix(cfg.BaseURL, "http") {
		cfg.BaseURL = "https://" + cfg.BaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.ChainID == 0 {
		cfg.ChainID = 11155111 // Sepolia
	}
	httpc := cfg.HTTPClient
	if httpc == nil {
		httpc = &http.Client{Timeout: 10 * time.Second}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	// Auto-migrate deprecated V1 hostnames (api-{chain}.etherscan.io) so a
	// stale `.env` from a v3.0 install heals on next boot. We don't touch
	// httptest URLs (they have :PORT and no etherscan.io domain).
	if strings.Contains(cfg.BaseURL, "etherscan.io") &&
		strings.Contains(cfg.BaseURL, "://api-") {
		old := cfg.BaseURL
		cfg.BaseURL = "https://api.etherscan.io/v2"
		logger.Warn("etherscan: deprecated V1 base URL detected; migrating to V2",
			"old", old, "new", cfg.BaseURL,
			"hint", "update ETHERSCAN_BASE_URL in your .env to https://api.etherscan.io/v2")
	}
	return &Client{
		apiKey:  cfg.APIKey,
		baseURL: cfg.BaseURL,
		chainID: cfg.ChainID,
		http:    httpc,
		lim:     rate.NewLimiter(rate.Limit(cfg.RPS), cfg.RPS),
		log:     logger,
	}
}

// DetectedTokens fetches the deduplicated list of ERC-20 contracts the
// wallet has interacted with, with their metadata.
func (c *Client) DetectedTokens(ctx context.Context, addr common.Address) ([]tokens.Token, error) {
	if err := c.lim.Wait(ctx); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("chainid", strconv.Itoa(c.chainID))
	q.Set("module", "account")
	q.Set("action", "tokentx")
	q.Set("address", addr.Hex())
	q.Set("page", "1")
	q.Set("offset", "1000") // up to 1000 most recent transfers; plenty for dedup
	q.Set("sort", "desc")
	if c.apiKey != "" {
		q.Set("apikey", c.apiKey)
	}

	endpoint := c.baseURL + "/api?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("etherscan: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("etherscan: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		Status  string          `json:"status"`
		Message string          `json:"message"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode etherscan response: %w", err)
	}

	// Etherscan signals "no rows" via status="0" + message="No transactions found".
	// That's the normal "fresh wallet" case, not an error.
	if raw.Status != "1" {
		if strings.Contains(strings.ToLower(raw.Message), "no transactions") {
			c.log.Debug("etherscan: no transactions for address",
				"address", addr.Hex(), "chain_id", c.chainID)
			return nil, nil
		}
		// Result may be a string or an array; surface message + result best-effort.
		var resultStr string
		_ = json.Unmarshal(raw.Result, &resultStr)
		c.log.Warn("etherscan returned non-success",
			"address", addr.Hex(), "chain_id", c.chainID,
			"message", raw.Message, "result", resultStr)
		return nil, fmt.Errorf("etherscan: %s: %s", raw.Message, resultStr)
	}

	var rows []tokenTxRow
	if err := json.Unmarshal(raw.Result, &rows); err != nil {
		return nil, fmt.Errorf("decode etherscan result: %w", err)
	}
	parsed, err := parseRows(rows)
	if err != nil {
		return nil, err
	}
	c.log.Debug("etherscan: detected tokens",
		"address", addr.Hex(), "chain_id", c.chainID,
		"transfer_rows", len(rows), "unique_tokens", len(parsed))
	return parsed, nil
}

// tokenTxRow is the shape Etherscan returns for tokentx. Decimals comes as
// a string ("18"); we parse defensively and skip rows with malformed values.
type tokenTxRow struct {
	ContractAddress string `json:"contractAddress"`
	TokenName       string `json:"tokenName"`
	TokenSymbol     string `json:"tokenSymbol"`
	TokenDecimal    string `json:"tokenDecimal"`
}

func parseRows(rows []tokenTxRow) ([]tokens.Token, error) {
	out := make([]tokens.Token, 0, len(rows))
	seen := make(map[common.Address]struct{}, len(rows))
	for _, r := range rows {
		if r.ContractAddress == "" {
			continue
		}
		addr := common.HexToAddress(r.ContractAddress)
		if _, ok := seen[addr]; ok {
			continue
		}
		dec, err := strconv.Atoi(strings.TrimSpace(r.TokenDecimal))
		if err != nil || dec < 0 || dec > 255 {
			continue // malformed contract; skip rather than fail the whole list
		}
		seen[addr] = struct{}{}
		out = append(out, tokens.Token{
			Address:  addr,
			Symbol:   strings.TrimSpace(r.TokenSymbol),
			Name:     strings.TrimSpace(r.TokenName),
			Decimals: uint8(dec),
		})
	}
	return out, nil
}

// Compile-time interface check.
var _ tokens.Detector = (*Client)(nil)
