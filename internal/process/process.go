// Package process wires command lifecycles and emits only safe operational events.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/analytics"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/auth"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/catalog"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/config"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/database"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/delivery"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/exchanges"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/httpapi"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/migration"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/operations"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/outbox"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/provider"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/reconciliation"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/reports"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/telemetry"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/worker"
)

func Main(command string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := Run(ctx, command, os.Args[1:], os.Getenv, os.Stderr)
	stop()
	os.Exit(code)
}

func Run(ctx context.Context, command string, args []string, get func(string) string, output io.Writer) int {
	logger := slog.New(telemetry.NewCorrelationHandler(slog.NewJSONHandler(output, &slog.HandlerOptions{
		ReplaceAttr: httpapi.RedactingReplaceAttr,
	})))
	slog.SetDefault(logger)
	if err := run(ctx, command, args, get, logger); err != nil {
		logger.Error("process_failed", "reason", err.Error())
		return 1
	}
	return 0
}

func run(ctx context.Context, command string, args []string, get func(string) string, logger *slog.Logger) error {
	cfg, err := config.Load(get)
	if err != nil {
		return err
	}
	if command == "migrate" {
		if len(args) != 1 || !migration.ValidCommand(args[0]) {
			return errors.New("usage: migrate status|init|adopt-legacy|up")
		}
		if cfg.DatabaseURL == "" {
			return errors.New("GO_DATABASE_URL is required for migrate")
		}
	} else if len(args) != 0 {
		return errors.New("unexpected command arguments")
	}
	var pool *pgxpool.Pool
	var ping httpapi.Ping
	var catalogStore httpapi.Catalog
	var orderStore httpapi.OrderService
	var deliveryStore *delivery.Store
	catalogCache := catalog.NewMemoryCache(5 * time.Minute)

	if cfg.DatabaseURL != "" {
		var e error
		pool, e = database.Open(ctx, cfg.DatabaseURL, cfg.MaxConnections, cfg.IOTimeout)
		if e != nil {
			return e
		}
		defer pool.Close()
		if command == "migrate" {
			result, e := migration.Run(ctx, pool, args[0], cfg.IOTimeout)
			if e != nil {
				return e
			}
			logger.Info("migration_status", "command", args[0], "state", result.State, "orders", result.Orders, "payments", result.Payments)
			return nil
		}
		catalogCache = catalog.NewSharedMemoryCache(pool, 5*time.Minute)
		catalogStore = &catalog.Store{Pool: pool, Invalidator: catalogCache}
		realOrderStore := &orders.Store{Pool: pool, Invalidator: catalogCache}
		_ = realOrderStore.InitializeActiveReservationsTelemetry(ctx)
		orderStore = realOrderStore
		deliveryStore = delivery.NewStore(pool)
		ping = pool.Ping
		if cfg.RequireSchema {
			ping = func(ctx context.Context) error {
				return migration.RuntimeReady(ctx, pool)
			}
		}
	}

	var authService *auth.Service
	if pool != nil {
		authStore := auth.NewPGStore(pool)
		var verifier auth.OIDCVerifier
		if cfg.GoogleClientID == "mock" {
			if !cfg.LocalDev {
				return errors.New("mock OIDC verifier requires BLISS_LOCAL_DEV=1")
			}
			verifier = auth.NewMockOIDCVerifier()
		} else if cfg.GoogleClientID != "" && cfg.GoogleClientSecret != "" {
			var vErr error
			verifier, vErr = auth.NewProductionGoogleVerifier(ctx, auth.GoogleOIDCConfig{
				ClientID:     cfg.GoogleClientID,
				ClientSecret: cfg.GoogleClientSecret,
				RedirectURL:  cfg.GoogleRedirectURL,
			})
			if vErr != nil {
				return fmt.Errorf("failed to initialize Google OIDC verifier: %w", vErr)
			}
		}
		if verifier != nil {
			authService = auth.NewService(authStore, verifier)

			if cfg.BootstrapOwnerEmail != "" {
				authService.SetBootstrapOwnerEmail(cfg.BootstrapOwnerEmail)
				bootstrapped, bErr := authService.BootstrapInitialOwner(ctx, cfg.BootstrapOwnerEmail)
				if bErr != nil && !errors.Is(bErr, auth.ErrBootstrapNotAllowed) {
					logger.Warn("owner_bootstrap_failed", "error", bErr.Error())
				} else if bootstrapped {
					logger.Info("owner_bootstrap_succeeded", "email", cfg.BootstrapOwnerEmail)
				}
			}
		}
	}

	switch command {
	case "api":
		var maxConns int32
		if pool != nil {
			telemetry.RegisterPoolStats(pool)
			maxConns = pool.Config().MaxConns
		}
		apiCatalogCache, startListener := selectAPICatalogCache(pool != nil, maxConns, catalogCache, logger)
		if startListener {
			listenerCtx, cancelListener := context.WithCancel(ctx)
			var listenerWg sync.WaitGroup
			listenerWg.Add(1)
			go func() {
				defer listenerWg.Done()
				catalogCache.StartInvalidationListener(listenerCtx)
			}()
			defer func() {
				cancelListener()
				listenerWg.Wait()
			}()
		}
		listener, e := net.Listen("tcp", cfg.Address)
		if e != nil {
			return errors.New("HTTP listener unavailable")
		}
		defer listener.Close()
		secConfig := httpapi.SecurityConfig{
			AllowedOrigins:      cfg.AllowedOrigins,
			TrustedProxies:      cfg.TrustedProxies,
			ManagerSecret:       cfg.ManagerSecret,
			MpesaCallbackSecret: cfg.MpesaCallbackSecret,
		}
		ncbaConfig := provider.NCBAConfig{
			BaseURL:      cfg.NCBABaseURL,
			Username:     cfg.NCBAUsername,
			Password:     cfg.NCBAPassword,
			PayBillNo:    cfg.NCBAPayBillNo,
			AccountNo:    cfg.NCBAAccountNo,
			IPNUsername:  cfg.NCBAIPNUsername,
			IPNPassword:  cfg.NCBAIPNPassword,
			IPNSecretKey: cfg.NCBAIPNSecretKey,
		}
		var paymentProv provider.PaymentProvider
		if cfg.NCBAUsername != "" && cfg.NCBAPassword != "" {
			ncbaClient, _ := provider.New(cfg.IOTimeout)
			paymentProv, _ = provider.NewNCBA(ncbaConfig, ncbaClient)
		}
		var ops httpapi.OperationsService
		var exch httpapi.ExchangeService
		var rep httpapi.ReportService
		if pool != nil {
			ops = &operations.Store{Pool: pool, Invalidator: catalogCache}
			exch = &exchanges.Store{Pool: pool, Invalidator: catalogCache}
			rep = &reports.Store{Pool: pool}
		}
		return httpapi.New(cfg.Address, cfg.IOTimeout, ping, catalogStore, orderStore, deliveryStore, secConfig, ncbaConfig, paymentProv, apiCatalogCache, authService, ops, exch, rep).Serve(ctx, listener, cfg.ShutdownTimeout, logger)
	case "worker":
		if pool == nil || orderStore == nil {
			logger.Info("worker_idle", "mode", "no_database")
			<-ctx.Done()
			logger.Info("worker_stopped")
			return nil
		}
		logger.Info("worker_started", "role", "background_reconciliation_and_expiry_sweep")
		telemetry.RegisterPoolStats(pool)

		metricsListener, mErr := net.Listen("tcp", cfg.WorkerMetricsAddr)
		if mErr != nil {
			return fmt.Errorf("worker metrics listener unavailable on %s: %w", cfg.WorkerMetricsAddr, mErr)
		}
		metricsServer := startWorkerMetricsServer(metricsListener, cfg.IOTimeout, ping, logger)
		defer func() {
			drainCtx, drainCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
			defer drainCancel()
			_ = metricsServer.Shutdown(drainCtx)
		}()

		var paymentProv provider.PaymentProvider
		if cfg.NCBAUsername != "" && cfg.NCBAPassword != "" {
			ncbaConfig := provider.NCBAConfig{
				BaseURL:      cfg.NCBABaseURL,
				Username:     cfg.NCBAUsername,
				Password:     cfg.NCBAPassword,
				PayBillNo:    cfg.NCBAPayBillNo,
				AccountNo:    cfg.NCBAAccountNo,
				IPNUsername:  cfg.NCBAIPNUsername,
				IPNPassword:  cfg.NCBAIPNPassword,
				IPNSecretKey: cfg.NCBAIPNSecretKey,
			}
			ncbaClient, _ := provider.New(cfg.IOTimeout)
			paymentProv, _ = provider.NewNCBA(ncbaConfig, ncbaClient)
			defer paymentProv.Close()
		}
		reconciler := reconciliation.New(orderStore, paymentProv, reconciliation.DefaultConfig(), logger)

		workerCtx, cancelWorker := context.WithCancel(ctx)
		defer cancelWorker()

		var msgWg sync.WaitGroup
		msgWg.Add(1)
		go func() {
			defer msgWg.Done()
			runInProcessOutboxWorkers(workerCtx, pool, cfg.IOTimeout, logger)
		}()

		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		// Run immediate sweep on startup
		if released, err := orderStore.ReleaseExpired(ctx, time.Now().UTC()); err != nil {
			logger.Error("reservation_sweep_failed", "error", err.Error())
		} else if released > 0 {
			logger.Info("reservations_released", "count", released)
		}
		if deliveryStore != nil {
			if expiredQuotes, err := deliveryStore.ExpireQuotes(ctx, time.Now().UTC()); err != nil {
				logger.Error("quote_sweep_failed", "error", err.Error())
			} else if expiredQuotes > 0 {
				logger.Info("quotes_expired", "count", expiredQuotes)
			}
		}
		if summary, err := reconciler.ReconcileStaleAttempts(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("reconciliation_sweep_failed", "error", err.Error())
		} else if summary.Processed > 0 {
			logger.Info("reconciliation_sweep_completed",
				"processed", summary.Processed,
				"succeeded", summary.Succeeded,
				"failed", summary.Failed,
				"pending", summary.Pending,
				"exceptions_raised", summary.ExceptionsRaised,
			)
		}
		if pool != nil {
			if _, err := worker.SyncDLQGauge(ctx, pool); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("dlq_gauge_sync_failed", "error", err.Error())
			}
		}
		reportStore := &reports.Store{Pool: pool}
		if purged, err := reportStore.PurgeExpiredFunnelEvents(ctx, reports.DefaultFunnelRetention); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("funnel_purge_failed", "error", err.Error())
		} else if purged > 0 {
			logger.Info("funnel_events_purged", "count", purged)
		}
		retentionStore := &orders.Store{Pool: pool}
		runRetentionSweep(ctx, retentionStore, logger)
		retentionTicker := time.NewTicker(1 * time.Hour)
		defer retentionTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				cancelWorker()
				msgWg.Wait()
				logger.Info("worker_stopped")
				return nil
			case <-retentionTicker.C:
				sweepCtx, cancel := context.WithTimeout(ctx, cfg.IOTimeout)
				runRetentionSweep(sweepCtx, retentionStore, logger)
				cancel()
			case <-ticker.C:
				sweepCtx, cancel := context.WithTimeout(ctx, cfg.IOTimeout)
				released, err := orderStore.ReleaseExpired(sweepCtx, time.Now().UTC())
				if err != nil && !errors.Is(err, context.Canceled) {
					logger.Error("reservation_sweep_failed", "error", err.Error())
				} else if released > 0 {
					logger.Info("reservations_released", "count", released)
				}
				if deliveryStore != nil {
					expiredQuotes, err := deliveryStore.ExpireQuotes(sweepCtx, time.Now().UTC())
					if err != nil && !errors.Is(err, context.Canceled) {
						logger.Error("quote_sweep_failed", "error", err.Error())
					} else if expiredQuotes > 0 {
						logger.Info("quotes_expired", "count", expiredQuotes)
					}
				}
				if summary, err := reconciler.ReconcileStaleAttempts(sweepCtx); err != nil && !errors.Is(err, context.Canceled) {
					logger.Error("reconciliation_sweep_failed", "error", err.Error())
				} else if summary.Processed > 0 {
					logger.Info("reconciliation_sweep_completed",
						"processed", summary.Processed,
						"succeeded", summary.Succeeded,
						"failed", summary.Failed,
						"pending", summary.Pending,
						"exceptions_raised", summary.ExceptionsRaised,
					)
				}
				if purged, err := reportStore.PurgeExpiredFunnelEvents(sweepCtx, reports.DefaultFunnelRetention); err != nil && !errors.Is(err, context.Canceled) {
					logger.Error("funnel_purge_failed", "error", err.Error())
				} else if purged > 0 {
					logger.Info("funnel_events_purged", "count", purged)
				}
				if pool != nil {
					if _, err := worker.SyncDLQGauge(sweepCtx, pool); err != nil && !errors.Is(err, context.Canceled) {
						logger.Error("dlq_gauge_sync_failed", "error", err.Error())
					}
				}
				cancel()
			}
		}
	default:
		return errors.New("unknown command")
	}
}

