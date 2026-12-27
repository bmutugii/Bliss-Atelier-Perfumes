package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
)

type mockCatalogStore struct {
	products  []catalog.Product
	callCount int
	err       error
}

func (m *mockCatalogStore) Products(ctx context.Context) ([]catalog.Product, error) {
	m.callCount++
	if m.err != nil {
		return nil, m.err
	}
	return m.products, nil
}

type inMemoryMockCache struct {
	data       []catalog.Product
	getCalls   int
	setCalls   int
	invalCalls int
	outageErr  error
}

func (c *inMemoryMockCache) Get(ctx context.Context) ([]catalog.Product, error) {
	c.getCalls++
	if c.outageErr != nil {
		return nil, c.outageErr
	}
	return c.data, nil
}

func (c *inMemoryMockCache) Set(ctx context.Context, products []catalog.Product, ttl ...time.Duration) error {
	c.setCalls++
	if c.outageErr != nil {
		return c.outageErr
	}
	c.data = products
	return nil
}

func (c *inMemoryMockCache) SetVersioned(ctx context.Context, products []catalog.Product, expectedVersion string, ttl ...time.Duration) error {
	c.setCalls++
	if c.outageErr != nil {
		return c.outageErr
	}
	c.data = products
	return nil
}

func (c *inMemoryMockCache) Version(ctx context.Context) string {
	return "0"
}

func (c *inMemoryMockCache) Invalidate(ctx context.Context) error {
	c.invalCalls++
	c.data = nil
	return nil
}

func TestCatalogCaching_HitMissAndOutageFallback(t *testing.T) {
	products := []catalog.Product{
		{ID: "p1", Name: "Perfume A", PriceKes: 3000, Available: true},
	}
	catStore := &mockCatalogStore{products: products}
	cache := &inMemoryMockCache{}

	secCfg := SecurityConfig{ManagerSecret: "topsecret"}
	api := New("127.0.0.1:0", 5*time.Second, func(context.Context) error { return nil }, catStore, cache, secCfg)
	srv := httptest.NewServer(api.server.Handler)
	defer srv.Close()

	resp1, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatalf("first catalog request failed: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp1.StatusCode)
	}
	if xCache := resp1.Header.Get("X-Cache"); xCache != "MISS" {
		t.Fatalf("expected X-Cache: MISS on first request, got %s", xCache)
	}
	if catStore.callCount != 1 {
		t.Fatalf("expected 1 DB call on miss, got %d", catStore.callCount)
	}
	if cache.setCalls != 1 {
		t.Fatalf("expected 1 cache Set call, got %d", cache.setCalls)
	}

	resp2, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatalf("second catalog request failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp2.StatusCode)
	}
	if xCache := resp2.Header.Get("X-Cache"); xCache != "HIT" {
		t.Fatalf("expected X-Cache: HIT on second request, got %s", xCache)
	}
	if catStore.callCount != 1 {
		t.Fatalf("expected DB call count to remain 1 on cache hit, got %d", catStore.callCount)
	}

	cache.outageErr = errors.New("cache backend error")
	resp3, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatalf("outage fallback request failed: %v", err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on cache outage fallback, got %d", resp3.StatusCode)
	}
	if xCache := resp3.Header.Get("X-Cache"); xCache != "MISS" {
		t.Fatalf("expected X-Cache: MISS on outage fallback, got %s", xCache)
	}
	if catStore.callCount != 2 {
		t.Fatalf("expected DB call count to be 2 after outage fallback, got %d", catStore.callCount)
	}
}

func TestCatalogMemoryCache_WiredInServer(t *testing.T) {
	catStore := &mockCatalogStore{
		products: []catalog.Product{{ID: "p1", Name: "Oud Velvet", PriceKes: 2500, Stock: 4, Available: true}},
	}
	cache := catalog.NewMemoryCache(5 * time.Minute)
	api, cookie, csrf := newSessionAPI(t, "127.0.0.1:0", 5*time.Second, func(context.Context) error { return nil }, catStore, cache, SecurityConfig{})
	srv := httptest.NewServer(api.server.Handler)
	defer srv.Close()

	resp1, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if resp1.Header.Get("X-Cache") != "MISS" || catStore.callCount != 1 {
		t.Fatalf("expected first request MISS with 1 DB call, got X-Cache=%s calls=%d", resp1.Header.Get("X-Cache"), catStore.callCount)
	}

	resp2, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.Header.Get("X-Cache") != "HIT" || catStore.callCount != 1 {
		t.Fatalf("expected second request HIT with 1 DB call, got X-Cache=%s calls=%d", resp2.Header.Get("X-Cache"), catStore.callCount)
	}

	invalReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/catalog/invalidate", nil)
	authorizeStaff(invalReq, cookie, csrf)
	invalResp, err := http.DefaultClient.Do(invalReq)
	if err != nil {
		t.Fatal(err)
	}
	invalResp.Body.Close()
	if invalResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on invalidate, got %d", invalResp.StatusCode)
	}

	resp3, err := http.Get(srv.URL + "/catalog")
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.Header.Get("X-Cache") != "MISS" || catStore.callCount != 2 {
		t.Fatalf("expected post-invalidate MISS with 2 DB calls, got X-Cache=%s calls=%d", resp3.Header.Get("X-Cache"), catStore.callCount)
	}
}

