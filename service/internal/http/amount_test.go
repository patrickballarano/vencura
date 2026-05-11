package http_test

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	venhttp "github.com/patrickballarano/vencura/service/internal/http"
)

func TestParseDecimalAmount_Cases(t *testing.T) {
	cases := []struct {
		in       string
		decimals uint8
		want     string
		err      bool
	}{
		{"1", 6, "1000000", false},
		{"1.5", 6, "1500000", false},
		{"0.000001", 6, "1", false},
		{"1.123456", 6, "1123456", false},
		{"1.0", 18, "1000000000000000000", false},
		{"0.1", 1, "1", false},
		{"0", 6, "0", false},
		{".5", 6, "500000", false},
		{"1.1234567", 6, "", true},
		{"-1", 6, "", true},
		{"abc", 6, "", true},
		{"1.", 6, "", true},
		{"1.2.3", 6, "", true},
		{"", 6, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, err := venhttp.ParseDecimalAmount(tc.in, tc.decimals)
			if tc.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got.String())
		})
	}
}

func TestResolveAmount_IntegerPassthroughAndDecimalConversion(t *testing.T) {
	ch := mock.NewClient()
	tok := common.HexToAddress("0x000000000000000000000000000000000000beef")
	ch.SetERC20Balance(tok, common.HexToAddress("0x0"), big.NewInt(0), 6, "USDC")

	// Integer: passthrough.
	got, err := venhttp.ResolveAmount(context.Background(), ch, "1000000", tok.Hex())
	require.NoError(t, err)
	require.Equal(t, "1000000", got.String())

	// Decimal ERC-20: looks up decimals via chain.
	got, err = venhttp.ResolveAmount(context.Background(), ch, "1.5", tok.Hex())
	require.NoError(t, err)
	require.Equal(t, "1500000", got.String())

	// Decimal native ETH: 18.
	got, err = venhttp.ResolveAmount(context.Background(), ch, "0.5", "")
	require.NoError(t, err)
	require.Equal(t, "500000000000000000", got.String())

	// Too many fractional digits for the token.
	_, err = venhttp.ResolveAmount(context.Background(), ch, "1.1234567", tok.Hex())
	require.Error(t, err)
}
