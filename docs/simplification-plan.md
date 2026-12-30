# Architecture Simplification Plan

Status: Complete (Slices A, B, C & D complete)  
Scope: Reduce Bliss Atelier Perfumes to a maintainable **storefront + management platform** without losing payment, inventory, or security correctness.

## 1. Why simplify

The repository accumulated distributed-systems and SRE infrastructure (Redis, RabbitMQ, Redpanda/Kafka, Prometheus, Alertmanager, Grafana, `drill-responder`, Kubernetes manifests, k6 load-test harnesses, legacy Node/Prisma prototype, 8 `cmd/` binaries, and 89 docs) for a single-shop Mombasa perfume business operating on a zero-infrastructure budget.

Every extra process, broker, and manifest adds:

- Local resource pressure (RAM/CPU) and slower builds/tests
- Failure modes unrelated to selling perfume or managing stock
- Maintenance overhead that slows down real feature work

## 2. Target Architecture

- **1 Go application binary** serving both Templ SSR pages (`/`, `/cart`, `/checkout`, `/order/{id}`, `/order-confirmation`, `/track-order`, `/account`, `/wishlist`, `/dashboard`) and `/api/` routes from a single `http.ServeMux`, with bounded in-process goroutines for background jobs.
- **1 database: PostgreSQL** as the single source of truth for catalog, orders, stock holds, payment attempts, sessions, idempotency state, analytics read models, and outbox/job tables.
- **1 minimal `compose.yaml`**: `db` (PostgreSQL) + `app` (single Go binary) + `fake-provider` (local M-Pesa test fixture only).

## 3. Non-Negotiable Core & Audit Guardrails

Do **not** remove or weaken:

- Transactional SQL migrations and schema attestation (`internal/migration/sql/`, `internal/migration/readiness.go`)
- Server-side stock holds, inventory authority, and reconciliation (`internal/catalog`, `internal/orders`, `internal/reconciliation`)
- M-Pesa/NCBA STK integration, callback validation, and idempotent payment attempts (`internal/provider`, `internal/orders`)
- Staff RBAC, Google OIDC session auth, audit logging, exchanges, counter POS, and sales reports (`internal/auth`, `internal/exchanges`, `internal/operations`, `internal/reports`)
- Templ SSR storefront, wishlist, account, order tracking/confirmation, and admin UI (`web/`)

### Mandatory Guardrails Discovered During Audit

1. **Preserve `schema-v17.json` tables during code removal:** `RuntimeReady` verifies exact byte-for-byte JSON equality against `schema-v17.json` for all 34 tables (including `outbox_event`, `inbox_message`, `analytics_consumer_*`). Stop using Kafka/RabbitMQ/Redis in Go without dropping tables until an intentional `v18` migration is cut and snapshotted.
2. **Keep CI gates synchronized in each slice:** `.github/workflows/docker-core.yaml`, `pr-checks.yaml`, `release-promote.yaml`, and `scripts/Test-DockerCore.ps1` explicitly assert container names, binaries, and health probes. Update affected CI checks in the same PR as each removal.
3. **Preserve `testdata/legacy/` SQL archive:** `internal/migration/migration_test.go` verifies the immutable baseline checksum against `testdata/legacy/prisma/migrations/20261006120000_init/migration.sql`. Remove root `legacy/`, never `testdata/legacy/`.
4. **DB role consolidation (resolved in Slice D):** The unified `cmd/app` binary connects via a single `bliss_runtime` pool (no duplicate `bliss_catalog` read-only pool in the runtime container), while PostgreSQL continues provisioning least-privilege `bliss_catalog` for read-only tooling and persisted-volume compatibility.

## 4. Risk-Ordered Execution Slices

### Slice A — Docs, Legacy & Unused Infra Cleanup _(Completed)_

