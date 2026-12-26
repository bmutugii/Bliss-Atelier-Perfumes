package catalog

import (
	"context"
	"testing"
	"time"
)

func TestMemoryCache_HitMissExpiryAndClone(t *testing.T) {
	ctx := context.Background()
	cache := NewMemoryCache(40 * time.Millisecond)

	got, err := cache.Get(ctx)
	if err != nil || got != nil {
		t.Fatalf("expected cache miss on empty cache, got %v err=%v", got, err)
	}

	input := []Product{{ID: "p1", Name: "Oud Royale", PriceKes: 2500, Stock: 5, Available: true}}
	if err := cache.Set(ctx, input); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	input[0].Name = "Mutated Caller Slice"

	got, err = cache.Get(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "Oud Royale" {
		t.Fatalf("expected isolated cached copy, got %+v err=%v", got, err)
	}
	got[0].Name = "Mutated Reader Slice"

	gotAgain, err := cache.Get(ctx)
	if err != nil || len(gotAgain) != 1 || gotAgain[0].Name != "Oud Royale" {
		t.Fatalf("expected cache unaffected by reader mutation, got %+v err=%v", gotAgain, err)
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
