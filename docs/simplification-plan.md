# Architecture Simplification Plan

Status: Proposed  
Scope: Reduce Bliss Atelier Perfumes to a maintainable **storefront + management platform** without losing payment, inventory, or security correctness.

## 1. Why simplify

The current repository carries distributed-systems and SRE infrastructure (PostgreSQL, Redis, RabbitMQ, Redpanda/Kafka, Prometheus, Alertmanager, Grafana, `drill-responder`, Kubernetes manifests, 8 `cmd/` binaries, and 88 docs) for a single-shop business operating on a zero-infrastructure budget.

Every extra process, broker, and manifest adds:
- Local resource pressure (RAM/CPU) and slower builds/tests
- Failure modes that have nothing to do with selling perfume or managing stock
- Maintenance overhead that slows down real feature work

## 2. Target Architecture

- **1 Go application binary** serving both Templ SSR pages (`/`, `/cart`, `/checkout`, `/account`, `/wishlist`, `/dashboard`, etc.) and `/api/` routes from a single `http.ServeMux`, with bounded in-process goroutines for background jobs.
- **1 database: PostgreSQL** as the single source of truth for catalog, orders, stock holds, payment attempts, sessions, rate-limit/idempotency state, analytics read models, and job/outbox queues.
- **1 minimal `compose.yaml`**: `db` (PostgreSQL) + `app` (single Go binary) + `fake-provider` (local M-Pesa test fixture only).

## 3. Non-Negotiable Core (Keep)

Do **not** remove or weaken:
- Transactional SQL migrations (`internal/migration/sql/`)
- Server-side stock holds, inventory authority, and reconciliation (`internal/catalog`, `internal/orders`, `internal/reconciliation`)
- M-Pesa STK integration, callback validation, and idempotent payment attempts (`internal/provider`, `internal/orders`)
- Staff RBAC, session auth, audit logging, exchanges, counter POS, and sales reports (`internal/auth`, `internal/exchanges`, `internal/operations`, `internal/reports`)
- Templ SSR storefront, wishlist, account, and admin UI (`web/`)

## 4. Phased Simplification Plan

### Phase 1: Enforce the Proof-of-Need Gate
- Adopt the **Proof-of-Need Rule** in [Naming and code rules](naming-and-code-rules.md).
- Reject any new dependency, service container, binary, or abstraction that lacks concrete proof of improving storefront or management functionality.

### Phase 2: Collapse `cmd/web`, `cmd/api`, and `cmd/worker` into One Binary
- Replace the reverse proxy in `cmd/web/main.go` (`httputil.NewSingleHostReverseProxy` to `api:5001`) by mounting `httpapi` routes under `/api/` and `web.Handler` under `/` in a single `cmd/app` (or `cmd/web`) entrypoint.
- Remove the duplicate PostgreSQL connection pool between `web` and `api`.
- Move background loops (outbox/reconciliation/retention) from `cmd/worker` into bounded, gracefully-shut-down goroutines inside the single app process.
- Remove `cmd/probe` if container healthchecks can use a built-in CLI flag (e.g., `app --healthcheck`) or standard HTTP check.

### Phase 3: Remove Kafka (Redpanda), RabbitMQ, and Redis
1. **Remove Redpanda / Kafka** (`internal/analytics/kafka.go`, `github.com/twmb/franz-go`):
   - Write analytics/funnel read models directly to PostgreSQL in the same transaction or an async in-process worker.
2. **Remove RabbitMQ** (`internal/messaging/`, `github.com/rabbitmq/amqp091-go`):
   - Replace broker publishing/consuming with a PostgreSQL-backed outbox/job table polled via `SELECT ... FOR UPDATE SKIP LOCKED` (or direct in-process execution).
3. **Remove Redis** (`internal/rediscache/`, `github.com/redis/go-redis/v9`):
   - With a single Go process, replace catalog caching with a small in-memory TTL cache and replace Redis rate limiting with an in-memory per-IP/route limiter (or Postgres-backed counters where cross-restart persistence is needed).
4. Run `go mod tidy` to drop `franz-go`, `amqp091-go`, and `go-redis`, and remove their env vars from `internal/config/`.

### Phase 4: Strip Unused Infrastructure, Observability, and Drill Tooling
- Simplify `compose.yaml` to `db`, `migrate` (or auto-migrate on startup), `app`, and `fake-provider`. Remove `redis`, `rabbitmq`, `redpanda`, `worker`, `prometheus`, `alertmanager`, `grafana`, and `drill-responder`.
- Delete `compose.staging.yaml`, `infra/k8s/`, `infra/observability/`, and `scripts/k6/`.
- Keep structured JSON logging (`log/slog`) and `/health/live` + `/health/ready` endpoints; remove custom Prometheus metric collectors and drill responder handlers (`internal/telemetry/responder.go`, `drill_test.go`, `recovery_drill_test.go`).
- Prune `Makefile` and `scripts/` to the commands actually needed to run, test, backup, and deploy the single app + Postgres.

### Phase 5: Clean Up Legacy & Documentation Bloat
- Remove `legacy/` once any remaining test fixtures worth keeping are ported to Go tests.
- Archive or delete docs, ADRs, runbooks, and evidence logs that only exist for removed infrastructure (Kafka, RabbitMQ, Redis, Kubernetes, Prometheus/Grafana, SRE drills).
- Keep concise docs covering: product scope, local setup, payments/NCBA, SQL migrations, and deployment.

## 5. Exit Criteria

The simplification is complete when:
- `docker compose up` starts only PostgreSQL + the Go app (+ `fake-provider` in dev) and serves the full storefront and management dashboard.
- `go test ./...` passes with zero external broker or cache dependencies.
- All storefront flows (browse, wishlist, cart, checkout, M-Pesa payment, order tracking) and management flows (inventory, orders, exchanges, POS, reports, staff RBAC) work end-to-end.
