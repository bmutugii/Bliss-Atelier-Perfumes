# R30 — Capacity and Integrated Failure Recovery Evidence

**Issue:** #36 (`BAP-018`)  
**Commit:** `062f2ba` (`main`)  
**Status:** Smoke, 40-minute steady+burst (`31,463` requests), 2-hour soak (`17,499` requests), concurrency/failure/restore drills, and non-destructive OCI staging baseline completed; latency and error-rate gates remain failed under local Docker Desktop / `E2.1.Micro` resource constraints.

---

## 1. Environments & Harness

- **Local Integrated Environment (`scripts/Test-R30CapacityAndRecovery.ps1` + `scripts/k6/r30-capacity.js`):**
  - `compose.yaml` (`db`, `migrate`, `redis`, `fake-provider`, `api`, `frontend`) on Windows Docker Desktop (`3.728 GiB` VM RAM), seeded via `scripts/r30-seed.sql` with **23 catalog products** and **10,000 synthetic guest orders** (`Order`, `order_item`, `MpesaTransaction`).
  - Container limits under test: `db` (`256m` RAM, `1` CPU, `128MB` shared buffers), `api` (`128m` RAM, `0.5` CPU, `GO_DB_MAX_CONNECTIONS=16`), `frontend` (`128m` RAM, `0.5` CPU, `GO_DB_MAX_CONNECTIONS=8`), `redis` (`128m` RAM).
  - Workload mix: 70% catalog/storefront reads, 20% order status polls, 5% `pay_now` checkout writes, 3% funnel events, 2% readiness checks.
- **OCI Staging Environment (`http://129.151.166.196/`):**
  - `VM.Standard.E2.1.Micro` (1/8 OCPU burstable, `952 MiB` physical RAM + `2 GiB` swap), `af-johannesburg-1`, running `compose.staging.yaml` behind Caddy.
  - Non-destructive read-only baseline (`baseline-readonly`, `10 req/s` for `30s`).

---

## 2. Measured Results

### 2.1 Local Cold vs. Warm Redis Cache (`GET /api/catalog`, 10k Orders Seeded)

| Cache State | Samples | Avg (ms) | p95 (ms) | Max (ms) |
| :--- | ---: | ---: | ---: | ---: |
| Cold (post-`FLUSHDB`) | 10 | 27.40 | 105.79 | 105.79 |
| Warm | 50 | 13.70 | 31.08 | 66.31 |

### 2.2 Local `k6` Load Runs

| Run | Duration / Profile | Requests | Read p95 | Write p95 | Unexpected 5xx | Notes |
| :--- | :--- | ---: | ---: | ---: | ---: | :--- |
| Smoke (`docs/evidence/r30-capacity-and-recovery.json`) | `10s` warmup (`5/s`), `20s` steady (`10/s`), `15s` burst (`30/s`) | 637 | 3,385.47 ms | 3,189.60 ms | 0.63% | Burst saturated `0.5` CPU / `128m` app caps |
| Full Steady + Burst (`task-4048`) | `10s` warmup (`5/s`), `30m` steady (`10/s`), `10m` burst (`30/s`) | 31,463 (13.06/s avg; 4,589 dropped) | 3,410 ms (med 100.34 ms) | 3,280 ms (med 76.99 ms) | 1.60% (505/31,463) | Errors concentrated in `10m` `30/s` burst |
| 2-Hour Soak (`task-4274`, `512m` DB / `256m` app override) | `2h0m` @ `10/s` | 17,499 (2.43/s avg; 54,502 dropped) | 60,000 ms (med 6,110 ms) | 60,000 ms (med 8,380 ms) | 58.23% (10,190/17,499) | Completed `2h` soak (`0` interrupted); `poll 200` (`X-Guest-Token`) succeeded `265` times; `db` entered `57P03` recovery under Docker Desktop WSL2 (`3.728 GiB`) contention |

### 2.3 Non-Destructive OCI Staging Baseline (`http://129.151.166.196/`)

