// Package erc20 provides minimal ERC-20 ABI helpers — calldata encoding for
// transfer() and decoding for balanceOf/decimals/symbol.
//
// We use accounts/abi directly rather than abigen so the project builds with
// just `go mod tidy` and no extra tooling. The surface is small enough that a
// hand-written wrapper is clearer than ~500 lines of generated code.
package erc20

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

// Standard ERC-20 ABI fragment covering only the methods we use.
const abiJSON = `[
  {"constant":true,"inputs":[{"name":"_owner","type":"address"}],"name":"balanceOf","outputs":[{"name":"balance","type":"uint256"}],"type":"function"},
  {"constant":true,"inputs":[],"name":"decimals","outputs":[{"name":"","type":"uint8"}],"type":"function"},
  {"constant":true,"inputs":[],"name":"symbol","outputs":[{"name":"","type":"string"}],"type":"function"},
  {"constant":false,"inputs":[{"name":"_to","type":"address"},{"name":"_value","type":"uint256"}],"name":"transfer","outputs":[{"name":"","type":"bool"}],"type":"function"}
]`

// ABI is the parsed ERC-20 fragment.
var ABI abi.ABI

func init() {
	a, err := abi.JSON(strings.NewReader(abiJSON))
	if err != nil {
		panic(fmt.Sprintf("erc20: parse ABI: %v", err))
	}
	ABI = a
}

// TransferData returns the calldata for `transfer(to, amount)`.
func TransferData(to common.Address, amount *big.Int) ([]byte, error) {
	return ABI.Pack("transfer", to, amount)
}

// TransferDataWithMemo returns the standard transfer(address,uint256) calldata
// with the UTF-8 memo bytes appended. The EVM ABI decoder reads the declared
// parameters and ignores trailing bytes, so OpenZeppelin-style ERC-20s
// (which don't check msg.data.length) treat the call exactly like a normal
// transfer while leaving the memo recorded in the transaction's input data.
//
// Non-conformant tokens may revert on trailing bytes; callers should pre-flight
// the resulting calldata via ChainClient.Simulate and fall back to plain
// TransferData when the simulation fails.
func TransferDataWithMemo(to common.Address, amount *big.Int, memo []byte) ([]byte, error) {
	base, err := TransferData(to, amount)
	if err != nil {
		return nil, err
	}
	if len(memo) == 0 {
		return base, nil
	}
	return append(base, memo...), nil
}

// BalanceOfData returns calldata for `balanceOf(owner)`.
func BalanceOfData(owner common.Address) ([]byte, error) {
	return ABI.Pack("balanceOf", owner)
}

// DecimalsData returns calldata for `decimals()`.
func DecimalsData() ([]byte, error) {
	return ABI.Pack("decimals")
}

// SymbolData returns calldata for `symbol()`.
func SymbolData() ([]byte, error) {
	return ABI.Pack("symbol")
}

// UnpackBalance decodes the return of balanceOf().
func UnpackBalance(out []byte) (*big.Int, error) {
	v, err := ABI.Unpack("balanceOf", out)
	if err != nil {
		return nil, err
	}
	if len(v) == 0 {
		return nil, fmt.Errorf("empty balanceOf return")
	}
	n, ok := v[0].(*big.Int)
	if !ok {
		return nil, fmt.Errorf("balanceOf: unexpected type %T", v[0])
	}
	return n, nil
}

// UnpackDecimals decodes the return of decimals().
func UnpackDecimals(out []byte) (uint8, error) {
	v, err := ABI.Unpack("decimals", out)
	if err != nil {
		return 0, err
	}
	if len(v) == 0 {
		return 0, fmt.Errorf("empty decimals return")
	}
	d, ok := v[0].(uint8)
	if !ok {
		return 0, fmt.Errorf("decimals: unexpected type %T", v[0])
	}
	return d, nil
}

// UnpackSymbol decodes the return of symbol().
func UnpackSymbol(out []byte) (string, error) {
	v, err := ABI.Unpack("symbol", out)
	if err != nil {
		return "", err
	}
	if len(v) == 0 {
		return "", fmt.Errorf("empty symbol return")
	}
	s, ok := v[0].(string)
	if !ok {
		return "", fmt.Errorf("symbol: unexpected type %T", v[0])
	}
	return s, nil
}