func selectAPICatalogCache(hasPool bool, maxConns int32, cache httpapi.CatalogCacheProvider, logger *slog.Logger) (httpapi.CatalogCacheProvider, bool) {
	if !hasPool {
		return cache, false
	}
	if maxConns <= 1 {
		if logger != nil {
			logger.Warn("catalog_cache_disabled", "reason", "single_db_connection_pool")
		}
		return nil, false
	}
	return cache, true
}

func runRetentionSweep(ctx context.Context, orderStore interface {
	ApplyRetentionPolicy(context.Context, time.Time) (orders.RetentionSummary, error)
}, logger *slog.Logger) {
	summary, err := orderStore.ApplyRetentionPolicy(ctx, time.Now().UTC())
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("retention_sweep_failed", "error", err.Error())
		}
		return
	}
	if summary.OrdersScrubbed > 0 || summary.AttemptsScrubbed > 0 || summary.ExceptionsScrubbed > 0 || summary.AdminAuditLogsPurged > 0 || summary.ExpiredKeysPurged > 0 {
		logger.Info("retention_sweep_completed",
			"orders_scrubbed", summary.OrdersScrubbed,
			"attempts_scrubbed", summary.AttemptsScrubbed,
			"exceptions_scrubbed", summary.ExceptionsScrubbed,
			"admin_audit_purged", summary.AdminAuditLogsPurged,
			"expired_keys_purged", summary.ExpiredKeysPurged,
		)
	}
}

