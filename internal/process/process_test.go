package process

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
)

func TestConfigFailsWithoutSecretDisclosure(t *testing.T) {
	for _, command := range []string{"api", "worker", "migrate"} {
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
	for _, args := range [][]string{nil, {"down"}, {"force"}, {"up", "extra"}, {"init"}, {"adopt-legacy"}, {"up"}, {"status"}} {
		var log bytes.Buffer
		if Run(context.Background(), "migrate", args, func(string) string { return "" }, &log) != 1 {
			t.Fatal("invalid command or missing database accepted")
		}
		if !strings.Contains(log.String(), "usage:") && !strings.Contains(log.String(), "GO_DATABASE_URL is required") {
			t.Fatal(log.String())
		}
	}
}

func TestWorkerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var log bytes.Buffer
	if Run(ctx, "worker", nil, func(string) string { return "" }, &log) != 0 || !strings.Contains(log.String(), "worker_stopped") {
		t.Fatal(log.String())
	}
}

func TestWorkerMetricsServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen on ephemeral port: %v", err)
	}
	server := startWorkerMetricsServer(listener, 5*time.Second, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	defer func() {
		_ = server.Close()
	}()

	addr := listener.Addr().String()

	// 1. Verify GET /health/live
	resp, err := http.Get("http://" + addr + "/health/live")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /health/live, got %v (%d)", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 2. Verify GET /health/ready
	resp, err = http.Get("http://" + addr + "/health/ready")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /health/ready, got %v (%d)", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// 3. Verify GET /metrics
	resp, err = http.Get("http://" + addr + "/metrics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /metrics, got %v (%d)", err, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "http_requests_total") && !strings.Contains(string(body), "unresolved_payments_gauge") {
		t.Fatalf("metrics response missing expected telemetry counters: %s", string(body))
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
