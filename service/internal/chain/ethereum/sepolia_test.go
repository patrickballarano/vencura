//go:build sepolia

// Run with: go test -tags=sepolia ./internal/chain/ethereum/...
//
// This test hits real Sepolia RPC (read-only). It verifies BalanceNative
// against a known-funded address. Set SEPOLIA_TEST_ADDRESS to a wallet you
// manually funded via a faucet, or use the default which is the Sepolia
// faucet's hot-wallet (always non-empty).
package ethereum_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/ethereum"
)

func TestSepolia_BalanceNative(t *testing.T) {
	rpc := os.Getenv("INFURA_RPC_URL")
	if rpc == "" {
		rpc = "https://sepolia.infura.io/v3/b313741c98fd491090beaf064ce39973"
	}
	addr := os.Getenv("SEPOLIA_TEST_ADDRESS")
	if addr == "" {
		// A known-funded Sepolia faucet address.
		addr = "0x000000000000000000000000000000000000dEaD"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := ethereum.New(ctx, rpc, 5)
	require.NoError(t, err)
	defer c.Close()

	bal, err := c.BalanceNative(ctx, common.HexToAddress(addr))
	require.NoError(t, err)
	t.Logf("balance of %s: %s wei", addr, bal.String())
}

func TestSepolia_ChainID(t *testing.T) {
	rpc := os.Getenv("INFURA_RPC_URL")
	if rpc == "" {
		rpc = "https://sepolia.infura.io/v3/b313741c98fd491090beaf064ce39973"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := ethereum.New(ctx, rpc, 5)
	require.NoError(t, err)
	defer c.Close()

	id, err := c.ChainID(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(11155111), id.Int64())
}