func runAnalyticsBackfillWithRetry(ctx context.Context, backfiller interface {
	BackfillToOutbox(context.Context) (int64, error)
}, ioTimeout time.Duration, initialBackoff time.Duration, maxBackoff time.Duration, logger *slog.Logger) {
	if initialBackoff <= 0 {
		initialBackoff = 5 * time.Second
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	backoff := initialBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		attemptCtx, cancel := context.WithTimeout(ctx, ioTimeout)
		backfilled, err := backfiller.BackfillToOutbox(attemptCtx)
		cancel()
		if err == nil {
			if backfilled > 0 {
				logger.Info("analytics_backfill_enqueued", "count", backfilled)
			}
			return
		}
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return
		}
		logger.Warn("analytics_backfill_failed", "error", err.Error(), "retry_in", backoff.String())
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

func runInProcessOutboxWorkers(ctx context.Context, pool *pgxpool.Pool, ioTimeout time.Duration, logger *slog.Logger) {
	outboxStore := outbox.NewStore(pool)
	analyticsStore := analytics.NewStore(pool, analytics.DefaultConsumerGroup)
	notifConsumer := worker.NewNotificationConsumer(pool, nil, logger)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		runAnalyticsBackfillWithRetry(ctx, analyticsStore, ioTimeout, 5*time.Second, 30*time.Second, logger)
	}()

	notifCfg := outbox.DefaultPublisherConfig()
	notifCfg.UnlimitedRetries = true
	notifPub := outbox.NewBackgroundPublisher(outboxStore, notifConsumer, notifCfg, logger)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := notifPub.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("outbox_notifications_error", "error", err.Error())
		}
	}()

	analyticsCfg := outbox.DefaultPublisherConfig()
	analyticsCfg.Destination = outbox.DestinationKafka
	analyticsCfg.UnlimitedRetries = true
	analyticsPub := outbox.NewBackgroundPublisher(outboxStore, analyticsStore, analyticsCfg, logger)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := analyticsPub.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("outbox_analytics_error", "error", err.Error())
		}
	}()

	wg.Wait()
}

func startWorkerMetricsServer(listener net.Listener, ioTimeout time.Duration, ping httpapi.Ping, logger *slog.Logger) *http.Server {
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", telemetry.Handler())
	metricsMux.HandleFunc("/health/live", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	metricsMux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if ping != nil {
			if pErr := ping(r.Context()); pErr != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"status":"unhealthy"}`))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	})

	server := &http.Server{
		Handler:           metricsMux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       ioTimeout,
		WriteTimeout:      ioTimeout,
	}

	go func() {
		if sErr := server.Serve(listener); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			logger.Error("worker_metrics_server_failed", "error", sErr.Error())
		}
	}()

	logger.Info("worker_metrics_started", "addr", listener.Addr().String())
	return server
}