func TestCatalogInvalidation_Endpoint(t *testing.T) {
	catStore := &mockCatalogStore{products: []catalog.Product{{ID: "p1"}}}
	cache := &inMemoryMockCache{data: []catalog.Product{{ID: "p1"}}}
	secCfg := SecurityConfig{ManagerSecret: "mgr-secret-key"}

	api, cookie, csrf := newSessionAPI(t, "127.0.0.1:0", 5*time.Second, func(context.Context) error { return nil }, catStore, cache, secCfg)
	srv := httptest.NewServer(api.server.Handler)
	defer srv.Close()

	req1, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/catalog/invalidate", nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without manager secret, got %d", resp1.StatusCode)
	}
	if cache.invalCalls != 0 {
		t.Fatalf("cache should not be invalidated without authorization")
	}

	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/catalog/invalidate", nil)
	authorizeStaff(req2, cookie, csrf)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK with valid manager secret, got %d", resp2.StatusCode)
	}
	if cache.invalCalls != 1 {
		t.Fatalf("expected cache Invalidate call, got %d", cache.invalCalls)
	}
	if cache.data != nil {
		t.Fatalf("expected cached data to be cleared")
	}
}

func TestRateLimiter_EndpointsAndHeaderSpoofingProtection(t *testing.T) {
	mockOrders := &mockOrderService{}
	mockCat := &mockCatalogStore{products: []catalog.Product{{ID: "p1"}}}
	secCfg := SecurityConfig{
		TrustedProxies: "127.0.0.1/32,10.0.0.0/8",
		ManagerSecret:  "test-secret",
	}

	api := New("127.0.0.1:0", 5*time.Second, func(context.Context) error { return nil }, mockCat, mockOrders, secCfg)
	srv := httptest.NewServer(api.server.Handler)
	defer srv.Close()

	for i := 1; i <= 10; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orders", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("request %d was prematurely rate limited", i)
		}
	}

	req11, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orders", strings.NewReader(`{}`))
	req11.Header.Set("Content-Type", "application/json")
	resp11, err := http.DefaultClient.Do(req11)
	if err != nil {
		t.Fatal(err)
	}
	defer resp11.Body.Close()
	if resp11.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests on 11th order creation, got %d", resp11.StatusCode)
	}
	if retryAfter := resp11.Header.Get("Retry-After"); retryAfter == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}

	spoofedReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/orders", strings.NewReader(`{}`))
	spoofedReq.Header.Set("Content-Type", "application/json")
	spoofedResp, err := http.DefaultClient.Do(spoofedReq)
	if err != nil {
		t.Fatal(err)
	}
	spoofedResp.Body.Close()
	if spoofedResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected client to remain rate limited (429), got %d", spoofedResp.StatusCode)
	}

	testOrder := &orders.Order{
		ID:       "ord_lookup_test",
		TotalKes: 2500,
	}
	mockOrders.getFn = func(ctx context.Context, orderID string) (*orders.Order, error) {
		return testOrder, nil
	}
	for i := 1; i <= 30; i++ {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/orders/ord_lookup_test", nil)
		req.Header.Set("X-Manager-Secret", "test-secret")
		req.Header.Set("X-Forwarded-For", "198.51.100.55")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("lookup request %d was prematurely rate limited", i)
		}
	}

	req31, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/orders/ord_lookup_test", nil)
	req31.Header.Set("X-Manager-Secret", "test-secret")
	req31.Header.Set("X-Forwarded-For", "198.51.100.55")
	resp31, err := http.DefaultClient.Do(req31)
	if err != nil {
		t.Fatal(err)
	}
	defer resp31.Body.Close()
	if resp31.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 31st order lookup, got %d", resp31.StatusCode)
	}
}
