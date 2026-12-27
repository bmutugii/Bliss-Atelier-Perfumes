package catalog

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const catalogInvalidationChannel = "bliss_catalog_invalidate"

type MemoryCache struct {
	mu         sync.RWMutex
	pool       *pgxpool.Pool
	defaultTTL time.Duration
	products   []Product
	hasEntry   bool
	expiresAt  time.Time
	version    uint64
}

func NewMemoryCache(ttl time.Duration) *MemoryCache {
	return NewSharedMemoryCache(nil, ttl)
}

func NewSharedMemoryCache(pool *pgxpool.Pool, ttl time.Duration) *MemoryCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &MemoryCache{
		pool:       pool,
		defaultTTL: ttl,
	}
}

func cloneProducts(products []Product) []Product {
	if products == nil {
		return nil
	}
	cp := make([]Product, len(products))
	for i, p := range products {
		if p.Images != nil {
			imgs := make([]string, len(p.Images))
			copy(imgs, p.Images)
			p.Images = imgs
		}
		cp[i] = p
	}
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

func (c *MemoryCache) Set(_ context.Context, products []Product, ttl ...time.Duration) error {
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

func (c *MemoryCache) invalidateLocal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.products = nil
	c.hasEntry = false
	c.expiresAt = time.Time{}
	c.version++
}

func (c *MemoryCache) Invalidate(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.invalidateLocal()
	if c.pool == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := c.pool.Exec(ctx, "SELECT pg_notify($1, '')", catalogInvalidationChannel)
	return err
}

func (c *MemoryCache) StartInvalidationListener(ctx context.Context) {
	c.listenLoop(ctx, nil)
}

func (c *MemoryCache) listenLoop(ctx context.Context, ready chan<- struct{}) {
	if c == nil || c.pool == nil {
		return
	}
	notifiedReady := false
	backoff := 250 * time.Millisecond
	const maxBackoff = 5 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		err := c.listenOnce(ctx, func() {
			c.invalidateLocal()
			backoff = 250 * time.Millisecond
			if ready != nil && !notifiedReady {
				notifiedReady = true
				close(ready)
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (c *MemoryCache) listenOnce(ctx context.Context, onListening func()) error {
	conn, err := c.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		unlistenCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = conn.Exec(unlistenCtx, "UNLISTEN "+catalogInvalidationChannel)
		cancel()
		conn.Release()
	}()

	if _, err := conn.Exec(ctx, "LISTEN "+catalogInvalidationChannel); err != nil {
		return err
	}
	if onListening != nil {
		onListening()
	}

	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return err
		}
		c.invalidateLocal()
	}
}

type ProductReader interface {
	Products(context.Context) ([]Product, error)
}

type ProductCache interface {
	Get(context.Context) ([]Product, error)
	Version(context.Context) string
	SetVersioned(context.Context, []Product, string, ...time.Duration) error
}

type inflightFetch struct {
	done     chan struct{}
	products []Product
	err      error
}

type CachedReader struct {
	store    ProductReader
	cache    ProductCache
	timeout  time.Duration
	mu       sync.Mutex
	inflight *inflightFetch
}

func NewCachedReader(store ProductReader, cache ProductCache, timeout time.Duration) *CachedReader {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &CachedReader{
		store:   store,
		cache:   cache,
		timeout: timeout,
	}
}

func (r *CachedReader) Products(ctx context.Context) ([]Product, error) {
	if r == nil || r.store == nil {
		return nil, errors.New("catalog unavailable")
	}
	if r.cache == nil {
		return r.store.Products(ctx)
	}
	if cached, err := r.cache.Get(ctx); err == nil && len(cached) > 0 {
		return cached, nil
	}

	r.mu.Lock()
	call := r.inflight
	leader := false
	if call == nil {
		call = &inflightFetch{done: make(chan struct{})}
		r.inflight = call
		leader = true
	}
	r.mu.Unlock()

	if leader {
		go func() {
			fetchCtx, cancel := context.WithTimeout(context.Background(), r.timeout)
			defer cancel()
			ver := r.cache.Version(fetchCtx)
			products, err := r.store.Products(fetchCtx)
			if err == nil && len(products) > 0 {
				_ = r.cache.SetVersioned(fetchCtx, products, ver)
			}
			call.products = products
			call.err = err
			r.mu.Lock()
			if r.inflight == call {
				r.inflight = nil
			}
			r.mu.Unlock()
			close(call.done)
		}()
	}

	select {
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return cloneProducts(call.products), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
