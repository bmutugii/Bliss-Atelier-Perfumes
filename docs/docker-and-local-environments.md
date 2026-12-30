# Docker configuration and local environments

Status: the [R07 core stack and runnable setup](docker-core.md) implements the unified Go `app`, PostgreSQL (`db`), one-shot `migrate`, and `fake-provider` stack in `compose.yaml`. Redis, RabbitMQ, Kafka, Prometheus/Grafana overlays, and separate `api`/`frontend`/`worker` containers were retired in Slices A–D of [simplification-plan.md](simplification-plan.md). See [local evidence](evidence/r07-docker-core.md).

## Configuration files

| File                   | Responsibility                                                                                                  |
| ---------------------- | --------------------------------------------------------------------------------------------------------------- |
| `Dockerfile`           | Multi-stage Go compilation and non-root scratch runtime (`app`, `migrate`, `devstack`, `fakeprovider`, `stock`) |
| `.dockerignore`        | Root build-context allowlist excluding environment files, keys and local credentials                            |
| `cmd/app/main.go`      | Unified Go entrypoint serving Templ SSR (`/`), `/api/`, `/health/*`, background workers, and `probe`            |
| `compose.yaml`         | Core unified `app` + PostgreSQL + `migrate` + `fake-provider` development environment                           |
| `compose.staging.yaml` | Digest-pinned staging topology with PostgreSQL, `migrate`, unified `app`, and Caddy HTTPS proxy                 |
| `.env.example`         | Root Compose non-secret placeholders; never real credentials                                                    |

Final paths follow implementation decisions, with docs updated together. Browser uses public frontend origin; API connects to service DNS names internally. `localhost` inside a container is that container. Callback URLs must be publicly reachable HTTPS for sandbox/provider checks; a local service name is not a public callback endpoint.

## Go image contract

Multi-stage build: pinned supported Go builder, dependency manifests first for cache, source copy, verify/build with immutable dependencies, `CGO_ENABLED=0` only if all selected libraries support it, trimmed binary with build metadata. Runtime includes trusted CA certificates for HTTPS, a non-root UID and the necessary command binaries. Avoid shell/runtime tools unless needed for the chosen health check. `api`, `worker`, `migrate` may share one image with explicit command; never run migrations implicitly on API startup.

Exclude secrets from build context and layers. No latest tags; record reviewed image digest pins during implementation and automate updates. Choose architecture-compatible images for machine/CI. Read-only filesystem where possible, writable temporary mount only where needed. Bound resources and connections; no privileged mode or host Docker socket mounted into application containers.

## Compose service contract

Core services: unified `app`, PostgreSQL (`db`), one-shot `migrate`, and local `fake-provider`. Readiness depends on actual DB/schema availability; process startup ordering alone is insufficient. Liveness stays independent of external provider. Seed only synthetic/dev data through an explicit command.

Infrastructure: PostgreSQL is the sole stateful dependency (Redis, RabbitMQ, and Kafka were removed in Slices B–C). Catalog caching uses an in-process TTL cache synchronized across processes via PostgreSQL `LISTEN`/`NOTIFY`, rate limiting runs in-memory per IP/route, and transactional outbox events dispatch in-process with durable deduplication and dead-letter tracking in PostgreSQL.

Observability: structured JSON logging (`log/slog`) with correlation IDs plus `/health/live` and `/health/ready` probes (Prometheus/Grafana scraping and the unauthenticated `/metrics` endpoint were retired in Slices A and D). Restrict database and internal service ports to the private Compose network. Development-only default credentials must never enter a public environment. Application connects with separate DB credentials (`bliss_migrator`, `bliss_runtime`, `bliss_catalog`) and least privilege.

Named volumes preserve local PostgreSQL data across restarts. `down --volumes` destroys it: document this clearly in the actual runbook and never use it as routine cleanup. Backups go outside the container and restore is tested into a separate volume/environment. Secret files stay untracked; redact config output before sharing because Compose renders environment values.

## Acceptance

Fresh checkout setup, offline-safe runtime behavior after image build, same-origin storefront checkout, DB persistence across restart, migration failure blocks unsafe startup, graceful shutdown, provider mock, redelivery/replay, and resource measurements. `docker compose config --quiet` checks structure; a build and exercised service stack are separate checks.

Source: [Docker Go guide](https://docs.docker.com/guides/golang/) and [multi-stage build guidance](https://docs.docker.com/build/building/multi-stage/) underpin the image design.
