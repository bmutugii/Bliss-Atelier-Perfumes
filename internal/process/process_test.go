package process

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/httpapi"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/web"
)

type mockCatalog struct {
	products []catalog.Product
	err      error
	calls    int
}

func (m *mockCatalog) Products(context.Context) ([]catalog.Product, error) {
	m.calls++
	return m.products, m.err
}

func TestConfigFailsWithoutSecretDisclosure(t *testing.T) {
	for _, command := range []string{"app", "migrate"} {
		var log bytes.Buffer
		code := Run(context.Background(), command, nil, func(k string) string {
			if k == "GO_DATABASE_URL" {
				return "postgres://user:SENTINEL_SECRET@%bad/db"
			}
			return ""
		}, &log)
		if code != 1 || strings.Contains(log.String(), "SENTINEL_SECRET") || !strings.Contains(log.String(), "GO_DATABASE_URL") {
			t.Fatalf("unsafe failure: %d %s", code, &log)
		}
	}
}

func TestMigrationCommandValidation(t *testing.T) {
	for _, args := range [][]string{nil, {"down"}, {"force"}, {"up", "extra"}, {"init"}, {"adopt-legacy"}, {"up"}, {"status"}, {"deploy"}} {
		var log bytes.Buffer
		if Run(context.Background(), "migrate", args, func(string) string { return "" }, &log) != 1 {
			t.Fatal("invalid command or missing database accepted")
		}
		if !strings.Contains(log.String(), "usage:") && !strings.Contains(log.String(), "GO_DATABASE_URL is required") {
			t.Fatal(log.String())
		}
	}
}

func TestAppCancellation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var log bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(ctx, "app", nil, func(k string) string {
			if k == "GO_HTTP_ADDR" {
				return addr
			}
			return ""
		}, &log)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(log.String(), "http_stopped") {
			t.Fatalf("expected clean app shutdown, code=%d log=%s", code, log.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for app shutdown")
	}
}

func TestUnifiedHandler_WebAndAPIRoutes(t *testing.T) {
	store := &mockCatalog{
		products: []catalog.Product{
			{ID: "p1", Slug: "ssr-perfume", Name: "SSR Perfume", PriceKes: 2500, Available: true, Stock: 3, Images: []string{"img/test.jpeg"}},
		},
	}
	var pingErr error
	api := httpapi.New("127.0.0.1:0", 5*time.Second, func(context.Context) error { return pingErr }, store)
	h := buildUnifiedHandler(api.Handler(), store, web.SEOOptions{})

	tests := []struct {
		name             string
		method           string
		path             string
		wantStatus       int
		wantBody         string
		wantCacheControl string
		wantNoIndex      bool
	}{
		{"root SSR", http.MethodGet, "/", 200, "SSR Perfume", "no-store", false},
		{"index alias", http.MethodGet, "/index.html", 200, "Bliss Atelier Perfumes", "no-store", false},
		{"cart", http.MethodGet, "/cart", 200, "Your Cart", "no-store", false},
		{"cart alias", http.MethodGet, "/cart.html", 200, "Your Cart", "no-store", false},
		{"checkout", http.MethodGet, "/checkout", 200, "Checkout", "no-store", false},
		{"checkout alias", http.MethodGet, "/checkout.html", 200, `meta name="api-base-url"`, "no-store", false},
		{"static asset", http.MethodGet, "/static/style.css", 200, "", "", false},
		{"root asset alias", http.MethodGet, "/checkout.js", 200, "", "", false},
		{"health live", http.MethodGet, "/health/live", 200, `"status":"alive"`, "no-store", true},
		{"api health live", http.MethodGet, "/api/health/live", 200, `"status":"alive"`, "no-store", true},
		{"health ready", http.MethodGet, "/health/ready", 200, `"status":"ready"`, "no-store", true},
		{"api health ready", http.MethodGet, "/api/health/ready", 200, `"status":"ready"`, "no-store", true},
		{"api catalog", http.MethodGet, "/api/catalog", 200, "SSR Perfume", "no-store", true},
		{"metrics not publicly exposed", http.MethodGet, "/metrics", 404, "", "", false},
		{"not found", http.MethodGet, "/unknown-page-not-found", 404, "", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("path %s: expected %d, got %d", tt.path, tt.wantStatus, rec.Code)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("path %s: missing X-Content-Type-Options: nosniff", tt.path)
			}
			if tt.wantNoIndex && rec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
				t.Fatalf("path %s: expected X-Robots-Tag noindex, nofollow, got %q", tt.path, rec.Header().Get("X-Robots-Tag"))
			}
			if tt.wantCacheControl != "" {
				if got := rec.Header().Get("Cache-Control"); got != tt.wantCacheControl {
					t.Fatalf("path %s: expected Cache-Control %q, got %q", tt.path, tt.wantCacheControl, got)
				}
			}
			if tt.wantBody != "" && !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("path %s: expected body containing %q, got %q", tt.path, tt.wantBody, rec.Body.String())
			}
		})
	}

	pingErr = errors.New("schema mismatch")
	recUnready := httptest.NewRecorder()
	h.ServeHTTP(recUnready, httptest.NewRequest(http.MethodGet, "/api/health/ready", nil))
	if recUnready.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when readiness ping fails, got %d", recUnready.Code)
	}
	recLive := httptest.NewRecorder()
	h.ServeHTTP(recLive, httptest.NewRequest(http.MethodGet, "/api/health/live", nil))
	if recLive.Code != http.StatusOK {
		t.Fatalf("expected 200 on liveness even when unready, got %d", recLive.Code)
	}
}

func TestRunProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	if code := RunProbe(nil); code != 1 {
		t.Fatalf("expected exit code 1 with missing URL, got %d", code)
	}
	if code := RunProbe([]string{srv.URL + "/ok"}); code != 0 {
		t.Fatalf("expected exit code 0 for 200 OK, got %d", code)
	}
	if code := RunProbe([]string{srv.URL + "/redirect"}); code != 1 {
		t.Fatalf("expected exit code 1 for redirect, got %d", code)
	}
	if code := RunProbe([]string{srv.URL + "/fail"}); code != 1 {
		t.Fatalf("expected exit code 1 for 503, got %d", code)
	}
}

type mockRetentionStore struct {
	summary orders.RetentionSummary
	err     error
}

func (m mockRetentionStore) ApplyRetentionPolicy(context.Context, time.Time) (orders.RetentionSummary, error) {
	return m.summary, m.err
}

func TestRunRetentionSweep(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	runRetentionSweep(context.Background(), mockRetentionStore{
		summary: orders.RetentionSummary{OrdersScrubbed: 2, AttemptsScrubbed: 3, ExceptionsScrubbed: 1},
	}, logger)
	if !strings.Contains(log.String(), "retention_sweep_completed") {
		t.Fatalf("expected retention_sweep_completed log, got: %s", log.String())
	}

	log.Reset()
	runRetentionSweep(context.Background(), mockRetentionStore{err: errors.New("db down")}, logger)
	if !strings.Contains(log.String(), "retention_sweep_failed") {
		t.Fatalf("expected retention_sweep_failed log, got: %s", log.String())
	}
}

type mockAnalyticsBackfiller struct {
	attempts        int
	failUntil       int
	backfilledCount int64
	err             error
}

func (m *mockAnalyticsBackfiller) BackfillToOutbox(context.Context) (int64, error) {
	m.attempts++
	if m.attempts <= m.failUntil {
		return 0, m.err
	}
	return m.backfilledCount, nil
}

func TestRunAnalyticsBackfillWithRetry(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	mock := &mockAnalyticsBackfiller{
		failUntil:       2,
		backfilledCount: 4,
		err:             errors.New("transient db timeout"),
	}

	runAnalyticsBackfillWithRetry(context.Background(), mock, time.Second, 5*time.Millisecond, 10*time.Millisecond, logger)

	if mock.attempts != 3 {
		t.Fatalf("expected 3 backfill attempts, got %d", mock.attempts)
	}
	if !strings.Contains(log.String(), "analytics_backfill_failed") {
		t.Fatalf("expected analytics_backfill_failed log, got: %s", log.String())
	}
	if !strings.Contains(log.String(), "analytics_backfill_enqueued") {
		t.Fatalf("expected analytics_backfill_enqueued log, got: %s", log.String())
	}
}

func TestRunAnalyticsBackfillWithRetry_StopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	mock := &mockAnalyticsBackfiller{
		failUntil: 100,
		err:       errors.New("db unavailable"),
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runAnalyticsBackfillWithRetry(ctx, mock, time.Second, 50*time.Millisecond, 100*time.Millisecond, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	}()

	time.Sleep(15 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected backfill retry loop to exit on context cancellation")
	}
}

func TestSelectAPICatalogCache(t *testing.T) {
	cache := catalog.NewMemoryCache(5 * time.Minute)
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))

	gotSingle, listenSingle := selectAPICatalogCache(true, 1, cache, logger)
	if gotSingle != nil || listenSingle {
		t.Fatalf("expected cache and listener disabled for single-connection pool, got cache=%v listen=%v", gotSingle, listenSingle)
	}
	if !strings.Contains(log.String(), "catalog_cache_disabled") {
		t.Fatalf("expected catalog_cache_disabled warning log, got: %s", log.String())
	}

	gotMulti, listenMulti := selectAPICatalogCache(true, 4, cache, logger)
	if gotMulti != cache || !listenMulti {
		t.Fatalf("expected cache and listener enabled for multi-connection pool, got cache=%v listen=%v", gotMulti, listenMulti)
	}

	gotNoDB, listenNoDB := selectAPICatalogCache(false, 0, cache, logger)
	if gotNoDB != cache || listenNoDB {
		t.Fatalf("expected cache without listener when pool is absent, got cache=%v listen=%v", gotNoDB, listenNoDB)
	}
}

func TestUnifiedHandler_SSRCatalogCachingAndSingleFetch(t *testing.T) {
	store := &mockCatalog{
		products: []catalog.Product{
			{ID: "p1", Slug: "ssr-perfume", Name: "SSR Perfume", PriceKes: 2500, Available: true, Stock: 3, Images: []string{"img/test.jpeg"}},
		},
	}
	cache := catalog.NewMemoryCache(5 * time.Minute)
	cachedWeb := catalog.NewCachedReader(store, cache, 5*time.Second)
	api := httpapi.New("127.0.0.1:0", 5*time.Second, func(context.Context) error { return nil }, store, cache)
	h := buildUnifiedHandler(api.Handler(), cachedWeb, web.SEOOptions{})

	for range 3 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SSR Perfume") {
			t.Fatalf("expected 200 SSR response, got %d", rec.Code)
		}
	}
	recAPI := httptest.NewRecorder()
	h.ServeHTTP(recAPI, httptest.NewRequest(http.MethodGet, "/api/catalog", nil))
	if recAPI.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/catalog response, got %d", recAPI.Code)
	}
	if store.calls != 1 {
		t.Fatalf("expected shared cache to serve 3 SSR requests and /api/catalog with 1 store call, got %d", store.calls)
	}
}
