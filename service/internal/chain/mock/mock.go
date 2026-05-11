// Package mock provides a hand-written test double for chain.ChainClient.
//
// The mock is configurable per-call via fields. Tests set what they need and
// leave the rest at zero values. There are no recorded-call assertions —
// behavioral correctness is verified by the test under test, not by checking
// "was BalanceNative called?".
package mock

import (
	"context"
	"errors"
	"math/big"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/patrickballarano/vencura/service/internal/chain"
)

// Client is the mock. The zero value works but returns errors for most ops;
// set fields to control behavior.
type Client struct {
	mu sync.Mutex

	BalancesNative map[common.Address]*big.Int
	BalancesERC20  map[string]*big.Int // key = token+":"+addr
	TokenDecimals  map[common.Address]uint8
	TokenSymbol    map[common.Address]string

	Gas       chain.GasParams
	Nonces    map[common.Address]uint64
	NextHash  common.Hash
	Receipts  map[common.Hash]*types.Receipt
	ChainIDV  *big.Int

	// Errors override return values when non-nil.
	BalanceNativeErr error
	ERC20BalanceErr  error
	GasErr           error
	NonceErr         error
	SendErr          error
	WaitErr          error
	// SimulateErr controls the result of Simulate. When non-nil, every call
	// returns this error — letting tests model a non-conformant ERC-20 token
	// that reverts on trailing memo bytes.
	SimulateErr      error

	// SendCalls collects the raw RLP for each successful broadcast — handy
	// for asserting nonce, value, etc. in tests.
	SendCalls [][]byte

	// SimulateCalls records the (to, data) tuples passed to Simulate so tests
	// can assert that the pre-flight ran with the memo-bearing calldata.
	SimulateCalls []SimulateCall
}

// SimulateCall is a recorded eth_call invocation from the mock.
type SimulateCall struct {
	From  common.Address
	To    common.Address
	Value *big.Int
	Data  []byte
}

// NewClient returns a mock with sensible defaults.
func NewClient() *Client {
	return &Client{
		BalancesNative: map[common.Address]*big.Int{},
		BalancesERC20:  map[string]*big.Int{},
		TokenDecimals:  map[common.Address]uint8{},
		TokenSymbol:    map[common.Address]string{},
		Nonces:         map[common.Address]uint64{},
		Receipts:       map[common.Hash]*types.Receipt{},
		ChainIDV:       big.NewInt(11155111), // Sepolia
		Gas: chain.GasParams{
			TipCap: big.NewInt(1_000_000_000),  // 1 gwei
			FeeCap: big.NewInt(20_000_000_000), // 20 gwei
		},
	}
}

