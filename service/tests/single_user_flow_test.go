//go:build integration

// Single-user happy path: register → create wallet → fund → send → confirm.
// Smallest end-to-end test; if this breaks, almost everything is broken.
package tests_test

import (
	"context"
	"math/big"
	nethttp "net/http"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/testharness"
)

func TestFullFlow_RegisterCreateSendConfirm(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()
	c, _, _ := s.AuthedClient(t, "alice@example.com", "password1234")

	w, err := c.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("main")})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, w.StatusCode())
	s.Chain.SetBalance(common.HexToAddress(w.JSON201.Address), big.NewInt(1_000_000_000_000_000))

	send, err := c.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1000",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())
	hash := send.JSON202.TxHash

	s.Chain.SetReceipt(common.HexToHash(hash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	require.Eventually(t, func() bool {
		got, _ := c.GetTransactionByHashWithResponse(ctx, hash)
		return got.StatusCode() == nethttp.StatusOK && got.JSON200.Status == "confirmed"
	}, 3*time.Second, 50*time.Millisecond)

	hist, err := c.ListWalletTransactionsWithResponse(ctx, w.JSON201.Id, &api.ListWalletTransactionsParams{})
	require.NoError(t, err)
	require.Len(t, hist.JSON200.Items, 1)
}
