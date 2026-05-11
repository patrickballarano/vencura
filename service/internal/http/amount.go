package http

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/patrickballarano/vencura/service/internal/chain"
)

// ParseAmount parses a smallest-unit integer amount into *big.Int. Rejects
// negative, empty, and non-integer inputs. Use ResolveAmount when the input
// may be a decimal like "1.5".
func ParseAmount(s string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("amount required")
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, errors.New("amount must be a decimal integer")
	}
	if n.Sign() < 0 {
		return nil, errors.New("amount must be non-negative")
	}
	return n, nil
}

// ParseDecimalAmount parses a decimal-string amount with the given decimals,
// returning the equivalent smallest-unit *big.Int. Rejects negative inputs,
// inputs with more fractional digits than `decimals` allows, and malformed
// strings. Examples (decimals=6):
//
//	"1"        → 1000000
//	"1.5"      → 1500000
//	"0.000001" → 1
//	"1.1234567" → error (too many fractional digits)
//	"1."       → error
func ParseDecimalAmount(s string, decimals uint8) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("amount required")
	}
	if strings.HasPrefix(s, "-") {
		return nil, errors.New("amount must be non-negative")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return nil, errors.New("amount must have at most one decimal point")
	}
	whole := parts[0]
	if whole == "" {
		whole = "0"
	}
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
	}
	if frac == "" && strings.Contains(s, ".") {
		return nil, errors.New("amount must have at least one fractional digit after '.'")
	}
	if uint8(len(frac)) > decimals {
		return nil, fmt.Errorf("amount has %d fractional digits but token only supports %d", len(frac), decimals)
	}
	if !isAllDigits(whole) || !isAllDigits(frac) {
		return nil, errors.New("amount must be a decimal number")
	}
	padded := frac + strings.Repeat("0", int(decimals)-len(frac))
	combined := strings.TrimLeft(whole+padded, "0")
	if combined == "" {
		combined = "0"
	}
	n, ok := new(big.Int).SetString(combined, 10)
	if !ok {
		return nil, errors.New("amount must be a decimal number")
	}
	return n, nil
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ResolveAmount accepts either a smallest-unit integer (e.g. "1500000") or a
// decimal value (e.g. "1.5"), and returns the smallest-unit *big.Int.
//
// For decimal input, decimals are resolved via:
//   - 18 for native ETH (token == "")
//   - chain.ERC20Decimals(token) for ERC-20s
//
// Integer input is accepted as-is (no chain call).
func ResolveAmount(ctx context.Context, ch chain.ChainClient, amount, token string) (*big.Int, error) {
	amount = strings.TrimSpace(amount)
	if amount == "" {
		return nil, errors.New("amount required")
	}
	if !strings.Contains(amount, ".") {
		return ParseAmount(amount)
	}
	var decimals uint8 = 18
	if token != "" {
		if !common.IsHexAddress(token) {
			return nil, errors.New("invalid token address")
		}
		d, err := ch.ERC20Decimals(ctx, common.HexToAddress(token))
		if err != nil {
			return nil, fmt.Errorf("resolve decimals: %w", err)
		}
		decimals = d
	}
	return ParseDecimalAmount(amount, decimals)
}
