package tokens

import (
	"context"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// Cache wraps any Detector with a per-address TTL cache. Fresh look-ups call
// the inner Detector; subsequent calls within the TTL return the cached set
// without an HTTP round-trip.
//
// Single-flight isn't worth it here: at worst, two parallel cache misses both
// hit Etherscan and write the same result back. The work is idempotent.
type Cache struct {
	inner Detector
	ttl   time.Duration
	now   func() time.Time
	mu    sync.Mutex
	store map[common.Address]cacheEntry
}

type cacheEntry struct {
	tokens   []Token
	cachedAt time.Time
}

// NewCache wraps inner with a TTL cache. ttl <= 0 disables caching (every
// call hits inner).
func NewCache(inner Detector, ttl time.Duration) *Cache {
	return &Cache{
		inner: inner,
		ttl:   ttl,
		now:   time.Now,
		store: map[common.Address]cacheEntry{},
	}
}

func (c *Cache) DetectedTokens(ctx context.Context, addr common.Address) ([]Token, error) {
	if c.ttl > 0 {
		if hit, ok := c.lookup(addr); ok {
			return hit, nil
		}
	}
	tokens, err := c.inner.DetectedTokens(ctx, addr)
	if err != nil {
		return nil, err
	}
	if c.ttl > 0 {
		c.store[addr] = cacheEntry{} // pre-flight; replaced below under lock
		c.set(addr, tokens)
	}
	return tokens, nil
}

func (c *Cache) lookup(addr common.Address) ([]Token, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.store[addr]
	if !ok {
		return nil, false
	}
	if c.now().Sub(entry.cachedAt) > c.ttl {
		return nil, false
	}
	// Return a defensive copy so callers can't mutate the cached slice.
	out := make([]Token, len(entry.tokens))
	copy(out, entry.tokens)
	return out, true
}

func (c *Cache) set(addr common.Address, tokens []Token) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := make([]Token, len(tokens))
	copy(stored, tokens)
	c.store[addr] = cacheEntry{tokens: stored, cachedAt: c.now()}
}

// Invalidate drops the cached entry for addr so the next DetectedTokens
// call will hit the inner Detector. Used by the SPA's "refresh" button so
// users can force a re-detect after a deposit lands.
func (c *Cache) Invalidate(addr common.Address) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.store, addr)
}

// Compile-time interface check.
var _ Detector = (*Cache)(nil)
