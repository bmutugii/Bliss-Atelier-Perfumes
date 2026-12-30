# Runbook: Backups, Isolated Restore, Data Retention & Secret Rotation

**Scope:** Database, configuration, catalog/media assets, and runtime secrets (`compose.staging.yaml`, Kubernetes PVCs, and future single-node VM deployments).  
**Retention Standard:** Aligned with [R01 Approved Retention Policy](../release-scope-decisions.md#approved-retention-policy).

---

## 1. Backup Scope & Schedule

| Asset                 | Source                                                                                | Off-Volume Target                                                     | Encryption & Integrity                                                            | Retention       |
| --------------------- | ------------------------------------------------------------------------------------- | --------------------------------------------------------------------- | --------------------------------------------------------------------------------- | --------------- |
| PostgreSQL database   | `pg_dump --format=custom --schema=public --snapshot=<id>`                             | `BLISS_BACKUP_DIR/backup-<UTC>/bundle.tar.gz.enc`                     | AES-256-CBC + PBKDF2 (`openssl`) + keyed HMAC-SHA256 & SHA-256 in `manifest.json` | Rolling 30 days |
| Runtime configuration | `compose.staging.yaml`, `infra/docker/Caddyfile`, `docs/templates/opening-stock.json` | Bundled inside `bundle.tar.gz.enc` (excluding plaintext secret files) | AES-256-CBC + PBKDF2 + keyed HMAC-SHA256                                          | Rolling 30 days |
| Catalog/media assets  | `web/static` (and persistent media directory when configured)                         | Bundled inside `bundle.tar.gz.enc`                                    | AES-256-CBC + PBKDF2 + keyed HMAC-SHA256                                          | Rolling 30 days |

**RPO / RTO Baseline (Single-Node Logical Backup):**

- **Target RPO:** 24 hours (daily scheduled dump), paired with post-backup provider payment reconciliation for transactions settled after the last dump.
- **Target RTO:** ≤ 30 minutes for isolated DB/config/asset restore, retention re-application, and post-backup reconciliation.

### Scheduling Daily 24-Hour Backups

#### Linux Hosts (Primary Supported Unattended Path)

Provision a dedicated non-root least-privilege user (`bliss-backup`) with membership in the `docker` group, `0400` read access to the passphrase file, and `0700` write access to the off-volume backup root, then install the daily `systemd` timer (or `cron` job):

```bash
sudo ./scripts/install-backup-schedule.sh \
  --install --mode systemd --user bliss-backup --at 02:00 \
  --project-name bliss-staging \
  --backup-root /var/backups/bliss-atelier \
  --passphrase-file /etc/bliss-atelier/backup.key
```

`install-backup-schedule.sh` rejects `root` (UID `0`) and verifies before registering that the target user can access Docker, read the passphrase file, and write to the backup directory. Use `--mode cron` for hosts without `systemd`, `--status` to inspect, and `--uninstall` to remove. Unattended production 24-hour RPO enforcement remains blocked until a cloud VM and off-site object storage are provisioned.

#### Windows Hosts (Elevated Administrator Required for Unattended)

Register an unattended daily 24-hour Task Scheduler job on Windows hosts from an **elevated Administrator prompt** using a dedicated least-privilege service account (member of `docker-users`, read-only access to the passphrase file, write access to the off-volume backup directory):

```powershell
# Option A: Dedicated service account with Password logon (runs whether logged in or logged out)
$cred = Get-Credential -UserName '.\bliss-backup' -Message 'Enter service account password'
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\Install-BackupSchedule.ps1 `
  -Install -At 02:00 -LogonType Password -Credential $cred `
  -ComposeFile compose.staging.yaml -ProjectName bliss-staging `
  -BackupRoot <off-volume-dir> -PassphraseFile <path-to-backup-passphrase>

# Option B: S4U logon (runs whether logged in or logged out without storing a password; requires Administrator to register)
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\Install-BackupSchedule.ps1 `
  -Install -At 02:00 -LogonType S4U -RunAsUser '.\bliss-backup' `
  -ComposeFile compose.staging.yaml -ProjectName bliss-staging `
  -BackupRoot <off-volume-dir> -PassphraseFile <path-to-backup-passphrase>
```

(`-LogonType Interactive` is for non-elevated local manual testing only; it does not run after logout.)

### Running an Off-Volume Encrypted Backup

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\Backup-BlissRecovery.ps1 `
  -ComposeFile compose.staging.yaml `
  -ProjectName <project> `
  -DbName <database> `
  -BackupRoot <off-volume-dir> `
  -PassphraseFile <path-to-backup-passphrase>
```

The script removes all unencrypted `.dump` and `.tar.gz` intermediates before exiting and prunes backup directories older than 30 days. Store `<path-to-backup-passphrase>` outside the backup directory and outside runtime Docker volumes.

---

## 2. Isolated Restore & Post-Backup Reconciliation

> [!CAUTION]
> Never reopen customer/staff traffic on a restored database until **both** (a) R01 retention rules have been re-applied and (b) payments settled after the backup timestamp have been reconciled against provider evidence.

1. **Verify integrity & restore into an isolated environment:**

   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\Restore-BlissRecovery.ps1 `
     -BackupDir <backup-dir> `
     -PassphraseFile <path-to-backup-passphrase> `
     -ComposeFile compose.staging.yaml `
     -ProjectName <isolated-project> `
     -DbName <database> `
     -ArtifactsTargetDir <restored-config-and-assets-dir> `
     -ApplyRetention $true
   ```

   This verifies the keyed `hmac_sha256` and `encrypted_sha256` / `dump_sha256` against `manifest.json` before decryption, restores `config/` and `assets/` to `-ArtifactsTargetDir`, initializes the schema via `migrate`, restores `database.dump` (`--data-only --disable-triggers --exit-on-error`), executes `devstack apply-retention`, and verifies pre-backup counts and KES totals.

2. **Reapply data-lifecycle retention (automatic in `worker` & `Restore-BlissRecovery.ps1`):**
   - In normal runtime operation, `cmd/worker` executes `ApplyRetentionPolicy` on startup and every hour (`retention_sweep_completed`). `devstack apply-retention` also runs automatically during `Restore-BlissRecovery.ps1`.
   - Scrubs `Order` (`customerName`, `customerPhone`, `deliveryLocation`, `notes`), `payment_attempt.phone`, and resolved/dismissed `payment_exception.customer_phone` to `[redacted]` / `NULL` on completed/expired/cancelled orders older than **90 days**, excluding orders with open `payment_exception`, active `exchange_request`, or unresolved `payment_attempt` rows.
   - Financial facts (`totalKes`, `order_item`, `MpesaTransaction`, `payment_audit_ledger`, `stock_entry`) are preserved for **7 years**.
   - `admin_audit_log` rows for non-financial security/admin resources older than **12 months** and expired `idempotency_key` rows (`> 7 days` past expiry) are purged; financial-supporting `admin_audit_log` rows (`order`, `payment`, `payment_exception`, `payment_audit_ledger`, `exchange_request`, `catalog_product`, `stock_control`, `stock_batch`) are preserved for **7 years**.

3. **Reconcile post-backup payments against provider evidence:**
   - Query NCBA / Daraja settlement statements or `QuerySTK` / `QueryReceipt` for the window `[manifest.snapshot_at_utc, restore_time_utc]`.
   - For orders created before backup (`PENDING` in restored DB) and settled after backup: settle via `POST /api/admin/payments/manual-settlement` (Owner-authenticated) or automated reconciler so `Order.paymentStatus = 'PAID'`, `MpesaTransaction` receipt, committed `stock_reservation`, and `payment_audit_ledger` are recorded without issuing duplicate STK prompts.
   - For orders both created and paid _after_ the backup (missing from the restored snapshot): record an incident, reconstruct the order/settlement from provider evidence, and notify the customer/operations owner.
   - For orders created _after_ the backup that have no settled payment (including before an incompatible-migration rollback): preserve/export the pre-restore `Order`, `order_item`, `delivery_quote`, and `payment_attempt` records from the outgoing database before decommissioning it, verify no late provider settlement arrived, and coordinate with the operations owner to notify affected customers and handle any follow-up order recreation or closure before reopening traffic.

---

## 3. Secret Rotation Procedure

Rotate secrets quarterly or immediately upon suspected exposure. Never reuse credentials across environments.

1. **PostgreSQL role credentials (`bliss_runtime`, `bliss_catalog`, `bliss_migrator`):**
   - Generate new 256-bit hex passwords.
   - Apply `ALTER ROLE <role> WITH PASSWORD '<new>';` in PostgreSQL.
   - Update the mounted secret files (`runtime_password`, `runtime_url`, `catalog_password`, `migrator_password`, `migrator_url`).
   - Recreate dependent containers (`docker compose -f compose.staging.yaml up -d --force-recreate --wait app proxy`).
   - Verify old password fails authentication and `/api/health/ready` returns `200`.
2. **Application & provider secrets (`GO_NCBA_*`, `GO_GOOGLE_CLIENT_SECRET`, `BLISS_BACKUP_KEY_FILE`):**
   - Provision the new credential in the provider console alongside the old one when supported, update the secret store, roll `app`, verify `/api/health/ready` and callback validation, then revoke the old credential.
