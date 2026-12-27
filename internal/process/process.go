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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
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
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/web"
)

func Main(command string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := Run(ctx, command, os.Args[1:], os.Getenv, os.Stderr)
	stop()
	os.Exit(code)
}

func RunProbe(args []string) int {
	if len(args) != 1 {
		return 1
	}
	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Get(args[0])
	if err != nil {
		return 1
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 1
	}
	return 0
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
			return errors.New("usage: migrate status|init|adopt-legacy|up|deploy")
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

	if command != "app" {
		return errors.New("unknown command")
	}

	var maxConns int32
	if pool != nil {
		telemetry.RegisterPoolStats(pool)
		maxConns = pool.Config().MaxConns
	}
	apiCatalogCache, startListener := selectAPICatalogCache(pool != nil, maxConns, catalogCache, logger)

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
		if paymentProv != nil {
			defer paymentProv.Close()
		}
	}

	var ops httpapi.OperationsService
	var exch httpapi.ExchangeService
	var rep httpapi.ReportService
	var alertsStore *alerts.Store
	if pool != nil {
		ops = &operations.Store{Pool: pool, Invalidator: catalogCache}
		exch = &exchanges.Store{Pool: pool, Invalidator: catalogCache}
		rep = &reports.Store{Pool: pool}
		alertsStore = alerts.NewStore(pool)
	}

	var restockMailer alerts.Mailer
	if m := alerts.NewSMTPMailer(alerts.SMTPConfig{
		Host:          cfg.SMTPHost,
		Port:          cfg.SMTPPort,
		Username:      cfg.SMTPUsername,
		Password:      cfg.SMTPPassword,
		From:          cfg.SMTPFrom,
		PublicSiteURL: cfg.PublicSiteURL,
	}); m != nil {
		restockMailer = m
	}

	apiServer := httpapi.New(cfg.Address, cfg.IOTimeout, ping, catalogStore, orderStore, deliveryStore, secConfig, ncbaConfig, paymentProv, apiCatalogCache, authService, ops, exch, rep, alertsStore)
	seoOpts := web.SEOOptions{
		PublicSiteURL:   cfg.PublicSiteURL,
		IndexingEnabled: cfg.SEOIndexingEnabled,
	}
	webCatalog := catalogStore
	if catalogStore != nil && apiCatalogCache != nil {
		webCatalog = catalog.NewCachedReader(catalogStore, apiCatalogCache, cfg.IOTimeout)
	}
	server := &http.Server{
		Addr:              cfg.Address,
		Handler:           buildUnifiedHandler(apiServer.Handler(), webCatalog, seoOpts),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      cfg.IOTimeout + 5*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	bgCtx, cancelBg := context.WithCancel(ctx)
	var bgWg sync.WaitGroup
	if startListener {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			catalogCache.StartInvalidationListener(bgCtx)
		}()
	}
	if pool != nil && orderStore != nil {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			runBackgroundLoops(bgCtx, pool, orderStore, deliveryStore, paymentProv, alertsStore, restockMailer, cfg.PublicSiteURL, cfg.IOTimeout, logger)
		}()
	}

	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	logger.Info("http_started", "addr", listener.Addr().String())

	select {
	case serveErr := <-done:
		cancelBg()
		bgWg.Wait()
		if errors.Is(serveErr, http.ErrServerClosed) {
			return nil
		}
		return errors.New("HTTP server failed")
	case <-ctx.Done():
		apiServer.SetDraining(true)
		drainCtx, cancelDrain := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		shutdownErr := server.Shutdown(drainCtx)
		cancelDrain()
		if shutdownErr != nil {
			_ = server.Close()
		}
		<-done
		cancelBg()
		bgWg.Wait()
		if shutdownErr != nil {
			return errors.New("HTTP shutdown deadline exceeded")
		}
		logger.Info("http_stopped")
		return nil
	}
}

func buildUnifiedHandler(apiHandler http.Handler, catalogStore httpapi.Catalog, seo web.SEOOptions) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /health/live", apiHandler)
	mux.Handle("GET /health/ready", apiHandler)
	mux.Handle("/api/", apiHandler)
	mux.Handle("/", web.Handler(catalogStore, seo))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/health/") {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		mux.ServeHTTP(w, r)
	})
}

func runBackgroundLoops(ctx context.Context, pool *pgxpool.Pool, orderStore httpapi.OrderService, deliveryStore *delivery.Store, paymentProv provider.PaymentProvider, alertsStore *alerts.Store, mailer alerts.Mailer, publicSiteURL string, ioTimeout time.Duration, logger *slog.Logger) {
	logger.Info("background_worker_started")
	reconciler := reconciliation.New(orderStore, paymentProv, reconciliation.DefaultConfig(), logger)
	reportStore := &reports.Store{Pool: pool}
	retentionStore := &orders.Store{Pool: pool}

	var msgWg sync.WaitGroup
	msgWg.Add(1)
	go func() {
		defer msgWg.Done()
		runInProcessOutboxWorkers(ctx, pool, alertsStore, mailer, publicSiteURL, ioTimeout, logger)
	}()

	runPeriodicSweep(ctx, pool, orderStore, deliveryStore, reconciler, reportStore, alertsStore, mailer, publicSiteURL, logger)
	runRetentionSweep(ctx, retentionStore, logger)

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	retentionTicker := time.NewTicker(1 * time.Hour)
	defer retentionTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			msgWg.Wait()
			logger.Info("background_worker_stopped")
			return
		case <-retentionTicker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, ioTimeout)
			runRetentionSweep(sweepCtx, retentionStore, logger)
			cancel()
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, ioTimeout)
			runPeriodicSweep(sweepCtx, pool, orderStore, deliveryStore, reconciler, reportStore, alertsStore, mailer, publicSiteURL, logger)
			cancel()
		}
	}
}

