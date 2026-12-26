package catalog

import (
	"context"
	"strconv"
	"sync"
	"time"
)

type MemoryCache struct {
	mu         sync.RWMutex
	defaultTTL time.Duration
	products   []Product
	hasEntry   bool
	expiresAt  time.Time
	version    uint64
}

func NewMemoryCache(ttl time.Duration) *MemoryCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &MemoryCache{
		defaultTTL: ttl,
	}
}

func cloneProducts(products []Product) []Product {
	if products == nil {
		return nil
	}
	cp := make([]Product, len(products))
	copy(cp, products)
	return cp
}

func (c *MemoryCache) Get(_ context.Context) ([]Product, error) {
	if c == nil {
		return nil, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.hasEntry || time.Now().After(c.expiresAt) {
		return nil, nil
	}
	return cloneProducts(c.products), nil
}

func (c *MemoryCache) Version(_ context.Context) string {
	if c == nil {
		return "0"
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strconv.FormatUint(c.version, 10)
}

func (c *MemoryCache) Set(ctx context.Context, products []Product, ttl ...time.Duration) error {
	if c == nil {
		return nil
	}
	effectiveTTL := c.defaultTTL
	if len(ttl) > 0 && ttl[0] > 0 {
		effectiveTTL = ttl[0]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.products = cloneProducts(products)
	c.hasEntry = true
	c.expiresAt = time.Now().Add(effectiveTTL)
	return nil
}

func (c *MemoryCache) SetVersioned(_ context.Context, products []Product, expectedVersion string, ttl ...time.Duration) error {
	if c == nil {
		return nil
	}
	effectiveTTL := c.defaultTTL
	if len(ttl) > 0 && ttl[0] > 0 {
		effectiveTTL = ttl[0]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if expectedVersion != "" && strconv.FormatUint(c.version, 10) != expectedVersion {
		return nil
	}
	c.products = cloneProducts(products)
	c.hasEntry = true
	c.expiresAt = time.Now().Add(effectiveTTL)
	return nil
}

func (c *MemoryCache) Invalidate(_ context.Context) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.products = nil
	c.hasEntry = false
	c.expiresAt = time.Time{}
	c.version++
	return nil
}
