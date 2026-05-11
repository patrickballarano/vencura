//go:build integration

// Internal-transfer flow: one user with two wallets moves funds between them.
// Asserts the mirror row lands on the destination wallet's history with kind
// "received", same hash as the sender row, and the memo round-trips intact.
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

func TestFullFlow_InternalTransferMirrorsRow(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()
	c, _, _ := s.AuthedClient(t, "alice@x.co", "password1234")

	checking, err := c.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("checking")})
	require.NoError(t, err)
	savings, err := c.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("savings")})
	require.NoError(t, err)
	s.Chain.SetBalance(common.HexToAddress(checking.JSON201.Address), big.NewInt(1_000_000_000_000_000))

	memo := "rebalance"
	send, err := c.InternalTransferWithResponse(ctx, checking.JSON201.Id, api.InternalTransferJSONRequestBody{
		ToWalletId: savings.JSON201.Id,
		Amount:     "5000",
		Memo:       &memo,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())
	hash := send.JSON202.TxHash

	s.Chain.SetReceipt(common.HexToHash(hash), ethtypes.ReceiptStatusSuccessful, 200, 21000)

	require.Eventually(t, func() bool {
		got, _ := c.GetTransactionByHashWithResponse(ctx, hash)
		return got.StatusCode() == nethttp.StatusOK && got.JSON200.Status == "confirmed"
	}, 3*time.Second, 50*time.Millisecond)

	// Sender wallet history: 1 row, kind=internal, memo populated, on-chain.
	sendHist, err := c.ListWalletTransactionsWithResponse(ctx, checking.JSON201.Id, &api.ListWalletTransactionsParams{})
	require.NoError(t, err)
	require.Len(t, sendHist.JSON200.Items, 1)
	sendRow := sendHist.JSON200.Items[0]
	require.Equal(t, "internal", sendRow.Kind)
	require.Equal(t, hash, sendRow.Hash)
	require.NotNil(t, sendRow.Memo)
	require.Equal(t, memo, *sendRow.Memo)
	require.True(t, sendRow.MemoOnChain)

	// Destination wallet history: 1 mirror row, kind=received, same hash + memo.
	destHist, err := c.ListWalletTransactionsWithResponse(ctx, savings.JSON201.Id, &api.ListWalletTransactionsParams{})
	require.NoError(t, err)
	require.Len(t, destHist.JSON200.Items, 1)
	mirror := destHist.JSON200.Items[0]
	require.Equal(t, "received", mirror.Kind)
	require.Equal(t, hash, mirror.Hash, "mirror row shares the on-chain tx hash")
	require.NotNil(t, mirror.Memo)
	require.Equal(t, memo, *mirror.Memo)
	require.True(t, mirror.MemoOnChain)
	// Default visibility for internal-transfer is private — the row exists in
	// the destination's wallet history but should not surface in any feed.
	require.Equal(t, "private", mirror.Visibility)
}
