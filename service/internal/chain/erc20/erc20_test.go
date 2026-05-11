package erc20_test

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/erc20"
)

func TestTransferData_PrefixIsTransferSelector(t *testing.T) {
	to := common.HexToAddress("0x" + "ab"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00"+"00")
	data, err := erc20.TransferData(to, big.NewInt(1))
	require.NoError(t, err)
	// transfer(address,uint256) selector = 0xa9059cbb
	require.Equal(t, []byte{0xa9, 0x05, 0x9c, 0xbb}, data[:4])
	// 4 selector + 32 address-padded + 32 amount = 68 bytes
	require.Len(t, data, 4+32+32)
}

func TestBalanceOf_RoundTrip(t *testing.T) {
	owner := common.HexToAddress("0x000000000000000000000000000000000000000a")
	data, err := erc20.BalanceOfData(owner)
	require.NoError(t, err)
	require.Equal(t, []byte{0x70, 0xa0, 0x82, 0x31}, data[:4]) // selector

	// Encode a return: 32-byte big-endian uint256.
	want := big.NewInt(123456789)
	ret := make([]byte, 32)
	want.FillBytes(ret)
	got, err := erc20.UnpackBalance(ret)
	require.NoError(t, err)
	require.Equal(t, 0, got.Cmp(want))
}

func TestDecimals_Unpack(t *testing.T) {
	_, err := erc20.DecimalsData()
	require.NoError(t, err)
	ret := make([]byte, 32)
	ret[31] = 18
	got, err := erc20.UnpackDecimals(ret)
	require.NoError(t, err)
	require.Equal(t, uint8(18), got)
}

func TestSymbol_RoundTrip(t *testing.T) {
	data, err := erc20.SymbolData()
	require.NoError(t, err)
	require.Equal(t, []byte{0x95, 0xd8, 0x9b, 0x41}, data[:4]) // selector

	// Build an ABI-encoded "USDC" return value: head (offset=0x20) + length(4) + bytes ("USDC" padded).
	ret := make([]byte, 0, 96)
	ret = append(ret, paddedUint(32)...)
	ret = append(ret, paddedUint(4)...)
	chunk := make([]byte, 32)
	copy(chunk, []byte("USDC"))
	ret = append(ret, chunk...)

	got, err := erc20.UnpackSymbol(ret)
	require.NoError(t, err)
	require.Equal(t, "USDC", got)
}

func TestTransferDataWithMemo_EmptyMemoIsBytewiseEqual(t *testing.T) {
	to := common.HexToAddress("0x000000000000000000000000000000000000beef")
	plain, err := erc20.TransferData(to, big.NewInt(42))
	require.NoError(t, err)
	withEmpty, err := erc20.TransferDataWithMemo(to, big.NewInt(42), nil)
	require.NoError(t, err)
	require.Equal(t, plain, withEmpty, "empty memo must not perturb calldata")

	withEmptySlice, err := erc20.TransferDataWithMemo(to, big.NewInt(42), []byte{})
	require.NoError(t, err)
	require.Equal(t, plain, withEmptySlice)
}

func TestTransferDataWithMemo_AppendsTrailingBytes(t *testing.T) {
	to := common.HexToAddress("0x000000000000000000000000000000000000beef")
	memo := []byte("pizza 🍕")
	got, err := erc20.TransferDataWithMemo(to, big.NewInt(42), memo)
	require.NoError(t, err)

	plain, err := erc20.TransferData(to, big.NewInt(42))
	require.NoError(t, err)

	require.Equal(t, plain, got[:len(plain)], "leading 68 bytes must match plain transfer calldata")
	require.Equal(t, memo, got[len(plain):], "trailing bytes must be the memo verbatim")
	// Selector preservation — same as plain transfer.
	require.Equal(t, []byte{0xa9, 0x05, 0x9c, 0xbb}, got[:4])
}

func paddedUint(n uint64) []byte {
	out := make([]byte, 32)
	out[31] = byte(n)
	out[30] = byte(n >> 8)
	out[29] = byte(n >> 16)
	out[28] = byte(n >> 24)
	return out
}
