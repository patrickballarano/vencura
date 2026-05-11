// Package ethereum implements chain.ChainClient against go-ethereum's ethclient.
//
// Every RPC call is throttled by a token-bucket rate limiter so the Infura
// free tier doesn't 429 mid-demo. The limiter is process-global; for a
// multi-instance deploy you'd switch to per-instance limits and accept that
// the upstream cap is shared.
package ethereum

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"golang.org/x/time/rate"

	"github.com/patrickballarano/vencura/service/internal/chain"
	"github.com/patrickballarano/vencura/service/internal/chain/erc20"
)

// Client wraps an ethclient.Client with a rate limiter and implements chain.ChainClient.
type Client struct {
	rpc *ethclient.Client
	lim *rate.Limiter
}

// New dials the RPC URL and returns a Client. rps caps outbound calls per second.
func New(ctx context.Context, rpcURL string, rps int) (*Client, error) {
	if rps < 1 {
		rps = 1
	}
	rpc, err := ethclient.DialContext(ctx, rpcURL)
	if err != nil {
		return nil, fmt.Errorf("dial %q: %w", rpcURL, err)
	}
	return &Client{
		rpc: rpc,
		lim: rate.NewLimiter(rate.Limit(rps), rps), // burst = rps
	}, nil
}

// Close releases the underlying RPC connection.
func (c *Client) Close() { c.rpc.Close() }

func (c *Client) wait(ctx context.Context) error { return c.lim.Wait(ctx) }

func (c *Client) BalanceNative(ctx context.Context, addr common.Address) (*big.Int, error) {
	if err := c.wait(ctx); err != nil {
		return nil, err
	}
	return c.rpc.BalanceAt(ctx, addr, nil)
}

func (c *Client) ERC20Balance(ctx context.Context, token, addr common.Address) (*big.Int, uint8, string, error) {
	if err := c.wait(ctx); err != nil {
		return nil, 0, "", err
	}
	balData, err := erc20.BalanceOfData(addr)
	if err != nil {
		return nil, 0, "", err
	}
	balRaw, err := c.rpc.CallContract(ctx, ethereum.CallMsg{To: &token, Data: balData}, nil)
	if err != nil {
		return nil, 0, "", fmt.Errorf("balanceOf: %w", err)
	}
	bal, err := erc20.UnpackBalance(balRaw)
	if err != nil {
		return nil, 0, "", err
	}

	if err := c.wait(ctx); err != nil {
		return nil, 0, "", err
	}
	decData, _ := erc20.DecimalsData()
	decRaw, err := c.rpc.CallContract(ctx, ethereum.CallMsg{To: &token, Data: decData}, nil)
	if err != nil {
		return nil, 0, "", fmt.Errorf("decimals: %w", err)
	}
	dec, err := erc20.UnpackDecimals(decRaw)
	if err != nil {
		return nil, 0, "", err
	}

	if err := c.wait(ctx); err != nil {
		return nil, 0, "", err
	}
	symData, _ := erc20.SymbolData()
	symRaw, err := c.rpc.CallContract(ctx, ethereum.CallMsg{To: &token, Data: symData}, nil)
	if err != nil {
		// Some tokens use bytes32 for symbol; treat as best-effort.
		return bal, dec, "?", nil
	}
	sym, err := erc20.UnpackSymbol(symRaw)
	if err != nil {
		return bal, dec, "?", nil
	}
	return bal, dec, sym, nil
}

// ERC20BalanceOnly is balanceOf without the metadata round-trips. Use when
// metadata is already known from an indexer.
func (c *Client) ERC20BalanceOnly(ctx context.Context, token, addr common.Address) (*big.Int, error) {
	if err := c.wait(ctx); err != nil {
		return nil, err
	}
	data, err := erc20.BalanceOfData(addr)
	if err != nil {
		return nil, err
	}
	raw, err := c.rpc.CallContract(ctx, ethereum.CallMsg{To: &token, Data: data}, nil)
	if err != nil {
		return nil, fmt.Errorf("balanceOf: %w", err)
	}
	return erc20.UnpackBalance(raw)
}