- Removed root `legacy/` Express/Prisma prototype (keeping `testdata/legacy/` intact).
- Removed `infra/k8s/`, `scripts/k8s-*.ps1`, and K8s targets from `Makefile` and `.github/workflows/pr-checks.yaml`.
- Removed Prometheus, Alertmanager, Grafana, and `drill-responder` from `compose.yaml` and `infra/observability/` (leaving `infra/observability/rabbitmq/` until Slice B).
- Removed `scripts/k6/`, `scripts/r30-seed.sql`, `scripts/Test-R30CapacityAndRecovery.ps1`, `scripts/test-synthetic-incident-drills.ps1`, and `.github/workflows/r30-capacity.yaml`.
- Pruned obsolete per-issue scratch plans, removed-infra docs, and broker/cache runbooks; reconciled `docs/README.md`, `docs/architecture.md`, and `docs/naming-and-code-rules.md`.

### Slice B — Remove Kafka (`franz-go`) & RabbitMQ (`amqp091-go`) _(Completed)_

- Removed `internal/analytics/kafka.go`, `internal/messaging/`, `infra/observability/rabbitmq/`, and the `rabbitmq` / `redpanda` services, volumes, and secrets from `compose.yaml` and `cmd/devstack`.
- Removed RabbitMQ/Kafka configuration fields from `internal/config/config.go` and wired `internal/process` to dispatch PostgreSQL `outbox_event` rows directly in-process to `worker.NotificationConsumer` and `analytics.Store` (preserving `schema-v17.json` tables).
- Dropped `github.com/twmb/franz-go`, `github.com/twmb/franz-go/pkg/kadm`, and `github.com/rabbitmq/amqp091-go` via `go mod tidy`.

### Slice C — Remove Redis (`go-redis`) & SRE Drill Tooling _(Completed)_

- Replaced `internal/rediscache/` with `internal/catalog.MemoryCache` (`sync.RWMutex` TTL + versioned invalidation) and in-memory per-IP/route rate limiting (`internal/httpapi/limiter.go`), and removed Redis session caching from `internal/auth`.
- Removed `redis` from `compose.yaml`, `compose.staging.yaml`, `scripts/Test-DockerCore.ps1`, `scripts/test-integration.ps1`, and `internal/config/`.
- Removed `internal/telemetry/responder.go`, `responder_test.go`, `drill_test.go`, `recovery_drill_test.go`, `cmd/devstack` responder subcommand / `drill_responder_token`, and `docs/runbooks/runbook-dlq-poison-messages.md`; kept structured `log/slog` logging and `/health/live` + `/health/ready`.
- Dropped `github.com/redis/go-redis/v9` via `go mod tidy`.

### Slice D — Collapse `cmd/web`, `cmd/api`, and `cmd/worker` (+ `cmd/probe`) into One Binary _(Completed)_

- Created unified `cmd/app` binary mounting `/api/` routes (`internal/httpapi`), Templ SSR + static assets (`web.Handler`), `/health/live`, `/health/ready`, and a built-in `probe` healthcheck subcommand (retiring the unauthenticated `/metrics` scrape endpoint alongside Prometheus/Grafana while keeping `log/slog` structured logging and health probes); removed `cmd/web`, `cmd/api`, `cmd/worker`, and `cmd/probe`.
- Moved background reconciliation, reservation expiry, quote expiry, outbox dispatch, analytics backfill, and retention sweeps into bounded, gracefully-shut-down goroutines inside `cmd/app` (`internal/process`).
- Simplified `Dockerfile`, `compose.yaml` (`db`, `migrate`, `app`, `fake-provider`), `compose.staging.yaml` (`db`, `migrate`, `app`, `proxy`), `infra/docker/Caddyfile`, `Makefile`, CI workflows, and verification scripts to build and scan a single `bliss-app` image alongside `bliss-postgres`.

## 5. Exit Criteria

The simplification is complete when:

- `docker compose up` starts only PostgreSQL + the Go app (+ `fake-provider` in dev) and serves the full storefront and management dashboard.
- `go test ./...` passes with zero external broker or cache dependencies.
- All storefront flows (browse, wishlist, cart, checkout, M-Pesa payment, order confirmation, order tracking, account) and management flows (inventory, orders, exchanges, POS, reports, staff RBAC) work end-to-end.
