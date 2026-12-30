# Development documentation

Bliss Atelier Perfumes is a **Go + Templ + PostgreSQL** modular monolith serving both the Mombasa storefront and staff operations workspace.

## Core Product & Architecture

| Document                                              | Purpose                                                                   |
| ----------------------------------------------------- | ------------------------------------------------------------------------- |
| [Scope](scope.md)                                     | Product boundaries, open owner decisions, and completion criteria         |
| [R01 decisions](release-scope-decisions.md)           | Confirmed owner policies and release scope decisions                      |
| [Architecture](architecture.md)                       | Current Go + Templ + PostgreSQL layout, boundaries, and workflows         |
| [Simplification plan](simplification-plan.md)         | Completed phased consolidation (Slices A–D) into 1 Go binary + PostgreSQL |
| [Naming and code rules](naming-and-code-rules.md)     | Go, frontend, SQL, API conventions, and the Proof-of-Need Rule            |
| [Shopper journey](shopper-journey.md)                 | Storefront browsing, cart, checkout, order tracking, and guest access     |
| [Admin operations](admin-operations.md)               | Staff dashboard, RBAC permissions, exchanges, POS, and reports            |
| [API and event contracts](api-and-event-contracts.md) | HTTP contracts, errors, and idempotency semantics                         |
| [Security and data](security-and-data.md)             | Access control, secrets, payment trust, and data retention                |

## Payments & Inventory

| Document                                                    | Purpose                                                             |
| ----------------------------------------------------------- | ------------------------------------------------------------------- |
| [R02 NCBA payments](ncba-payments.md)                       | NCBA bank-guide contracts, collection mapping, and onboarding gates |
| [R04 inventory reconciliation](inventory-reconciliation.md) | Stock authority workflow, opening counts, and discrepancy rules     |
| [Stock workflow](stock-workflow.md)                         | Operator stock import, availability, and reconciliation commands    |
| [SQL migrations](sql-migrations.md)                         | Transactional pgx SQL migration runner, checksums, and recovery     |

## Local Setup, CI & Operations

| Document                                            | Purpose                                                              |
| --------------------------------------------------- | -------------------------------------------------------------------- |
| [Docker core setup](docker-core.md)                 | Local Docker Compose stack, secrets generation, and readiness checks |
| [Development workflow](development-workflow.md)     | Local checks, branches, PRs, and review discipline                   |
| [Testing](testing.md)                               | Correctness, security, browser, and recovery verification            |
| [CI/CD](ci-cd.md)                                   | Build, check, and release workflows                                  |
| [Required PR checks](pr-checks.md)                  | Security, contract, frontend CSS, and Docker validation gates        |
| [Deployment](deployment.md)                         | Environment requirements, release, and rollback procedures           |
| [OCI staging deployment](oci-staging-deployment.md) | Oracle Cloud staging deployment and TLS/Caddy configuration          |
| [Operations](operations.md)                         | Health endpoints, backups, and incident procedures                   |

## Active Runbooks

- [Backup, restore & rotation](runbooks/runbook-backup-restore-rotation.md)
- [Database pool exhaustion](runbooks/runbook-database-pool-exhaustion.md)
- [Payment reconciliation failure](runbooks/runbook-payment-reconciliation-failure.md)
- [API error surge](runbooks/runbook-api-error-surge.md)
- [Deployment rollback](runbooks/runbook-deployment-rollback.md)

## Decisions & Historical Evidence

- **Architecture Decision Records (`docs/adr/`):** [001](adr/001-runtime-and-messaging.md), [002](adr/002-go-backend-and-vanilla-frontend.md), [003](adr/003-zero-budget-hosting.md), [004 inventory](adr/004-inventory-authority.md), [004 SQL baseline](adr/004-sql-migration-baseline.md), [005 opening stock & images](adr/005-opening-stock-and-product-images.md), [006 Google identity & sessions](adr/006-google-identity-and-sessions.md).
- **Historical milestone evidence (`docs/evidence/`):** Retained in [docs/evidence/README.md](evidence/README.md) as audit history for completed roadmap milestones.
