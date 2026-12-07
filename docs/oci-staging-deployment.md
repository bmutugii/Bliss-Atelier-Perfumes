# OCI Always Free Staging Deployment

**Live Staging URL:** <http://129.151.166.196/>  
**Readiness Endpoint:** <http://129.151.166.196/api/health/ready>  
**Deployed Commit:** `062f2ba` (`main`)  
**Mode:** Staging smoke rehearsal over HTTP (`:80`), Google OAuth staging credentials, NCBA sandbox base URL (`https://c2bapis.ncbagroup.com`)

---

## 1. Oracle Cloud Infrastructure (OCI) Provisioned

Provisioned in home region `af-johannesburg-1` (`KcKr:AF-JOHANNESBURG-1-AD-1`) via OCI CLI (`--auth security_token`):

- **VCN (`bliss-vcn`):** `ocid1.vcn.oc1.af-johannesburg-1.amaaaaaahsns2aqahhikpsvjmxgupzviocauzogav2c5kepjsae6pjp4sj6a`
- **Internet Gateway (`bliss-igw`):** `ocid1.internetgateway.oc1.af-johannesburg-1.aaaaaaaaplvifwllljbexnjbsffe425syxesos5jm5rxbwihovkvk4pe3dzq`
- **Public Subnet (`bliss-public-subnet`):** `ocid1.subnet.oc1.af-johannesburg-1.aaaaaaaavjymb33kwo6yribfij2n35qde5wfzshmwea4ed6rnexsoij2yfgq`
- **Security List:**
  - Ingress: TCP `22` (SSH), `80` (HTTP), `443` (HTTPS) from `0.0.0.0/0`
  - Egress: All protocols to `0.0.0.0/0`
  - PostgreSQL (`5432`) and Redis (`6379`) remain isolated on the internal Docker `private` network and are not exposed publicly.
- **Compute Instance (`bliss-atelier-vm`):**
  - OCID: `ocid1.instance.oc1.af-johannesburg-1.anvg4ljrhsns2aqcjr34h73ggtqupoio6qsfzqsofya62ltewbfumiv75x6a`
  - Shape: `VM.Standard.E2.1.Micro` (Ubuntu 24.04 `x86_64`, 50 GB boot volume) — selected automatically after `VM.Standard.A1.Flex` (2 OCPU / 12 GB and 1 OCPU / 6 GB) returned `Out of host capacity.`
  - Public IP: `129.151.166.196`

---

## 2. Host Preparation & Hardening

Configured on `ubuntu@129.151.166.196`:

1. **Swapfile:** Added a persistent `2 GB` `/swapfile` (`/etc/fstab`) to support container builds and runtime headroom on `1 GB` RAM.
2. **Host Firewall (`iptables` + `netfilter-persistent`):** Inserted `ACCEPT` rules for TCP `80` and `443` ahead of OCI Ubuntu's default `REJECT` rule and persisted them.
3. **Container Runtime:** Installed Docker Engine `29.10.1` and Docker Compose `v5.8.1` from the official Docker apt repository; added `ubuntu` to the `docker` group.
4. **Backup Principal:** Created system user `bliss-backup` (non-root, `/usr/sbin/nologin`) and added it to the `docker` group.

---

## 3. Application Build & Deployment

1. **Repository Checkout:** Cloned `https://github.com/dev-bramwel/Bliss-Atelier-Perfumes.git` (`main`, `062f2ba`) to `/opt/bliss/app`.
2. **Database & Runtime Secrets (`/opt/bliss/secrets`):**
   - Generated random 48-char hex passwords for `admin_password`, `migrator_password`, `runtime_password`, and `catalog_password`.
   - Wrote `migrator_url`, `runtime_url`, and `catalog_url` pointing to `db:5432/bliss_dev?sslmode=disable`.
3. **Environment Configuration (`/opt/bliss/.env`):**
   - `COMPOSE_PROJECT_NAME=bliss-staging`
   - `BLISS_SECRET_DIR=/opt/bliss/secrets`
   - `BLISS_BACKEND_IMAGE=bliss-backend:staging`
   - `BLISS_FRONTEND_IMAGE=bliss-frontend:staging`
   - `BLISS_POSTGRES_IMAGE=bliss-postgres:staging`
   - `POSTGRES_DB=bliss_dev` (matches `infra/docker/postgres-init.sh`)
   - `BLISS_LOCAL_DEV=1` (required by `devstack migrate` in `compose.staging.yaml`)
   - `BLISS_PROXY_BIND=0.0.0.0`, `BLISS_HTTP_PORT=80`, `BLISS_HTTPS_PORT=443`, `BLISS_SITE_ADDRESS=:80`
   - `GO_GOOGLE_CLIENT_ID`, `GO_GOOGLE_CLIENT_SECRET`, `GO_BOOTSTRAP_OWNER_EMAIL` (copied from local `.env`)
   - `GO_GOOGLE_REDIRECT_URL=http://129.151.166.196/api/auth/google/callback`
   - `GO_NCBA_BASE_URL=https://c2bapis.ncbagroup.com`