func (c *Client) BalanceNative(_ context.Context, addr common.Address) (*big.Int, error) {
	if c.BalanceNativeErr != nil {
		return nil, c.BalanceNativeErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.BalancesNative[addr]; ok {
		return new(big.Int).Set(v), nil
	}
	return new(big.Int), nil
}

func (c *Client) ERC20Balance(_ context.Context, token, addr common.Address) (*big.Int, uint8, string, error) {
	if c.ERC20BalanceErr != nil {
		return nil, 0, "", c.ERC20BalanceErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	bal := new(big.Int)
	if v, ok := c.BalancesERC20[erc20Key(token, addr)]; ok {
		bal.Set(v)
	}
	dec, _ := c.TokenDecimals[token]
	sym := c.TokenSymbol[token]
	if dec == 0 {
		dec = 18
	}
	if sym == "" {
		sym = "TKN"
	}
	return bal, dec, sym, nil
}

func (c *Client) ERC20BalanceOnly(_ context.Context, token, addr common.Address) (*big.Int, error) {
	if c.ERC20BalanceErr != nil {
		return nil, c.ERC20BalanceErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	bal := new(big.Int)
	if v, ok := c.BalancesERC20[erc20Key(token, addr)]; ok {
		bal.Set(v)
	}
	return bal, nil
}

func (c *Client) ERC20Decimals(_ context.Context, token common.Address) (uint8, error) {
	if c.ERC20BalanceErr != nil {
		return 0, c.ERC20BalanceErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.TokenDecimals[token]; ok && d != 0 {
		return d, nil
	}
	return 18, nil // default for unknown tokens
}

func (c *Client) GasParams(_ context.Context) (chain.GasParams, error) {
	if c.GasErr != nil {
		return chain.GasParams{}, c.GasErr
	}
	return chain.GasParams{
		TipCap: new(big.Int).Set(c.Gas.TipCap),
		FeeCap: new(big.Int).Set(c.Gas.FeeCap),
	}, nil
}

func (c *Client) PendingNonce(_ context.Context, from common.Address) (uint64, error) {
	if c.NonceErr != nil {
		return 0, c.NonceErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Nonces[from], nil
}

func (c *Client) SendRawTx(_ context.Context, signed []byte) (common.Hash, error) {
	if c.SendErr != nil {
		return common.Hash{}, c.SendErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.SendCalls = append(c.SendCalls, append([]byte(nil), signed...))

	// If a NextHash was set, return it; otherwise derive a deterministic hash
	// from the signed tx so successive sends have unique hashes in tests.
	if c.NextHash != (common.Hash{}) {
		h := c.NextHash
		c.NextHash = common.Hash{}
		// Bump the sender's nonce so subsequent PendingNonce returns next.
		c.bumpNonceFromSigned(signed)
		return h, nil
	}
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(signed); err == nil {
		c.bumpNonceFromTx(tx)
		return tx.Hash(), nil
	}
	return common.Hash{}, errors.New("mock: malformed signed tx")
}

func (c *Client) WaitMined(_ context.Context, hash common.Hash) (*types.Receipt, error) {
	if c.WaitErr != nil {
		return nil, c.WaitErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.Receipts[hash]; ok {
		return r, nil
	}
	return nil, errors.New("mock: no receipt registered")
}

func (c *Client) ChainID(_ context.Context) (*big.Int, error) {
	if c.ChainIDV == nil {
		return nil, errors.New("mock: chainID not set")
	}
	return new(big.Int).Set(c.ChainIDV), nil
}

func (c *Client) Simulate(_ context.Context, from, to common.Address, value *big.Int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := new(big.Int)
	if value != nil {
		v.Set(value)
	}
	c.SimulateCalls = append(c.SimulateCalls, SimulateCall{
		From:  from,
		To:    to,
		Value: v,
		Data:  append([]byte(nil), data...),
	})
	return c.SimulateErr
}

// SetBalance is a convenience for tests.
func (c *Client) SetBalance(addr common.Address, n *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.BalancesNative[addr] = new(big.Int).Set(n)
}

// SetERC20Balance is a convenience for tests.
func (c *Client) SetERC20Balance(token, addr common.Address, n *big.Int, decimals uint8, symbol string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.BalancesERC20[erc20Key(token, addr)] = new(big.Int).Set(n)
	c.TokenDecimals[token] = decimals
	c.TokenSymbol[token] = symbol
}

// SetReceipt registers a confirmed receipt for hash.
func (c *Client) SetReceipt(hash common.Hash, status uint64, blockNumber int64, gasUsed uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Receipts[hash] = &types.Receipt{
		Status:      status,
		BlockNumber: big.NewInt(blockNumber),
		GasUsed:     gasUsed,
		TxHash:      hash,
	}
}

func erc20Key(token, addr common.Address) string {
	return token.Hex() + ":" + addr.Hex()
}

func (c *Client) bumpNonceFromSigned(signed []byte) {
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(signed); err != nil {
		return
	}
	c.bumpNonceFromTx(tx)
}

func (c *Client) bumpNonceFromTx(tx *types.Transaction) {
	signer := types.LatestSignerForChainID(c.ChainIDV)
	from, err := types.Sender(signer, tx)
	if err != nil {
		return
	}
	if c.Nonces[from] <= tx.Nonce() {
		c.Nonces[from] = tx.Nonce() + 1
	}
}

// Compile-time check that Client implements the interface.
var _ chain.ChainClient = (*Client)(nil)
