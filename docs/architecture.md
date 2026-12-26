# System Architecture

Status: Active — Go + Templ + PostgreSQL modular monolith (simplifying toward a single Go binary per [Simplification Plan](simplification-plan.md)).

```mermaid
flowchart LR
  U[Mobile and desktop shoppers & staff] --> E[HTTPS edge / Caddy]
  E --> W[Templ SSR Storefront & Admin UI]
  E --> A[Go HTTP API]
  W --> P[(PostgreSQL)]
  A --> P
  A --> M[M-Pesa / NCBA Payment Provider]
  M --> A
```

## Components and Boundaries

- **Storefront & Admin UI (`web/`):** Mobile-first, server-rendered Templ HTML pages (`/`, `/products/{slug}`, `/categories/{slug}`, `/wishlist`, `/cart`, `/checkout`, `/order/{id}`, `/order/{id}/confirmation`, `/track-order`, `/account`, `/dashboard`) paired with vanilla CSS/JS and embedded static assets.
- **HTTP API (`internal/httpapi/`):** Catalog, order lifecycle, delivery quotes, M-Pesa/NCBA payment initiation & callback verification, Google OIDC PKCE authentication & sessions, staff RBAC, counter POS, exchanges, and financial reporting.
- **PostgreSQL (`internal/database/`, `internal/migration/`):** Single authoritative data store for products, stock batches, reservations, orders, delivery quotes, payment attempts, exceptions, users, sessions, audit logs, and analytics aggregates. Schema integrity is verified on startup via `migration.RuntimeReady` (`schema-v17.json`).
- **Payment Provider Adapter (`internal/provider/`):** Isolates M-Pesa / NCBA STK push and callback payload mapping behind a provider boundary, with `cmd/fakeprovider` for deterministic local testing.

## Order and Payment Workflow

1. Validate customer details, items, delivery option, CSRF/session or guest token, rate limits, and idempotency key.
2. Transactionally price items from PostgreSQL, reserve available stock, and persist the order + reservation hold. Never silently oversell.
3. For courier delivery, staff quote transport (`delivery_quote`); customers accept/reject or switch to free Mombasa Atelier pickup before payment.
4. Initiate M-Pesa STK push with bounded timeouts. Ambiguous attempts enter `unknown` until verified via query/reconciliation.
5. Verify callbacks, deduplicate receipts transactionally, commit stock reservations on `PAID`, and log exceptions for manual resolution when amounts mismatch or arrive after hold expiry.
6. Routine merchandise refunds are outside merchant policy; unused-item exchanges are tracked via `exchange_request` / `exchange_item` with inspection and approval audit trails.

## Repository Layout

```text
cmd/
  api/                   # HTTP API server
  devstack/              # Local secrets & dev utilities
  fakeprovider/          # Deterministic M-Pesa test fixture
  migrate/               # Explicit transactional SQL migration runner
  probe/                 # Container healthcheck utility
  stock/                 # Inventory & opening stock CLI
  web/                   # Templ SSR storefront server & API proxy
  worker/                # Background worker (slated to fold into single binary)
internal/
  analytics/             # Funnel and sales reporting stores
  auth/                  # Google OIDC PKCE, sessions, CSRF, RBAC, audit logs
  catalog/               # Product catalog & stock authority
  config/                # Environment & secret loading
  database/              # pgxpool lifecycle
  delivery/              # Versioned delivery quotes & payable breakdown
  events/                # Typed domain event envelopes
  exchanges/             # Unused perfume exchange workflow
  httpapi/               # HTTP mux, middleware, handlers, rate limiting
  migration/             # Transactional SQL migrations & schema readiness check
  operations/            # Staff fulfillment, restock, counter orders
  orders/                # Reservations, idempotency, payment attempts, exceptions
  outbox/                # Transactional outbox persistence
  process/               # Graceful process shutdown
  provider/              # M-Pesa / NCBA client adapters
  reconciliation/        # Stale payment attempt reconciler
  reports/               # Reconciled revenue & sales reports
  telemetry/             # Structured logging & health instrumentation
web/
  *.templ                # Type-safe Templ SSR templates
  static/                # Embedded CSS, vanilla JS, product imagery
  package.json           # Tailwind CSS build & Node unit tests
api/openapi.json         # OpenAPI contract definition
testdata/                # Contract fixtures & immutable Prisma SQL baseline archive
infra/docker/            # PostgreSQL image, entrypoint, and Caddyfile
scripts/                 # Local setup, backup/restore, and CI verification scripts
```

## Simplification Direction

Legacy Express/Prisma (`legacy/`), Kubernetes manifests (`infra/k8s/`), k6 harnesses, Prometheus/Alertmanager/Grafana stacks, Kafka/RabbitMQ brokers (`franz-go`, `amqp091-go`), Redis (`go-redis`), and SRE drill tooling have been removed in Slices A–C. Remaining multi-binary consolidation into a single Go binary is scheduled for Slice D of [Simplification Plan](simplification-plan.md), governed by the Proof-of-Need Rule in [Naming and code rules](naming-and-code-rules.md).
