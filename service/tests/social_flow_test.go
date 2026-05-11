//go:build integration

// Two-user social flow: friend request → accept → send-to-friend with memo →
// confirm → both feeds show it → SSE delivers terminal events to A → memo
// surfaces on Bob's wallet history mirror row → private tx is hidden from B.
package tests_test

import (
	"bufio"
	"context"
	"math/big"
	nethttp "net/http"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/testharness"
)

func TestFullFlow_SocialAndFeedAndSSE(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	a, accessA, idA := s.AuthedClient(t, "alice@x.co", "password1234")
	b, _, idB := s.AuthedClient(t, "bob@x.co", "password1234")

	wA, _ := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("main")})
	_, _ = b.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("main")})
	s.Chain.SetBalance(common.HexToAddress(wA.JSON201.Address), big.NewInt(1_000_000_000_000_000))

	// Friend up.
	rr, err := a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, rr.StatusCode())
	in, _ := b.ListFriendRequestsWithResponse(ctx,
		&api.ListFriendRequestsParams{Direction: dirPtr(api.Incoming)})
	require.Len(t, *in.JSON200, 1)

	// Open A's SSE stream.
	url := s.Srv.URL + "/api/v1/notifications/stream?access=" + accessA
	sseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := nethttp.NewRequestWithContext(sseCtx, "GET", url, nil)
	sseResp, err := nethttp.DefaultClient.Do(sseReq)
	require.NoError(t, err)
	defer sseResp.Body.Close()
	require.Equal(t, nethttp.StatusOK, sseResp.StatusCode)
	require.Eventually(t, func() bool { return s.Notif.SubCount(idA) == 1 },
		time.Second, 20*time.Millisecond)

	// B accepts → tx_terminal for A's perspective via SSE; we look for the
	// notification kind below.
	_, err = b.AcceptFriendRequestWithResponse(ctx, idA)
	require.NoError(t, err)

	// A → SendToFriend, with a memo so we can assert the on-chain note
	// surfaces on Bob's wallet history mirror row.
	memo := "thanks 🙏"
	send, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: idB, Amount: "100", Memo: &memo,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, send.StatusCode())
	txHash := send.JSON202.TxHash

	s.Chain.SetReceipt(common.HexToHash(txHash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	// Stream should deliver friend_request_accepted + tx_terminal to A.
	scanner := bufio.NewScanner(sseResp.Body)
	deadline := time.Now().Add(3 * time.Second)
	gotAccepted, gotTerminal := false, false
	for scanner.Scan() && time.Now().Before(deadline) {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: friend_request_accepted") {
			gotAccepted = true
		}
		if strings.HasPrefix(line, "event: tx_terminal") {
			gotTerminal = true
		}
		if gotAccepted && gotTerminal {
			break
		}
	}
	require.True(t, gotAccepted, "A should receive friend_request_accepted event")
	require.True(t, gotTerminal, "A should receive tx_terminal event")

	// Both feeds eventually show the confirmed tx.
	require.Eventually(t, func() bool {
		fA, _ := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		fB, _ := b.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		return len(fA.JSON200.Items) == 1 && len(fB.JSON200.Items) == 1
	}, 3*time.Second, 50*time.Millisecond)

	fA, _ := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
	first := fA.JSON200.Items[0]
	require.Equal(t, openapi_types.Email("alice@x.co"), first.ActorEmail)
	require.NotNil(t, first.RecipientEmail)
	require.Equal(t, openapi_types.Email("bob@x.co"), *first.RecipientEmail)
	require.NotNil(t, first.Memo, "memo should ride the feed item")
	require.Equal(t, memo, *first.Memo)
	require.True(t, first.MemoOnChain)

	// Bob's wallet history should also surface the memo on the mirror row.
	wsB, err := b.ListWalletsWithResponse(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, *wsB.JSON200)
	histB, err := b.ListWalletTransactionsWithResponse(ctx, (*wsB.JSON200)[0].Id, &api.ListWalletTransactionsParams{})
	require.NoError(t, err)
	require.NotEmpty(t, histB.JSON200.Items)
	require.NotNil(t, histB.JSON200.Items[0].Memo)
	require.Equal(t, memo, *histB.JSON200.Items[0].Memo)
	require.True(t, histB.JSON200.Items[0].MemoOnChain)

	// Private tx → only A sees it; B doesn't.
	s.Chain.NextHash = common.HexToHash("0xprivatehashabcdef00000000000000000000000000000000000000000000000")
	priv := api.Visibility("private")
	psend, err := a.SendTransactionWithResponse(ctx, wA.JSON201.Id, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000dEaD", Amount: "1", Visibility: &priv,
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusAccepted, psend.StatusCode())
	s.Chain.SetReceipt(common.HexToHash(psend.JSON202.TxHash), ethtypes.ReceiptStatusSuccessful, 101, 21000)

	require.Eventually(t, func() bool {
		fA, _ := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		fB, _ := b.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		return len(fA.JSON200.Items) == 2 && len(fB.JSON200.Items) == 1
	}, 3*time.Second, 50*time.Millisecond, "private tx visible only to actor")
}

func dirPtr(d api.ListFriendRequestsParamsDirection) *api.ListFriendRequestsParamsDirection {
	return &d
}
