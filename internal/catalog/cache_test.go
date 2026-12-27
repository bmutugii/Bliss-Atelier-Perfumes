package catalog

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/database"
)

func TestMemoryCache_HitMissExpiryAndClone(t *testing.T) {
	ctx := context.Background()
	cache := NewMemoryCache(40 * time.Millisecond)

	got, err := cache.Get(ctx)
	if err != nil || got != nil {
		t.Fatalf("expected cache miss on empty cache, got %v err=%v", got, err)
	}

	input := []Product{{
		ID:        "p1",
		Name:      "Oud Royale",
		Images:    []string{"/img/oud-1.jpg", "/img/oud-2.jpg"},
		PriceKes:  2500,
		Stock:     5,
		Available: true,
	}}
	if err := cache.Set(ctx, input); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	input[0].Name = "Mutated Caller Slice"
	input[0].Images[0] = "/img/mutated-caller.jpg"

	got, err = cache.Get(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "Oud Royale" {
		t.Fatalf("expected isolated cached copy, got %+v err=%v", got, err)
	}
	if len(got[0].Images) != 2 || got[0].Images[0] != "/img/oud-1.jpg" {
		t.Fatalf("expected isolated cached Images slice after caller mutation, got %+v", got[0].Images)
	}
	got[0].Name = "Mutated Reader Slice"
	got[0].Images[0] = "/img/mutated-reader.jpg"

	gotAgain, err := cache.Get(ctx)
	if err != nil || len(gotAgain) != 1 || gotAgain[0].Name != "Oud Royale" {
		t.Fatalf("expected cache unaffected by reader mutation, got %+v err=%v", gotAgain, err)
	}
	if len(gotAgain[0].Images) != 2 || gotAgain[0].Images[0] != "/img/oud-1.jpg" {
		t.Fatalf("expected cached Images slice unaffected by reader mutation, got %+v", gotAgain[0].Images)
	}

	time.Sleep(60 * time.Millisecond)
	expired, err := cache.Get(ctx)
	if err != nil || expired != nil {
		t.Fatalf("expected cache miss after TTL expiry, got %+v err=%v", expired, err)
	}
}

func TestMemoryCache_InvalidateAndVersionedWrite(t *testing.T) {
	ctx := context.Background()
	cache := NewMemoryCache(time.Minute)

	v0 := cache.Version(ctx)
	if err := cache.Invalidate(ctx); err != nil {
		t.Fatalf("Invalidate failed: %v", err)
	}
	v1 := cache.Version(ctx)
	if v1 == v0 {
		t.Fatalf("expected version to advance on invalidate: v0=%s v1=%s", v0, v1)
	}

	stale := []Product{{ID: "p-stale", Stock: 10}}
	if err := cache.SetVersioned(ctx, stale, v0); err != nil {
		t.Fatalf("SetVersioned with stale version failed: %v", err)
	}
	got, err := cache.Get(ctx)
	if err != nil || got != nil {
		t.Fatalf("expected stale SetVersioned write to be rejected, got %+v err=%v", got, err)
	}

	fresh := []Product{{ID: "p-fresh", Stock: 9}}
	if err := cache.SetVersioned(ctx, fresh, v1); err != nil {
		t.Fatalf("SetVersioned with current version failed: %v", err)
	}
	got, err = cache.Get(ctx)
	if err != nil || len(got) != 1 || got[0].ID != "p-fresh" {
		t.Fatalf("expected fresh SetVersioned write to be stored, got %+v err=%v", got, err)
	}

	if err := cache.Invalidate(ctx); err != nil {
		t.Fatalf("second Invalidate failed: %v", err)
	}
	got, err = cache.Get(ctx)
	if err != nil || got != nil {
		t.Fatalf("expected cache miss after Invalidate, got %+v err=%v", got, err)
	}
}

func TestSharedMemoryCache_CrossProcessInvalidationViaPostgresNotify(t *testing.T) {
	dbURL := os.Getenv("GO_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("GO_TEST_DATABASE_URL not set; skipping PostgreSQL NOTIFY invalidation test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	apiPool, err := database.Open(ctx, dbURL, 4, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to open api pool: %v", err)
	}
	defer apiPool.Close()

	workerPool, err := database.Open(ctx, dbURL, 2, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to open worker pool: %v", err)
	}
	defer workerPool.Close()

	apiCache := NewSharedMemoryCache(apiPool, 5*time.Minute)
	workerCache := NewSharedMemoryCache(workerPool, 5*time.Minute)

	listenerCtx, stopListener := context.WithCancel(ctx)
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiCache.listenLoop(listenerCtx, ready)
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PostgreSQL LISTEN channel")
	}

	if err := apiCache.Set(ctx, []Product{{ID: "p1", Name: "Amber", Stock: 0, Available: false}}); err != nil {
		t.Fatalf("apiCache.Set failed: %v", err)
	}
	beforeVer := apiCache.Version(ctx)

	if err := workerCache.Invalidate(ctx); err != nil {
		t.Fatalf("workerCache.Invalidate failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := apiCache.Get(ctx)
		if got == nil && apiCache.Version(ctx) != beforeVer {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	got, err := apiCache.Get(ctx)
	if err != nil || got != nil {
		t.Fatalf("expected apiCache to be invalidated by worker NOTIFY, got %+v err=%v", got, err)
	}
	if apiCache.Version(ctx) == beforeVer {
		t.Fatalf("expected apiCache version to advance after worker NOTIFY, stayed at %s", beforeVer)
	}

	stopListener()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for invalidation listener shutdown")
	}
}

type countingProductReader struct {
	calls    atomic.Int32
	delay    time.Duration
	products []Product
}

func (c *countingProductReader) Products(ctx context.Context) ([]Product, error) {
	c.calls.Add(1)
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return cloneProducts(c.products), nil
}

func TestCachedReader_SingleflightHitAndInvalidation(t *testing.T) {
	ctx := context.Background()
	store := &countingProductReader{
		delay: 30 * time.Millisecond,
		products: []Product{{
			ID:        "p1",
			Name:      "Amber Oud",
			Images:    []string{"/img/amber.jpg"},
			PriceKes:  2500,
			Available: true,
			Stock:     5,
		}},
	}
	cache := NewMemoryCache(time.Minute)
	reader := NewCachedReader(store, cache, 5*time.Second)

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := reader.Products(ctx)
			if err != nil {
				errs <- err
				return
			}
			if len(got) != 1 || got[0].ID != "p1" {
				errs <- context.DeadlineExceeded
				return
			}
			got[0].Images[0] = "/img/mutated.jpg"
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent CachedReader.Products failed: %v", err)
	}
	if got := store.calls.Load(); got != 1 {
		t.Fatalf("expected 1 backend call during concurrent cold miss, got %d", got)
	}

	got, err := reader.Products(ctx)
	if err != nil || len(got) != 1 || got[0].Images[0] != "/img/amber.jpg" {
		t.Fatalf("expected warm isolated cache hit, got %+v err=%v", got, err)
	}
	if calls := store.calls.Load(); calls != 1 {
		t.Fatalf("expected warm hit to avoid backend, got %d calls", calls)
	}

	if err := cache.Invalidate(ctx); err != nil {
		t.Fatalf("Invalidate failed: %v", err)
	}
	if _, err := reader.Products(ctx); err != nil {
		t.Fatalf("post-invalidation read failed: %v", err)
	}
	if calls := store.calls.Load(); calls != 2 {
		t.Fatalf("expected backend refresh after invalidation, got %d calls", calls)
	}

	uncached := NewCachedReader(store, nil, 5*time.Second)
	if _, err := uncached.Products(ctx); err != nil {
		t.Fatalf("uncached read failed: %v", err)
	}
	if calls := store.calls.Load(); calls != 3 {
		t.Fatalf("expected nil-cache reader to delegate directly, got %d calls", calls)
	}
}
