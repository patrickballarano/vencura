package mock_test

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/mock"
)

func TestMock_DefaultsAndSetters(t *testing.T) {
	c := mock.NewClient()
	addr := common.HexToAddress("0x000000000000000000000000000000000000000a")
	tok := common.HexToAddress("0x000000000000000000000000000000000000000b")
	ctx := context.Background()

	// Defaults: zero balance, sensible gas, zero nonce.
	bal, err := c.BalanceNative(ctx, addr)
	require.NoError(t, err)
	require.Zero(t, bal.Sign())

	gp, err := c.GasParams(ctx)
	require.NoError(t, err)
	require.NotNil(t, gp.TipCap)
	require.NotNil(t, gp.FeeCap)

	id, err := c.ChainID(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(11155111), id.Int64())

	c.SetBalance(addr, big.NewInt(42))
	bal, err = c.BalanceNative(ctx, addr)
	require.NoError(t, err)
	require.Equal(t, int64(42), bal.Int64())

	c.SetERC20Balance(tok, addr, big.NewInt(7), 6, "USDC")
	b, dec, sym, err := c.ERC20Balance(ctx, tok, addr)
	require.NoError(t, err)
	require.Equal(t, int64(7), b.Int64())
	require.Equal(t, uint8(6), dec)
	require.Equal(t, "USDC", sym)
}

func TestMock_ErrorsHonored(t *testing.T) {
	c := mock.NewClient()
	c.BalanceNativeErr = errors.New("boom")
	_, err := c.BalanceNative(context.Background(), common.Address{})
	require.Error(t, err)

	c.GasErr = errors.New("g")
	_, err = c.GasParams(context.Background())
	require.Error(t, err)

	c.NonceErr = errors.New("n")
	_, err = c.PendingNonce(context.Background(), common.Address{})
	require.Error(t, err)

	c.SendErr = errors.New("s")
	_, err = c.SendRawTx(context.Background(), []byte{0x00})
	require.Error(t, err)
}

func TestMock_SendRawTx_MalformedReturnsError(t *testing.T) {
	c := mock.NewClient()
	_, err := c.SendRawTx(context.Background(), []byte{0xFF, 0x00})
	require.Error(t, err)
}

func TestMock_WaitMined_NoReceipt(t *testing.T) {
	c := mock.NewClient()
	_, err := c.WaitMined(context.Background(), common.HexToHash("0x01"))
	require.Error(t, err)
}
