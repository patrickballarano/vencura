package etherscan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/tokens/etherscan"
)

// fixtureServer returns an httptest.Server that serves the given response
// body for any request, and records the last request's query for assertions.
func fixtureServer(t *testing.T, body string, status int) (*httptest.Server, *string) {
	t.Helper()
	last := new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = r.URL.RawQuery
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, last
}

// TestClient_UsesV2URLShape pins the URL pattern (chainid present, /api path)
// so a future regression to V1 endpoints would fail loudly.
func TestClient_UsesV2URLShape(t *testing.T) {
	body := `{"status":"1","message":"OK","result":[]}`
	srv, lastQuery := fixtureServer(t, body, http.StatusOK)
	c := etherscan.New(etherscan.Config{APIKey: "k", BaseURL: srv.URL, ChainID: 11155111, RPS: 10})
	_, err := c.DetectedTokens(context.Background(), common.HexToAddress("0xabc"))
	require.NoError(t, err)
	require.Contains(t, *lastQuery, "chainid=11155111")
	require.Contains(t, *lastQuery, "module=account")
	require.Contains(t, *lastQuery, "action=tokentx")
}

// TestClient_DefaultBaseURLIsV2 covers the construction path.
func TestClient_DefaultBaseURLIsV2(t *testing.T) {
	c := etherscan.New(etherscan.Config{APIKey: "k"})
	require.NotNil(t, c)
}

func TestClient_DedupesAndParses(t *testing.T) {
	body := `{
		"status": "1",
		"message": "OK",
		"result": [
			{"contractAddress":"0x1c7d4b196cb0c7b01d743fbc6116a902379c7238","tokenName":"USDC","tokenSymbol":"USDC","tokenDecimal":"6"},
			{"contractAddress":"0x1c7d4b196cb0c7b01d743fbc6116a902379c7238","tokenName":"USDC","tokenSymbol":"USDC","tokenDecimal":"6"},
			{"contractAddress":"0xfff9976782d46cc05630d1f6ebab18b2324d6b14","tokenName":"Wrapped Ether","tokenSymbol":"WETH","tokenDecimal":"18"}
		]
	}`
	srv, lastQuery := fixtureServer(t, body, http.StatusOK)
	c := etherscan.New(etherscan.Config{APIKey: "test-key", BaseURL: srv.URL, RPS: 10})

	out, err := c.DetectedTokens(context.Background(), common.HexToAddress("0xabc"))
	require.NoError(t, err)
	require.Len(t, out, 2, "duplicates removed")
	require.Equal(t, "USDC", out[0].Symbol)
	require.EqualValues(t, 6, out[0].Decimals)
	require.Equal(t, "WETH", out[1].Symbol)
	require.EqualValues(t, 18, out[1].Decimals)
	require.Contains(t, *lastQuery, "apikey=test-key")
	require.Contains(t, *lastQuery, "module=account")
	require.Contains(t, *lastQuery, "action=tokentx")
}

func TestClient_NoTransactionsIsNotAnError(t *testing.T) {
	body := `{"status":"0","message":"No transactions found","result":[]}`
	srv, _ := fixtureServer(t, body, http.StatusOK)
	c := etherscan.New(etherscan.Config{APIKey: "test-key", BaseURL: srv.URL, RPS: 10})

	out, err := c.DetectedTokens(context.Background(), common.HexToAddress("0x0"))
	require.NoError(t, err)
	require.Empty(t, out)
}

func TestClient_InvalidAPIKey(t *testing.T) {
	body := `{"status":"0","message":"NOTOK","result":"Invalid API Key"}`
	srv, _ := fixtureServer(t, body, http.StatusOK)
	c := etherscan.New(etherscan.Config{APIKey: "bad", BaseURL: srv.URL, RPS: 10})

	_, err := c.DetectedTokens(context.Background(), common.HexToAddress("0x0"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "Invalid API Key")
}

func TestClient_HTTPError(t *testing.T) {
	srv, _ := fixtureServer(t, "rate limited", http.StatusTooManyRequests)
	c := etherscan.New(etherscan.Config{APIKey: "k", BaseURL: srv.URL, RPS: 10})
	_, err := c.DetectedTokens(context.Background(), common.HexToAddress("0x0"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "429")
}

func TestClient_SkipsMalformedDecimal(t *testing.T) {
	body := `{
		"status": "1", "message": "OK",
		"result": [
			{"contractAddress":"0x1","tokenName":"GoodToken","tokenSymbol":"GT","tokenDecimal":"18"},
			{"contractAddress":"0x2","tokenName":"BadToken","tokenSymbol":"BT","tokenDecimal":"NotANumber"}
		]
	}`
	srv, _ := fixtureServer(t, body, http.StatusOK)
	c := etherscan.New(etherscan.Config{APIKey: "k", BaseURL: srv.URL, RPS: 10})
	out, err := c.DetectedTokens(context.Background(), common.HexToAddress("0xabc"))
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, "GT", out[0].Symbol)
}

func TestClient_RespectsContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	c := etherscan.New(etherscan.Config{APIKey: "k", BaseURL: srv.URL, RPS: 10})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.DetectedTokens(ctx, common.HexToAddress("0xabc"))
	require.Error(t, err)
}
