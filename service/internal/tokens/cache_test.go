package tokens_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/tokens"
)

type counting struct {
	calls atomic.Int32
	out   []tokens.Token
	err   error
}

func (c *counting) DetectedTokens(_ context.Context, _ common.Address) ([]tokens.Token, error) {
	c.calls.Add(1)
	if c.err != nil {
		return nil, c.err
	}
	return c.out, nil
}

func TestCache_HitsAndExpires(t *testing.T) {
	inner := &counting{out: []tokens.Token{
		{Address: common.HexToAddress("0x1"), Symbol: "USDC"},
	}}
	c := tokens.NewCache(inner, 50*time.Millisecond)

	addr := common.HexToAddress("0xa")
	for i := 0; i < 5; i++ {
		got, err := c.DetectedTokens(context.Background(), addr)
		require.NoError(t, err)
		require.Len(t, got, 1)
	}
	require.EqualValues(t, 1, inner.calls.Load(), "should be served from cache")

	time.Sleep(60 * time.Millisecond)
	_, _ = c.DetectedTokens(context.Background(), addr)
	require.EqualValues(t, 2, inner.calls.Load(), "expired entry refetched")
}

func TestCache_PerAddressIsolation(t *testing.T) {
	inner := &counting{out: []tokens.Token{}}
	c := tokens.NewCache(inner, time.Hour)

	_, _ = c.DetectedTokens(context.Background(), common.HexToAddress("0x1"))
	_, _ = c.DetectedTokens(context.Background(), common.HexToAddress("0x2"))
	require.EqualValues(t, 2, inner.calls.Load())

	_, _ = c.DetectedTokens(context.Background(), common.HexToAddress("0x1"))
	require.EqualValues(t, 2, inner.calls.Load(), "0x1 should still be cached")
}

func TestCache_DisabledWhenTTLZero(t *testing.T) {
	inner := &counting{out: nil}
	c := tokens.NewCache(inner, 0)

	for i := 0; i < 3; i++ {
		_, _ = c.DetectedTokens(context.Background(), common.HexToAddress("0x1"))
	}
	require.EqualValues(t, 3, inner.calls.Load(), "TTL=0 means no caching")
}

func TestCache_ErrorsNotCached(t *testing.T) {
	inner := &counting{err: errors.New("transport")}
	c := tokens.NewCache(inner, time.Hour)

	for i := 0; i < 3; i++ {
		_, err := c.DetectedTokens(context.Background(), common.HexToAddress("0x1"))
		require.Error(t, err)
	}
	require.EqualValues(t, 3, inner.calls.Load(), "errors must not be cached")
}

func TestCache_CallerCannotMutateCachedSlice(t *testing.T) {
	inner := &counting{out: []tokens.Token{
		{Address: common.HexToAddress("0x1"), Symbol: "USDC"},
	}}
	c := tokens.NewCache(inner, time.Hour)

	first, _ := c.DetectedTokens(context.Background(), common.HexToAddress("0xa"))
	first[0].Symbol = "MUTATED"

	second, _ := c.DetectedTokens(context.Background(), common.HexToAddress("0xa"))
	require.Equal(t, "USDC", second[0].Symbol)
}

func TestNoopDetector_AlwaysEmpty(t *testing.T) {
	got, err := tokens.NoopDetector{}.DetectedTokens(context.Background(), common.Address{})
	require.NoError(t, err)
	require.Empty(t, got)
}
