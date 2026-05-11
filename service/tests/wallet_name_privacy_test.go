//go:build integration

// Wallet-name privacy: a wallet's human-readable label (e.g. "savings") is
// the owner's internal naming choice. It must NOT appear in another user's
// feed entries — even when the cohort dedupe picks the sender's perspective.
// The actor still sees their own wallet name on their own feed entries.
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

func TestFullFlow_WalletNameHiddenFromOtherUsersFeed(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	a, _, idA := s.AuthedClient(t, "alice@x.co", "password1234")
	b, _, idB := s.AuthedClient(t, "bob@x.co", "password1234")

	wA, _ := a.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("alice-savings")})
	_, _ = b.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("bob-checking")})
	s.Chain.SetBalance(common.HexToAddress(wA.JSON201.Address), big.NewInt(1_000_000_000_000_000))

	// Friend up bidirectionally.
	rr, err := a.RequestFriendshipWithResponse(ctx, api.RequestFriendshipJSONRequestBody{Email: "bob@x.co"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, rr.StatusCode())
	_, err = b.AcceptFriendRequestWithResponse(ctx, idA)
	require.NoError(t, err)

	// Alice sends to Bob (friend tx).
	send, err := a.SendToFriendWithResponse(ctx, wA.JSON201.Id, api.SendToFriendJSONRequestBody{
		FriendUserId: idB, Amount: "1000",
	})
	require.NoError(t, err)
	hash := send.JSON202.TxHash
	s.Chain.SetReceipt(common.HexToHash(hash), ethtypes.ReceiptStatusSuccessful, 200, 21000)

	// Wait for the tx to land in both feeds.
	require.Eventually(t, func() bool {
		fA, _ := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		fB, _ := b.GetFeedWithResponse(ctx, &api.GetFeedParams{})
		return len(fA.JSON200.Items) == 1 && len(fB.JSON200.Items) == 1
	}, 3*time.Second, 50*time.Millisecond)

	// Alice's own feed: she's the actor, so her wallet name is included.
	fA, err := a.GetFeedWithResponse(ctx, &api.GetFeedParams{})
	require.NoError(t, err)
	require.Len(t, fA.JSON200.Items, 1)
	require.NotNil(t, fA.JSON200.Items[0].WalletName)
	require.Equal(t, "alice-savings", *fA.JSON200.Items[0].WalletName,
		"actor sees their own wallet name in their own feed")

	// Bob's feed: same tx, but Alice's wallet name MUST be omitted.
	fB, err := b.GetFeedWithResponse(ctx, &api.GetFeedParams{})
	require.NoError(t, err)
	require.Len(t, fB.JSON200.Items, 1)
	require.Equal(t, idA, fB.JSON200.Items[0].ActorId,
		"after dedupe sender perspective wins, but the name is gated separately")
	require.Nil(t, fB.JSON200.Items[0].WalletName,
		"non-actor must not see the source wallet's human-readable name")
}

// Use ethtypes once so the import doesn't get marked unused; the test file is
// future-friendly for adding receipt-shape assertions.
var _ = ethtypes.Receipt{}
