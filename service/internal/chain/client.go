// Package chain abstracts Ethereum interaction so the rest of the app can be
// tested against a hand-written mock and run against a real RPC endpoint
// in production.
//
// Design rules:
//
//   - ChainClient is pure I/O. It never sees a private key.
//   - Signing is plain functions in signer.go that take a *ecdsa.PrivateKey
//     and a typed payload.
//   - ERC-20 calldata construction is in chain/erc20 (no RPC required).
//
// This split keeps the mock trivial (no key handling, no ABI machinery) and
// keeps key material from leaking through interface boundaries.
package chain

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// GasParams holds EIP-1559 gas pricing already computed for use in a tx.
//
// FeeCap is set to baseFee*2 + TipCap, giving the tx headroom against a
// rising base fee within the next ~6 blocks. Service code uses these
// directly without further math.
type GasParams struct {
	TipCap *big.Int
	FeeCap *big.Int
}

// ChainClient is the surface the service layer depends on. Real impl is in
// chain/ethereum; tests use chain/mock.
type ChainClient interface {
	BalanceNative(ctx context.Context, addr common.Address) (*big.Int, error)
	// ERC20Balance returns balance, decimals and symbol for token as held by addr.
	// Three RPC calls (balanceOf + decimals + symbol). Use this for one-off
	// lookups by raw contract address where metadata isn't already known.
	ERC20Balance(ctx context.Context, token, addr common.Address) (*big.Int, uint8, string, error)
	// ERC20BalanceOnly returns just balanceOf — one RPC call. Use this when
	// metadata (symbol/name/decimals) is already known from an indexer, so
	// every token in a wallet's holdings list isn't paying for three round-trips.
	ERC20BalanceOnly(ctx context.Context, token, addr common.Address) (*big.Int, error)
	// ERC20Decimals returns just decimals() — one RPC call. Used by the
	// amount parser to convert decimal input ("1.5") to smallest-unit integer.
	ERC20Decimals(ctx context.Context, token common.Address) (uint8, error)

	GasParams(ctx context.Context) (GasParams, error)
	PendingNonce(ctx context.Context, from common.Address) (uint64, error)

	SendRawTx(ctx context.Context, signed []byte) (common.Hash, error)
	WaitMined(ctx context.Context, hash common.Hash) (*types.Receipt, error)

	ChainID(ctx context.Context) (*big.Int, error)

	// Simulate runs eth_call from `from` against `to` with `data`. Returns nil
	// on success; non-nil if the EVM reverts. Used to pre-flight ERC-20 memo
	// sends so trailing-bytes incompatibility surfaces before we sign + spend gas.
	Simulate(ctx context.Context, from, to common.Address, value *big.Int, data []byte) error
}
