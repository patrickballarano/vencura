// Package tokens discovers ERC-20 holdings of a wallet and surfaces metadata
// (symbol, name, decimals) without forcing the user to type contract addresses.
//
// The Detector interface is the seam between "where do tokens come from" (today
// Etherscan; in v4 perhaps Alchemy or an on-chain log scan) and the wallet
// service that consumes them. Cache wraps any Detector with a per-address TTL.
package tokens

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
)

// Token is the metadata for a single ERC-20 contract a wallet has touched.
// Decimals/Symbol/Name come from the indexer; the live balance is fetched
// separately on-chain so it's always fresh.
type Token struct {
	Address  common.Address
	Symbol   string
	Name     string
	Decimals uint8
}

// Detector returns the set of ERC-20 tokens a wallet has interacted with.
// Empty result is a normal "fresh wallet" signal — only return a non-nil
// error on transport, auth, or parse failure.
type Detector interface {
	DetectedTokens(ctx context.Context, walletAddr common.Address) ([]Token, error)
}

// NoopDetector returns an empty list. Used when ETHERSCAN_API_KEY is missing
// so the server boots and ETH balances still work — ERC-20s are simply hidden.
type NoopDetector struct{}

func (NoopDetector) DetectedTokens(_ context.Context, _ common.Address) ([]Token, error) {
	return nil, nil
}

// dedupe keeps the first occurrence of each contract address. Etherscan
// returns one row per transfer; we want the unique contract set.
func dedupe(in []Token) []Token {
	seen := make(map[common.Address]struct{}, len(in))
	out := make([]Token, 0, len(in))
	for _, t := range in {
		if _, ok := seen[t.Address]; ok {
			continue
		}
		seen[t.Address] = struct{}{}
		out = append(out, t)
	}
	return out
}
