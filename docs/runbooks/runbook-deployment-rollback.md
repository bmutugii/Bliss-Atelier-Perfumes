# Runbook: Controlled Staging Promotion, Cutover & Rollback (R28)

## Scope

Covers promoting verified CI container images to staging/production (`compose.staging.yaml`), enforcing single-writer Go cutover, protecting secrets, and executing a compatible image rollback.

## 1. Promote a Passing Build Candidate (No Rebuild)

1. Identify a passing `Docker core validation` run on `develop` or `main` (`run_id` and 40-char `source_commit`).
2. Trigger `.github/workflows/release-promote.yaml` via `workflow_dispatch` with `run_id` and `source_commit`.
   - The workflow downloads `docker-build-<source_commit>-<run_id>-*`, verifies each `.tar` SHA-256 and loaded `imageId` against `build-manifest.json`, pushes digest-pinned images to GHCR (`ghcr.io/<owner>/bliss-{app,postgres}`), and emits SLSA/OCI build provenance attestations.
   - Never promote an artifact from a failed CI run or an untrusted PR.

## 2. Isolated Secrets & Single-Writer Guard

- Store environment secrets outside the repository in `$BLISS_SECRET_DIR` (`0400` permissions) and GitHub `staging` / `production` environments — never reuse `.local/dev` secrets or PR workflow tokens.
- `compose.staging.yaml` excludes both `legacy/` (Express) and `fake-provider` so there are **no** concurrent legacy/Go database writers and **no** shadow STK initiation.
- `compose.staging.yaml` runs the standalone `/app/migrate deploy` job using pre-provisioned least-privilege roles (`bliss_migrator`, `bliss_runtime`, `bliss_catalog`) under advisory locks `477418744910` and `72707369` without `BLISS_LOCAL_DEV=1` or `devstack migrate`.

## 3. Same-Origin HTTPS / Cloudflare Edge Routing

- `proxy` (`infra/docker/Caddyfile`) routes storefront, `/health/*`, and `/api/*` traffic to the unified `app:8080` service on a single origin, blocks `/metrics` at the edge (`404`), and preserves M-Pesa/NCBA callbacks (`/api/mpesa/callback`, `/api/payments/ncba/ipn`) and Google OAuth (`/api/auth/google/callback`).
- When fronted by Cloudflare Free Tier DNS/TLS or an always-on VM `cloudflared` tunnel, restrict `GO_TRUSTED_PROXIES` to the proxy/tunnel subnet.

## 4. Controlled Rollout & Compatible Image Rollback

1. **Promote (vN → vN+1):**
   ```bash
   export BLISS_APP_IMAGE=ghcr.io/<owner>/bliss-app@sha256:<vN+1>
   docker compose -f compose.staging.yaml up -d --wait migrate app proxy
   ```
   `app` drains in-flight requests and stops background workers (`stop_grace_period: 20s`) before exiting; `migrate` must exit `0` before `app` starts.
2. **Rollback (vN+1 → vN):**
   Inspect the SQL for all intervening migrations between `vN` and `vN+1` to verify full schema and query compatibility with `vN` (do not rely on `bliss_schema_migrations` metadata or additive status alone; if compatibility cannot be verified, execute `runbook-backup-restore-rotation.md`—including Section 2, step 3 post-backup recovery/reconciliation—instead of an image rollback), then re-pin `BLISS_APP_IMAGE` to the previous verified `@sha256:<vN>` digest:
   ```bash
   export BLISS_APP_IMAGE=ghcr.io/<owner>/bliss-app@sha256:<vN>
   docker compose -f compose.staging.yaml up -d --wait app proxy
   curl -fsS https://<domain>/api/health/ready
   ```
3. Verify `/api/health/ready` returns `200` and inspect `bliss_schema_migrations` + in-flight orders before reopening traffic.