func runPeriodicSweep(ctx context.Context, pool *pgxpool.Pool, orderStore httpapi.OrderService, deliveryStore *delivery.Store, reconciler *reconciliation.Reconciler, reportStore *reports.Store, alertsStore *alerts.Store, mailer alerts.Mailer, publicSiteURL string, logger *slog.Logger) {
	if released, err := orderStore.ReleaseExpired(ctx, time.Now().UTC()); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("reservation_sweep_failed", "error", err.Error())
	} else if released > 0 {
		logger.Info("reservations_released", "count", released)
	}
	if deliveryStore != nil {
		if expiredQuotes, err := deliveryStore.ExpireQuotes(ctx, time.Now().UTC()); err != nil && !errors.Is(err, context.Canceled) {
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
	if purged, err := reportStore.PurgeExpiredFunnelEvents(ctx, reports.DefaultFunnelRetention); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("funnel_purge_failed", "error", err.Error())
	} else if purged > 0 {
		logger.Info("funnel_events_purged", "count", purged)
	}
	if pool != nil {
		if _, err := worker.SyncDLQGauge(ctx, pool); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("dlq_gauge_sync_failed", "error", err.Error())
		}
	}
	if alertsStore != nil {
		runRestockAlertSweep(ctx, alertsStore, mailer, publicSiteURL, logger)
	}
}

func runRestockAlertSweep(ctx context.Context, store *alerts.Store, mailer alerts.Mailer, publicSiteURL string, logger *slog.Logger) {
	products, err := store.ListAvailableRestockProducts(ctx, mailer != nil)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("restock_alert_sweep_failed", "error", err.Error())
		}
		return
	}
	siteURL := strings.TrimRight(strings.TrimSpace(publicSiteURL), "/")
	for _, p := range products {
		signedIn, err := store.DispatchSignedInRestock(ctx, p.ProductID, p.ProductName, p.ProductSlug)
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("restock_signed_in_dispatch_failed", "product_id", p.ProductID, "error", err.Error())
			continue
		}
		productURL := ""
		if siteURL != "" && p.ProductSlug != "" {
			productURL = siteURL + "/products/" + p.ProductSlug
		}
		emailsSent := 0
		for _, sub := range signedIn {
			if mailer == nil {
				continue
			}
			if mailErr := mailer.SendRestockAlert(ctx, sub.Email, p.ProductName, productURL); mailErr != nil {
				logger.Warn("restock_email_failed", "product_id", p.ProductID, "subscription_id", sub.SubscriptionID, "error", mailErr.Error())
				continue
			}
			emailsSent++
		}
		guestsNotified := 0
		if mailer != nil {
			guests, gErr := store.ListActiveGuestSubscribers(ctx, p.ProductID)
			if gErr != nil && !errors.Is(gErr, context.Canceled) {
				logger.Error("restock_guest_list_failed", "product_id", p.ProductID, "error", gErr.Error())
				continue
			}
			for _, sub := range guests {
				if mailErr := mailer.SendRestockAlert(ctx, sub.Email, p.ProductName, productURL); mailErr != nil {
					logger.Warn("restock_guest_email_failed", "product_id", p.ProductID, "subscription_id", sub.SubscriptionID, "error", mailErr.Error())
					continue
				}
				if markErr := store.MarkSubscriptionNotified(ctx, sub.SubscriptionID); markErr != nil {
					logger.Warn("restock_guest_mark_notified_failed", "product_id", p.ProductID, "subscription_id", sub.SubscriptionID, "error", markErr.Error())
					continue
				}
				emailsSent++
				guestsNotified++
			}
		}
		if len(signedIn) > 0 || guestsNotified > 0 {
			logger.Info("restock_alert_sweep_dispatched",
				"product_id", p.ProductID,
				"subscribers_notified", len(signedIn)+guestsNotified,
				"emails_sent", emailsSent,
			)
		}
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

func runInProcessOutboxWorkers(ctx context.Context, pool *pgxpool.Pool, alertsStore *alerts.Store, mailer alerts.Mailer, publicSiteURL string, ioTimeout time.Duration, logger *slog.Logger) {
	outboxStore := outbox.NewStore(pool)
	analyticsStore := analytics.NewStore(pool, analytics.DefaultConsumerGroup)
	notifConsumer := worker.NewNotificationConsumer(pool, nil, logger)
	if alertsStore != nil {
		notifConsumer.SetRestockAlerts(alertsStore, mailer, publicSiteURL)
	}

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