4. **Images:**
   - Built `bliss-postgres:staging` from `infra/docker/postgres.Dockerfile` on the VM.
   - Cross-compiled the 8 static `linux/amd64` Go binaries (`api`, `worker`, `migrate`, `devstack`, `web`, `fakeprovider`, `probe`, `stock`) locally with `CGO_ENABLED=0`, uploaded them to `/opt/bliss/out`, and packaged `bliss-backend:staging` / `bliss-frontend:staging` on-host using `scratch` + Alpine `ca-certificates`.
5. **Stack Launch:** Ran `docker compose -f compose.staging.yaml --env-file /opt/bliss/.env up -d`:
   - `db` (`bliss-postgres:staging`) and `redis` (`redis:7-alpine`) healthy
   - `migrate` (`devstack migrate`) completed with exit code `0`
   - `api`, `frontend`, and `proxy` (`caddy:2.8.4-alpine`) running and serving on `:80` / `:443`

---

## 4. Automated Daily Backup Schedule

Installed the systemd backup timer via `scripts/install-backup-schedule.sh`:

- **Passphrase:** Generated `/etc/bliss-atelier/backup.key` (`root:bliss-backup`, mode `0640`)
- **Backup Root:** `/var/backups/bliss-atelier` (`bliss-backup:bliss-backup`, mode `0750`)
- **Timer:** `bliss-atelier-backup.timer` enabled and active (`daily at 02:00`, running as `bliss-backup`)
- **Off-VM Object Storage Sync:**
  - Bucket: `bliss-atelier-backups` (OCI Always Free Standard Object Storage, `NoPublicAccess`, namespace `axedufbnmtcu`)
  - Write-only Pre-Authenticated Request (`AnyObjectWrite`, expires `2027-12-06T00:00:00Z`) stored at `/etc/bliss-atelier/oci-backup-par` (`root:bliss-backup`, mode `0640`)
  - Systemd drop-in `/etc/systemd/system/bliss-atelier-backup.service.d/oci-sync.conf` invokes `scripts/sync-backups-to-oci.sh` via `ExecStartPost` after each backup (`OCI_BACKUP_SYNC_OK synced=4` verified for `2026-12-03` through `2026-12-06`).
  - Remote Retention Lifecycle Policy: `scripts/oci-backup-lifecycle.json` (`expire-backups-after-30-days`: `DELETE` `backup-*` objects after `30` days, matching `RETENTION_DAYS=30`) applied on `bliss-atelier-backups` with IAM policy `bliss-objectstorage-lifecycle` (`Allow service objectstorage-af-johannesburg-1 to manage object-family in tenancy`) and verified via `oci os object-lifecycle-policy get`.

---

## 5. Verification

Verified externally from the public internet after startup:

- `GET http://129.151.166.196/api/health/ready` → `HTTP/1.1 200 OK` (`{"status":"ready"}`)
- `GET http://129.151.166.196/` → `HTTP 200` (`16028` bytes)

---

## 6. Go-Live Cutover Checklist

When ready to promote from HTTP IP rehearsal to production:

1. Point your domain's `A` record to `129.151.166.196`.
2. Update `/opt/bliss/.env`:
   - Set `BLISS_SITE_ADDRESS=<your-domain>` so Caddy provisions automatic TLS certificates on `:443`.
   - Replace `GO_GOOGLE_CLIENT_ID`, `GO_GOOGLE_CLIENT_SECRET`, and set `GO_GOOGLE_REDIRECT_URL=https://<your-domain>/api/auth/google/callback`.
   - Set live `GO_NCBA_*` Till STK credentials and `GO_NCBA_CALLBACK_URL`.
3. Recreate the stack:
   ```bash
   cd /opt/bliss/app
   docker compose -f compose.staging.yaml --env-file /opt/bliss/.env up -d
   ```
