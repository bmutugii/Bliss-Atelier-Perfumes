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
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/messaging"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/migration"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/operations"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/orders"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/outbox"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/provider"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/reconciliation"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/rediscache"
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
	var redisClient *rediscache.Client
	var catalogCache *rediscache.CatalogCache

	if cfg.RedisURL != "" {
		var rErr error
		redisClient, rErr = rediscache.NewClient(cfg.RedisURL)
		if rErr != nil {
			logger.Warn("redis_client_init_failed", "error", rErr.Error())
		} else {
			defer redisClient.Close()
			catalogCache = rediscache.NewCatalogCache(redisClient, "", 5*time.Minute)
			logger.Info("redis_connected", "url_configured", true)
		}
	}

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
			authService = auth.NewService(authStore, verifier, redisClient)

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
		if pool != nil {
			telemetry.RegisterPoolStats(pool)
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
		return httpapi.New(cfg.Address, cfg.IOTimeout, ping, catalogStore, orderStore, deliveryStore, secConfig, ncbaConfig, paymentProv, redisClient, catalogCache, authService, ops, exch, rep).Serve(ctx, listener, cfg.ShutdownTimeout, logger)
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
		if cfg.RabbitMQURL != "" {
			msgWg.Add(1)
			go func() {
				defer msgWg.Done()
				runMessagingWorker(workerCtx, pool, cfg.RabbitMQURL, logger)
			}()
		} else {
			logger.Info("worker_messaging_disabled", "reason", "no_rabbitmq_url")
		}
		if len(cfg.KafkaBrokers) > 0 {
			msgWg.Add(1)
			go func() {
				defer msgWg.Done()
				runKafkaAnalyticsWorker(workerCtx, pool, cfg, logger)
			}()
		} else {
			logger.Info("worker_kafka_analytics_disabled", "reason", "no_kafka_brokers")
		}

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

func runMessagingWorker(ctx context.Context, pool *pgxpool.Pool, rabbitURL string, logger *slog.Logger) {
	outboxStore := outbox.NewStore(pool)
	backoff := 2 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		client, err := messaging.Dial(rabbitURL)
		if err != nil {
			logger.Warn("messaging_connect_failed", "error", err.Error(), "retry_in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
		}

		logger.Info("messaging_connected", "topology", messaging.ExchangeEvents)
		backoff = 2 * time.Second

		msgCtx, cancelMsg := context.WithCancel(ctx)
		var wg sync.WaitGroup

		pub := outbox.NewBackgroundPublisher(outboxStore, client, outbox.DefaultPublisherConfig(), logger)
		cons := worker.NewNotificationConsumer(pool, client, logger)

		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := pub.Start(msgCtx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("outbox_publisher_error", "error", err.Error())
				cancelMsg()
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cons.Start(msgCtx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("notification_consumer_error", "error", err.Error())
				cancelMsg()
			}
		}()

		<-msgCtx.Done()
		cancelMsg()
		_ = client.Close()
		wg.Wait()

		if ctx.Err() != nil {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func runKafkaAnalyticsWorker(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, logger *slog.Logger) {
	outboxStore := outbox.NewStore(pool)
	analyticsStore := analytics.NewStore(pool, cfg.KafkaConsumerGroup)
	kCfg := analytics.ClientConfig{
		Brokers:       cfg.KafkaBrokers,
		Topic:         cfg.KafkaTopic,
		ConsumerGroup: cfg.KafkaConsumerGroup,
		RetentionMs:   cfg.KafkaRetentionMs,
		TLS:           cfg.KafkaTLS,
		SASLMechanism: cfg.KafkaSASLMechanism,
		SASLUsername:  cfg.KafkaSASLUsername,
		SASLPassword:  cfg.KafkaSASLPassword,
	}
	backoff := 2 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		backfillCtx, cancelBackfill := context.WithTimeout(ctx, cfg.IOTimeout)
		backfilled, bfErr := analyticsStore.BackfillToOutbox(backfillCtx)
		cancelBackfill()
		if bfErr != nil {
			logger.Warn("kafka_backfill_failed", "error", bfErr.Error(), "retry_in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
		}
		if backfilled > 0 {
			logger.Info("kafka_backfill_enqueued", "count", backfilled)
		}

		ensureCtx, cancelEnsure := context.WithTimeout(ctx, cfg.IOTimeout)
		err := analytics.EnsureTopicWithConfig(ensureCtx, kCfg)
		cancelEnsure()
		if err != nil {
			logger.Warn("kafka_ensure_topic_failed", "topic", cfg.KafkaTopic, "error", err.Error(), "retry_in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
		}

		prod, err := analytics.NewProducerWithConfig(kCfg)
		if err != nil {
			logger.Warn("kafka_producer_init_failed", "error", err.Error(), "retry_in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
		}

		logger.Info("kafka_analytics_connected", "topic", cfg.KafkaTopic, "group", cfg.KafkaConsumerGroup, "tls", cfg.KafkaTLS, "sasl", cfg.KafkaSASLMechanism != "")
		backoff = 2 * time.Second

		kCtx, cancelK := context.WithCancel(ctx)
		var wg sync.WaitGroup

		pubCfg := outbox.DefaultPublisherConfig()
		pubCfg.Destination = outbox.DestinationKafka
		pub := outbox.NewBackgroundPublisher(outboxStore, prod, pubCfg, logger)
		cons := analytics.NewConsumerWithConfig(kCfg, analyticsStore, logger)

		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := pub.Start(kCtx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("kafka_outbox_publisher_error", "error", err.Error())
				cancelK()
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cons.Start(kCtx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("kafka_analytics_consumer_error", "error", err.Error())
				cancelK()
			}
		}()

		<-kCtx.Done()
		cancelK()
		_ = prod.Close()
		wg.Wait()

		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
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
