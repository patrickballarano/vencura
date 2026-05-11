//go:build integration

// ERC-20 memo simulation pre-flight: when the destination contract rejects
// trailing memo bytes, the broadcast falls back to plain transfer calldata
// while persisting the memo with memo_on_chain=false. The user gets a 202,
// not a 422 — the send still succeeds, just without the on-chain note.
package tests_test

import (
	"context"
	"errors"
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

func TestFullFlow_ERC20MemoSimulationRevertFallback(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()
	c, _, _ := s.AuthedClient(t, "alice@x.co", "password1234")

	w, err := c.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("main")})
	require.NoError(t, err)
	walletAddr := common.HexToAddress(w.JSON201.Address)

	// Configure a "strict" token that the simulation will reject.
	strictToken := common.HexToAddress("0x000000000000000000000000000000000000feed")
	s.Chain.SetERC20Balance(strictToken, walletAddr, big.NewInt(1_000_000), 6, "STRT")
	s.Chain.SimulateErr = errors.New("execution reverted: trailing bytes rejected")

	memo := "should-fall-back"
	tokenStr := strictToken.Hex()
	send, err := c.SendTransactionWithResponse(ctx, w.JSON201.Id, api.SendTransactionJSONRequestBody{
		To:     "0x000000000000000000000000000000000000beef",
		Amount: "1",       // 1 smallest-unit; we set decimals=6 above
		Token:  &tokenStr,
		Memo:   &memo,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode(),
		"strict-token revert should NOT bubble as 4xx — fallback is silent")

	hash := send.JSON202.TxHash
	s.Chain.SetReceipt(common.HexToHash(hash), ethtypes.ReceiptStatusSuccessful, 300, 50000)

	require.Eventually(t, func() bool {
		got, _ := c.GetTransactionByHashWithResponse(ctx, hash)
		return got.StatusCode() == nethttp.StatusOK && got.JSON200.Status == "confirmed"
	}, 3*time.Second, 50*time.Millisecond)

	// Memo is persisted on the row; memo_on_chain is FALSE because the bytes
	// were dropped before broadcast.
	got, err := c.GetTransactionByHashWithResponse(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, got.JSON200.Memo)
	require.Equal(t, memo, *got.JSON200.Memo)
	require.False(t, got.JSON200.MemoOnChain,
		"simulation rejected → memo stays off-chain; SPA shows 📎 saved")

	// And exactly one simulation call was made (the pre-flight) before broadcast.
	require.Len(t, s.Chain.SimulateCalls, 1)
	require.Equal(t, strictToken, s.Chain.SimulateCalls[0].To)

	// Sanity: the broadcast tx had plain transfer calldata (4+32+32 = 68 bytes),
	// not the memo-bearing version.
	require.Len(t, s.Chain.SendCalls, 1)
	var dec ethtypes.Transaction
	require.NoError(t, dec.UnmarshalBinary(s.Chain.SendCalls[0]))
	require.Len(t, dec.Data(), 68, "fallback broadcast should use plain transfer calldata")
}
