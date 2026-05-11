//go:build integration

// ERC-20 token detection via the fake detector. include_zero gates whether
// dust-balance tokens appear; default is to hide them.
package tests_test

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/testharness"
	"github.com/patrickballarano/vencura/service/internal/tokens"
)

func TestFullFlow_TokenDetection(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	usdc := common.HexToAddress("0x000000000000000000000000000000000000beef")
	weth := common.HexToAddress("0x000000000000000000000000000000000000feed")
	s.Detector.Tokens = []tokens.Token{
		{Address: usdc, Symbol: "USDC", Name: "USD Coin", Decimals: 6},
		{Address: weth, Symbol: "WETH", Name: "Wrapped Ether", Decimals: 18},
	}

	c, _, _ := s.AuthedClient(t, "alice@x.co", "password1234")
	w, err := c.CreateWalletWithResponse(ctx, api.CreateWalletJSONRequestBody{Name: testharness.Ptr("main")})
	require.NoError(t, err)
	addr := common.HexToAddress(w.JSON201.Address)

	s.Chain.SetERC20Balance(usdc, addr, big.NewInt(123_000_000), 6, "USDC")
	s.Chain.SetERC20Balance(weth, addr, big.NewInt(0), 18, "WETH")

	def, err := c.ListWalletTokensWithResponse(ctx, w.JSON201.Id, &api.ListWalletTokensParams{})
	require.NoError(t, err)
	require.Len(t, *def.JSON200, 1)
	require.Equal(t, "USDC", (*def.JSON200)[0].Symbol)
	require.Equal(t, "123000000", (*def.JSON200)[0].Amount)

	all, err := c.ListWalletTokensWithResponse(ctx, w.JSON201.Id,
		&api.ListWalletTokensParams{IncludeZero: testharness.Ptr(true)})
	require.NoError(t, err)
	require.Len(t, *all.JSON200, 2)
}