- **Profile:** `10 req/s` for `30s` (`baseline-readonly`)
- **Completed / Dropped:** `118` completed (`2.67 req/s` achieved), `183` dropped
- **Latency (`r30_read_duration`):** `p95 = 15,540.13 ms` (expected-response `p95 = 9,630 ms`)
- **Timeout / Error Rate:** `66.10%` (`78 / 118` hit `GO_IO_TIMEOUT=15s`)
- **Finding:** Empirically confirms `VM.Standard.E2.1.Micro` (1/8 OCPU) saturates around **2.5–3 req/s** for uncached/DB-backed reads over the public internet; `api/health/ready` recovered cleanly (`200 OK`) immediately after the probe.

---

## 3. Integrated Concurrency & Failure Recovery Drills (Local)

| Drill | Method | Result | Invariant Verified |
| :--- | :--- | :--- | :--- |
| Last-item concurrency race | 10 parallel `POST /api/orders` (`pay_now`) on `p23` (`stock = 1`) | **Passed** | `1` order created (`201`), `9` rejected (`409 insufficient_stock`), `0` oversells, remaining available stock = `0` |
| Same-key idempotency race | 5 parallel `POST /api/orders` with identical `Idempotency-Key` | **Passed** | `1` distinct order created |
| Redis cache outage & recovery | `docker compose stop redis`, issue read + write, `start redis` | **Passed** | Read `200`, write `201` during outage; clean recovery |
| Backup & post-restore reconciliation | `pg_dump --clean` + `psql` restore (`smoke` run) | **Passed** | `10,014` orders intact, `0` negative stock |

---

## 4. Bottlenecks & Open Items

1. **PostgreSQL `256m` Memory Cap (`compose.yaml` / `compose.staging.yaml`):** With `shared_buffers = 128MB` and `frontend`/`api` healthchecks running `pg_class` schema introspection every 2–3s, `db` has minimal headroom above 10,000 rows and entered crash recovery (`exit code 2`) during soak startup. Raising `db` `mem_limit` to `512m–2g` and `api`/`frontend` CPU/memory caps is required before re-running the 2h soak and passing `<300ms` / `<700ms` p95 burst gates.
2. **Per-IP Rate-Limit Collapsing Behind `frontend` Proxy:** `compose.yaml` sets `GO_TRUSTED_PROXIES` on `api`, so `api` trusts container-subnet proxies. However, `cmd/web/main.go` (`proxy.Director`) explicitly deletes incoming `Forwarded` and `X-Forwarded-For` headers (`r.Header.Del("X-Forwarded-For")`) before forwarding `/api/*` to `api:5001`, causing `api` to observe `frontend`'s container IP (`172.x`) instead of per-client forwarded headers. (In staging/production behind Caddy, `/api/*` routes directly to `api:5001`, bypassing `cmd/web`.)
3. **Guest Polling Header (`r30-capacity.js`):** The initial `smoke` and `full` runs sent `X-Checkout-Token` on `GET /api/orders/{id}/payment-status` (`poll 200` failed `0 / 4,126`); `scripts/k6/r30-capacity.js` has been updated to send `X-Guest-Token` (matching `ExtractGuestToken` in `internal/httpapi/server.go`).
4. **OCI `E2.1.Micro` Production Ceiling:** Tracked in issue #124 (`VM.Standard.A1.Flex` upgrade + Cloudflare edge + off-VM backups).

---

## 5. VM Resource-Cap Sizing & Upgrade Recommendations

Do **not** remove `mem_limit` / `cpus` caps completely when running on a VM. Removing caps on a `952 MiB` `E2.1.Micro` host risks host-level swap thrashing or kernel OOM-killing `sshd`/`dockerd` (locking out SSH). Instead, keep `compose.yaml` bounded for CI (`Docker core validation`) and size `compose.staging.yaml` to the host:

| Host Shape | `db` | `api` | `frontend` | `redis` | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`VM.Standard.E2.1.Micro`** (`952 MiB` RAM, 1/8 OCPU) | `384m` | `128m`, `1.0` CPU | `128m`, `1.0` CPU | `64m–96m` | Keeps total container caps under `~750 MiB` so `~200 MiB` stays reserved for Ubuntu, `dockerd`, and `sshd`. |
| **`VM.Standard.A1.Flex`** (`12–24 GB` RAM, `2–4` OCPU, #124) | `2g–4g`, `2.0` CPU | `512m–1g`, `2.0` CPU | `512m`, `1.0` CPU | `256m` | Eliminates `db` crash-recovery OOMs and `0.5`-CPU burst throttling while still protecting the host OS from runaway leaks. |

