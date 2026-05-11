//go:build integration

// Cross-user authorization: every wallet-scoped endpoint must enforce that
// the caller owns the wallet, returning 404 (not 403) on miss to avoid
// existence enumeration. This file pokes at a representative set of paths.
package tests_test

import (
	"context"
	nethttp "net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/testharness"
)

func TestFullFlow_OtherUsersWalletReturns404(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	alice, _, _ := s.AuthedClient(t, "alice@x.co", "password1234")
	bob, _, _ := s.AuthedClient(t, "bob@x.co", "password1234")

	wA, err := alice.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("alice-main")})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusCreated, wA.StatusCode())
	aliceWalletID := wA.JSON201.Id

	// Every wallet-scoped read/write from Bob targeting Alice's wallet should
	// return 404. 403 would leak existence; 401 would imply auth failure.
	getResp, err := bob.GetWalletWithResponse(ctx, aliceWalletID)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, getResp.StatusCode(),
		"GET wallet by id must 404 for non-owner")

	balResp, err := bob.GetWalletBalanceWithResponse(ctx, aliceWalletID, &api.GetWalletBalanceParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, balResp.StatusCode(),
		"GET balance must 404 for non-owner")

	histResp, err := bob.ListWalletTransactionsWithResponse(ctx, aliceWalletID, &api.ListWalletTransactionsParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, histResp.StatusCode(),
		"GET history must 404 for non-owner")

	signResp, err := bob.SignMessageWithResponse(ctx, aliceWalletID, api.SignMessageJSONRequestBody{Message: "hi"})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, signResp.StatusCode(),
		"POST sign must 404 for non-owner — refusing to sign with someone else's key")

	sendResp, err := bob.SendTransactionWithResponse(ctx, aliceWalletID, api.SendTransactionJSONRequestBody{
		To: "0x000000000000000000000000000000000000beef", Amount: "1",
	})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, sendResp.StatusCode(),
		"POST send must 404 for non-owner — the most security-load-bearing one")

	tokensResp, err := bob.ListWalletTokensWithResponse(ctx, aliceWalletID, &api.ListWalletTokensParams{})
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusNotFound, tokensResp.StatusCode(),
		"GET tokens must 404 for non-owner")
}

func TestFullFlow_UnauthenticatedRoutesReject(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	anon, err := api.NewClientWithResponses(s.Srv.URL + "/api/v1")
	require.NoError(t, err)

	// Wallet listing without a bearer token must 401 (not silently return []).
	resp, err := anon.ListWalletsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusUnauthorized, resp.StatusCode())

	// /me with no auth must 401.
	me, err := anon.GetMeWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, nethttp.StatusUnauthorized, me.StatusCode())
}