// ERC20Decimals is decimals() — single RPC. Used by the amount parser.
func (c *Client) ERC20Decimals(ctx context.Context, token common.Address) (uint8, error) {
	if err := c.wait(ctx); err != nil {
		return 0, err
	}
	data, _ := erc20.DecimalsData()
	raw, err := c.rpc.CallContract(ctx, ethereum.CallMsg{To: &token, Data: data}, nil)
	if err != nil {
		return 0, fmt.Errorf("decimals: %w", err)
	}
	return erc20.UnpackDecimals(raw)
}

func (c *Client) GasParams(ctx context.Context) (chain.GasParams, error) {
	if err := c.wait(ctx); err != nil {
		return chain.GasParams{}, err
	}
	tip, err := c.rpc.SuggestGasTipCap(ctx)
	if err != nil {
		return chain.GasParams{}, fmt.Errorf("suggest tip: %w", err)
	}
	if err := c.wait(ctx); err != nil {
		return chain.GasParams{}, err
	}
	head, err := c.rpc.HeaderByNumber(ctx, nil)
	if err != nil {
		return chain.GasParams{}, fmt.Errorf("head: %w", err)
	}
	if head.BaseFee == nil {
		return chain.GasParams{}, errors.New("chain has no base fee (pre-EIP-1559?)")
	}
	// Headroom for 2x base-fee growth across the next ~6 blocks.
	feeCap := new(big.Int).Mul(head.BaseFee, big.NewInt(2))
	feeCap.Add(feeCap, tip)
	return chain.GasParams{TipCap: tip, FeeCap: feeCap}, nil
}

func (c *Client) PendingNonce(ctx context.Context, from common.Address) (uint64, error) {
	if err := c.wait(ctx); err != nil {
		return 0, err
	}
	return c.rpc.PendingNonceAt(ctx, from)
}

func (c *Client) SendRawTx(ctx context.Context, signed []byte) (common.Hash, error) {
	if err := c.wait(ctx); err != nil {
		return common.Hash{}, err
	}
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(signed); err != nil {
		return common.Hash{}, fmt.Errorf("decode tx: %w", err)
	}
	if err := c.rpc.SendTransaction(ctx, tx); err != nil {
		return common.Hash{}, fmt.Errorf("send: %w", err)
	}
	return tx.Hash(), nil
}

// WaitMined polls eth_getTransactionReceipt until the receipt appears or
// ctx is cancelled.
func (c *Client) WaitMined(ctx context.Context, hash common.Hash) (*types.Receipt, error) {
	const interval = 3 * time.Second
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := c.wait(ctx); err != nil {
			return nil, err
		}
		r, err := c.rpc.TransactionReceipt(ctx, hash)
		if err == nil {
			return r, nil
		}
		if !errors.Is(err, ethereum.NotFound) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func (c *Client) ChainID(ctx context.Context) (*big.Int, error) {
	if err := c.wait(ctx); err != nil {
		return nil, err
	}
	return c.rpc.ChainID(ctx)
}

// Simulate runs eth_call against `to` with `data` from `from`. Used to
// pre-flight ERC-20 memo sends (trailing-bytes appended after the standard
// transfer calldata) so a non-conformant token's revert is caught before
// we sign and broadcast.
func (c *Client) Simulate(ctx context.Context, from, to common.Address, value *big.Int, data []byte) error {
	if err := c.wait(ctx); err != nil {
		return err
	}
	msg := ethereum.CallMsg{From: from, To: &to, Value: value, Data: data}
	if _, err := c.rpc.CallContract(ctx, msg, nil); err != nil {
		return err
	}
	return nil
}

// Compile-time check.
var _ chain.ChainClient = (*Client)(nil)
