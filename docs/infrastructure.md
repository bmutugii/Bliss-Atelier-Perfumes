# Infrastructure and evolution to microservices

Status: target design. Modular Go monolith is the initial application architecture. Hosting, capacity and production topology are not yet established.

20 October 2026: [R03 hosting assessment](hosting-feasibility.md) records local hardware observations, provider restrictions and remaining measurements. The owner confirms the Oracle account is on Always Free. [ADR 003](adr/003-zero-budget-hosting.md) proposes verifying its actual allocation and eligibility; no public topology or measured full-stack capacity is approved.

## Initial deployment units

One Go module, one release train, and one unified runtime binary (`cmd/app` serving Templ SSR pages, `/api/` HTTP routes, and bounded in-process background loops — consolidated in Slice D of [simplification-plan.md](simplification-plan.md)). PostgreSQL is authoritative for orders, inventory, sessions, analytics read models, and transactional outbox/inbox tables; in-process stdlib caches (`catalog.MemoryCache` with PostgreSQL `LISTEN`/`NOTIFY` invalidation) and per-IP/route rate limiters handle catalog caching and abuse protection (Redis, RabbitMQ, and Kafka were removed in Slices B–C).

Prefer same-origin frontend/API HTTP routing; public TLS endpoint exposes storefront/API/provider callback. Database stays private; Prometheus/Grafana scraping and the unauthenticated `/metrics` endpoint were retired under [simplification-plan.md](simplification-plan.md). Admin authentication remains protected. Historical local Kubernetes manifests were retired in Slice A of [simplification-plan.md](simplification-plan.md).

## Module ownership

| Module    | Owns                                               | Boundary                                        |
| --------- | -------------------------------------------------- | ----------------------------------------------- |
| catalog   | Products/prices/images                             | Product lookup service                          |
| inventory | Stock movements/reservations/exchange quarantine   | Reserve/release/inspect use cases               |
| orders    | Checkout snapshots/delivery quotes/order lifecycle | Coordinates checkout transaction                |
| payments  | Attempts/provider correlation/reconciliation       | Typed provider port and durable events          |
| admin     | Identity/roles/audit access                        | Authorizes use cases, no direct stock bypass    |
| analytics | Read models and report definitions                 | Consumes settled events; cannot mutate payments |

Modules depend on explicit Go service contracts. Avoid cyclic imports and cross-module repository access. A checkout coordinator may intentionally perform a local DB transaction across order/reservation modules; document that boundary so extraction does not accidentally remove atomicity. No internal HTTP between modules solely to mimic microservices.

## Resource and failure model

Bound DB pools across all replicas/workers to fit database max connections. Backpressure jobs and provider calls; worker restarts or transient database blips must not erase persisted payments. Outbox carries durable work, with independent destination acknowledgment and bounded-backoff retry state. Rate-limit/session failure policy is security-aware; public cache reads fall back directly to PostgreSQL.

Local Kubernetes manifests were retired in Slice A in favor of a lean Docker Compose deployment on a single host. Managed stateful services remain a future option constrained by budget; do not promise zero-cost durable public infrastructure.

## Extraction criteria

Extract a module only after recording evidence of at least one concrete benefit: measured independent resource bottleneck that monolith scaling cannot economically resolve, genuinely separate team/release ownership, or a needed security/failure-isolation boundary. Also require stable API/events, operational capacity, cost plan and automated failure/contract testing. User count alone and tool familiarity are insufficient criteria.

Analytics or notifications are lower-coupling candidates. Keep order/inventory/payment correctness together until compensating workflows are designed. Extraction ADR must state new source of truth and ownership, contract/versioning, loss/duplicate/reorder handling, data migration, tracing, operational owner, measured success criterion and rollback.

## Extraction sequence

1. Isolate module internals and establish contract/invariant tests in monolith.
2. Create independently owned schema/store and backfill with checkpointed CDC/outbox events. Reconcile counts and domain totals; no naive dual writes.
3. Run read-only shadow consumers, compare results and measure lag; never shadow-initiate payments.
4. Cut over one responsibility at a time with a single writer; route consumers through explicit contract.
5. Prove failure/retry/compensation and rollback. Remove legacy coupling only after stability window.

Distributed changes across services use explicit saga/compensation where appropriate. Analytics read models and outbox replays do not replace the financial ledger.
