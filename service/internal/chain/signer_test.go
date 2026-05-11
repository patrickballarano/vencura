package chain_test

import (
	"bytes"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain"
)

func TestGenerateKey_Address(t *testing.T) {
	key, addr, err := chain.GenerateKey()
	require.NoError(t, err)
	require.Len(t, key, 32)
	require.NotEqual(t, common.Address{}, addr)

	derived, err := chain.AddressFromKey(key)
	require.NoError(t, err)
	require.Equal(t, addr, derived)
}

func TestSignMessage_RecoverMatches(t *testing.T) {
	key, addr, _ := chain.GenerateKey()
	msg := []byte("VenCura: hello world")

	sig, err := chain.SignMessage(key, msg)
	require.NoError(t, err)
	require.Len(t, sig, 65)
	require.GreaterOrEqual(t, sig[64], byte(27)) // V is 27 or 28

	recovered, err := chain.VerifyMessage(msg, sig)
	require.NoError(t, err)
	require.Equal(t, addr, recovered)
}

func TestSignMessage_DifferentKeysProduceDifferentSigs(t *testing.T) {
	k1, _, _ := chain.GenerateKey()
	k2, _, _ := chain.GenerateKey()
	s1, _ := chain.SignMessage(k1, []byte("x"))
	s2, _ := chain.SignMessage(k2, []byte("x"))
	require.False(t, bytes.Equal(s1, s2))
}

func TestSignTx_RoundTrip(t *testing.T) {
	key, addr, _ := chain.GenerateKey()
	chainID := big.NewInt(11155111) // Sepolia
	to := common.HexToAddress("0x000000000000000000000000000000000000beef")
	tx := types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     0,
		GasTipCap: big.NewInt(1_000_000_000),  // 1 gwei
		GasFeeCap: big.NewInt(20_000_000_000), // 20 gwei
		Gas:       21000,
		To:        &to,
		Value:     big.NewInt(1),
		Data:      nil,
	})
	signed, err := chain.SignTx(key, tx, chainID)
	require.NoError(t, err)

	signer := types.LatestSignerForChainID(chainID)
	from, err := types.Sender(signer, signed)
	require.NoError(t, err)
	require.Equal(t, addr, from)

	rlp, err := chain.EncodeTx(signed)
	require.NoError(t, err)
	require.NotEmpty(t, rlp)
}

func TestSignTx_NilChainID(t *testing.T) {
	key, _, _ := chain.GenerateKey()
	tx := types.NewTx(&types.LegacyTx{Nonce: 0, Gas: 21000})
	_, err := chain.SignTx(key, tx, nil)
	require.Error(t, err)
}
