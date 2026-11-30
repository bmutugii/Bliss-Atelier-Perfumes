# R27 Evidence: Backups, Restore and Secrets/Data Lifecycle

**Issue:** [#33](https://github.com/dev-bramwel/Bliss-Atelier-Perfumes/issues/33) (`BAP-017`)  
**Environment:** **Local disposable Docker rehearsal** (public cloud host and external object storage remain blocked; see Data-Loss & Single-Node Availability Gaps below).

---

## Deliverables Implemented

1. **Encrypted Off-Volume Backup, Daily Schedule & Isolated Restore:**
   - [`scripts/Backup-BlissRecovery.ps1`](../../scripts/Backup-BlissRecovery.ps1): Exports a consistent PostgreSQL `REPEATABLE READ` snapshot (`pg_export_snapshot()`), captures `snapshot_at_utc` and baseline counts from that exact snapshot, dumps `public` schema (`pg_dump --format=custom --schema=public --snapshot=<id>`), bundles non-secret runtime configuration (`compose.staging.yaml`, `infra/docker/Caddyfile`, `docs/templates/opening-stock.json`) and static assets (`web/static`) outside runtime Docker volumes; encrypts with AES-256-CBC + PBKDF2 (`openssl`); authenticates the canonical manifest payload (binding `snapshot_at_utc`, `baseline`, `encrypted_sha256`, and `dump_sha256`) with keyed HMAC-SHA256 (`hmac_sha256`); deletes plaintext intermediates; and prunes backups older than 30 days.
   - [`scripts/backup-bliss-recovery.sh`](../../scripts/backup-bliss-recovery.sh) & [`scripts/install-backup-schedule.sh`](../../scripts/install-backup-schedule.sh): Primary Linux unattended backup and scheduling path (`systemd` timer or `cron`). Rejects `root` (UID `0`), verifies least-privilege user access to Docker, passphrase file, and backup root before registering, and produces the same AES-256-CBC + HMAC-SHA256 backup bundle format.
   - [`scripts/Install-BackupSchedule.ps1`](../../scripts/Install-BackupSchedule.ps1): Windows Task Scheduler installer/inspector/uninstaller with explicit principal and logon mode (`Password` or `S4U` for unattended execution under Administrator elevation; `Interactive` for local manual testing only).
   - [`scripts/Restore-BlissRecovery.ps1`](../../scripts/Restore-BlissRecovery.ps1): Verifies keyed `hmac_sha256` over the canonical manifest and `encrypted_sha256` before decryption, restores `config/` and `assets/` to `-ArtifactsTargetDir`, initializes the target schema via `migrate`, truncates `public` tables, restores data (`pg_restore --data-only --disable-triggers --exit-on-error`), runs `devstack apply-retention` before reopening access, and verifies restored counts/totals against the manifest.
2. **R01 Retention Enforcement (`worker` recurring sweep + `devstack apply-retention`):**
   - [`internal/orders/retention.go`](../../internal/orders/retention.go), [`internal/orders/retention_test.go`](../../internal/orders/retention_test.go), & [`internal/process/process.go`](../../internal/process/process.go): Runs on worker startup and hourly via `runRetentionSweep` (and on restore via `devstack apply-retention`). Scrubs `Order` (`customerName`, `customerPhone`, `deliveryLocation`, `notes`), `payment_attempt.phone`, and resolved/dismissed `payment_exception.customer_phone` on eligible orders older than 90 days (excluding orders with open `payment_exception`, active `exchange_request`, or unresolved `payment_attempt` rows), preserves financial ledger/receipt/order-total rows and financial-supporting `admin_audit_log` rows for 7 years, purges non-financial `admin_audit_log` rows older than 12 months, and removes stale expired `idempotency_key` rows.
3. **End-to-End Verification Drill & Operator Runbook:**
   - [`scripts/Test-BackupRestoreAndRotation.ps1`](../../scripts/Test-BackupRestoreAndRotation.ps1)
   - [`docs/runbooks/runbook-backup-restore-rotation.md`](../runbooks/runbook-backup-restore-rotation.md)

---

## Verification Results (Local Rehearsal)

Executed `powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\Test-BackupRestoreAndRotation.ps1 -BackendTag r27-local -PostgresTag local` (exited `0`):

- **Measured RPO / RTO:**
  - **Target RPO:** 24 hours (daily logical `pg_dump` + config/asset snapshot), paired with post-backup provider payment reconciliation.
  - **Target RTO:** ≤ 30 minutes.
  - **Measured Local Restore RTO:** **30.88 seconds** (canonical manifest HMAC-SHA256 + SHA-256 verification, decryption, config/asset restore, `migrate`, `pg_restore`, `apply-retention`, and baseline count verification into an isolated target stack).
- **Tamper Rejection & Config/Asset Restore:**
  - Negative controls confirmed both (a) altering a byte in `bundle.tar.gz.enc` with recomputed `encrypted_sha256` and (b) altering `snapshot_at_utc` in `manifest.json` with untouched ciphertext are rejected by keyed `hmac_sha256` verification before decryption.
  - Confirmed `config/compose.staging.yaml`, `config/infra/docker/Caddyfile`, and `assets/web/static` were restored to the explicit target directory.
- **Counts, Receipts & Totals Verification:**
  - Restored baseline matched `manifest.json` (captured from the same `pg_export_snapshot()` transaction as `pg_dump`).
  - Re-applied R01 retention rules on the restored DB: the `>95d` completed order's `Order.customerPhone`, `payment_attempt.phone`, and resolved `payment_exception.customer_phone` were redacted to `[redacted]`, the `>95d` order with an `open` `payment_exception` preserved its customer phones, the `>370d` non-financial `admin_audit_log` row was purged, and the `>370d` financial-supporting `admin_audit_log` row (`payment_exception`) was preserved for 7 years.
- **Daily 24-Hour Backup Schedule Verification:**
  - Verified Windows negative control (`Install-BackupSchedule.ps1 -LogonType Password` without `-Credential` rejected).
  - Verified Linux unattended schedule enforcement (`scripts/install-backup-schedule.sh --user root` rejected).
  - Registered a daily `cron` schedule inside an isolated Linux container under dedicated non-root user `blissbackup` (with Docker socket group access, read-only passphrase file, and writable backup root), started `crond`, confirmed `crond.log` recorded execution under `blissbackup`, and verified the scheduled run produced a valid encrypted `bundle.tar.gz.enc` and HMAC-authenticated `manifest.json`.
- **Post-Backup Payment Reconciliation:**
  - Simulated an M-Pesa settlement (`Order B`, `RCPT-R27-B`) collected after backup `T0`. After restoring `T0` into the isolated target, reconciled `Order B` against provider evidence (`MpesaTransaction`, `Order.paymentStatus = 'PAID'`, committed `stock_reservation`, `payment_audit_ledger`), and confirmed `GET /api/orders/<id>/payment-status` (with `X-Guest-Token`) returned `PAID` with `receiptNumber: "RCPT-R27-B"` and `paid_orders = 4`.
- **Secret Rotation Exercise:**
  - Rotated `bliss_runtime` and `bliss_catalog` PostgreSQL passwords and updated mounted secret files (`runtime_password`, `runtime_url`, `catalog_password`, `catalog_url`).
  - Confirmed the old `bliss_runtime` password was rejected over TCP (`scram-sha-256` authentication failure), recreated `api`, `frontend`, and `proxy`, and verified `GET /api/health/ready` and `GET /api/catalog` returned `200`.

Also verified `go vet ./...` and `go test ./cmd/devstack/... ./internal/orders/...` (unit tests passed; DB integration tests in `internal/orders` skip unless `GO_TEST_DATABASE_URL` is configured).

---

## Schema, Config & API Changes

- **Schema / API Changes:** None (not applicable; `ApplyRetentionPolicy` operates on existing `Order`, `order_fulfillment`, `payment_exception`, `exchange_request`, `payment_attempt`, `admin_audit_log`, and `idempotency_key` tables).
- **CLI Addition:** Added `devstack apply-retention` in [`cmd/devstack/main.go`](../../cmd/devstack/main.go).
- **Rollback:** Reverting the PR removes `apply-retention`, `internal/orders/retention.go`, and the R27 scripts/docs with zero schema impact.

---

## Data-Loss & Single-Node Availability Gaps

1. **Logical Dump RPO Window (24h):** Between daily `pg_dump` snapshots, orders both *created and settled* after `T0` are absent from the dump and must be reconstructed from provider settlement statements (orders created before `T0` and settled after `T0` are recovered cleanly via post-backup reconciliation). Closing this gap to seconds requires continuous WAL archiving (`pgBackRest` / `wal-g`) to off-host object storage.
2. **Single-Node Availability, Off-Site Storage & Unattended 24h RPO Blocker:** Per [`docs/adr/003-zero-budget-hosting.md`](../adr/003-zero-budget-hosting.md), no public VM or external object storage bucket (OCI Object Storage / S3 / R2) is provisioned yet. While [`scripts/Install-BackupSchedule.ps1`](../../scripts/Install-BackupSchedule.ps1) delivers and verifies the daily 24h host schedule registration locally, **live unattended 24h production RPO enforcement remains blocked** until a production host and off-site storage are provisioned.
3. **Live Daraja / Production Credentials:** Post-backup reconciliation and secret rotation were exercised in a disposable local Docker staging topology; live NCBA/Daraja settlement queries and production OAuth/DB secret rotation remain unverified until production onboarding completes.
