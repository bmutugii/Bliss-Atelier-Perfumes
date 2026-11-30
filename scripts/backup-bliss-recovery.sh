#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
PROJECT_NAME="${COMPOSE_PROJECT_NAME:-}"
DB_SERVICE="db"
DB_USER="bliss_admin"
DB_NAME="bliss_dev"
BACKUP_ROOT=".local/backups"
PASSPHRASE_FILE=""
RETENTION_DAYS=30

while [[ $# -gt 0 ]]; do
  case "$1" in
    --project-name) PROJECT_NAME="$2"; shift 2 ;;
    --db-service) DB_SERVICE="$2"; shift 2 ;;
    --db-user) DB_USER="$2"; shift 2 ;;
    --db-name) DB_NAME="$2"; shift 2 ;;
    --backup-root) BACKUP_ROOT="$2"; shift 2 ;;
    --passphrase-file) PASSPHRASE_FILE="$2"; shift 2 ;;
    --retention-days) RETENTION_DAYS="$2"; shift 2 ;;
    --repo-root) REPO_ROOT="$2"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [[ -z "${PASSPHRASE_FILE}" || ! -f "${PASSPHRASE_FILE}" ]]; then
  echo "Backup passphrase file not found: ${PASSPHRASE_FILE}" >&2
  exit 1
fi

if [[ -z "${PROJECT_NAME}" ]]; then
  echo "Project name is required (--project-name or COMPOSE_PROJECT_NAME)" >&2
  exit 1
fi

command -v docker >/dev/null 2>&1 || { echo "docker binary not found" >&2; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo "openssl binary not found" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "python3 binary not found" >&2; exit 1; }

if [[ "${BACKUP_ROOT}" = /* ]]; then
  RESOLVED_ROOT="${BACKUP_ROOT}"
else
  RESOLVED_ROOT="${REPO_ROOT}/${BACKUP_ROOT}"
fi
mkdir -p "${RESOLVED_ROOT}"

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
SUFFIX="$(python3 -c 'import uuid; print(uuid.uuid4().hex[:8])')"
BACKUP_DIR="${RESOLVED_ROOT}/backup-${STAMP}-${SUFFIX}"
STAGING_DIR="${BACKUP_DIR}/staging"
mkdir -p "${STAGING_DIR}/config" "${STAGING_DIR}/assets"

CID="$(docker ps -q --filter "label=com.docker.compose.project=${PROJECT_NAME}" --filter "label=com.docker.compose.service=${DB_SERVICE}" | head -n 1 | tr -d '[:space:]')"
if [[ -z "${CID}" ]]; then
  echo "Could not resolve container ID for ${DB_SERVICE} in project ${PROJECT_NAME}" >&2
  exit 1
fi

REMOTE_SNAP="/tmp/bliss-snap-${SUFFIX}.json"
REMOTE_DUMP="/tmp/bliss-backup-${SUFFIX}.dump"
SNAP_TAG="bliss_snap_${SUFFIX}"
SNAP_PID=""

cleanup() {
  if [[ -n "${SNAP_PID}" ]]; then
    kill "${SNAP_PID}" >/dev/null 2>&1 || true
    wait "${SNAP_PID}" >/dev/null 2>&1 || true
  fi
  docker exec "${CID}" rm -f "${REMOTE_DUMP}" "${REMOTE_SNAP}" >/dev/null 2>&1 || true
  docker exec -i "${CID}" psql -X -At -U "${DB_USER}" -d "${DB_NAME}" >/dev/null 2>&1 <<SQL || true
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE '%${SNAP_TAG}%' AND query NOT LIKE '%pg_stat_activity%' AND pid <> pg_backend_pid();
SQL
  rm -f "${BACKUP_DIR}/bundle.tar.gz"
  rm -rf "${STAGING_DIR}"
}
trap cleanup EXIT

docker exec -i "${CID}" psql -X -At -v ON_ERROR_STOP=1 -U "${DB_USER}" -d "${DB_NAME}" >/dev/null 2>&1 <<SQL &
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
\o ${REMOTE_SNAP}
SELECT json_build_object(
    'snapshot_id', pg_export_snapshot(),
    'snapshot_at_utc', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    'baseline', json_build_object(
        'orders_total', (SELECT count(*) FROM public."Order"),
        'paid_orders', (SELECT count(*) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
        'paid_total_kes', (SELECT coalesce(sum("totalKes"), 0) FROM public."Order" WHERE "paymentStatus" = 'PAID'),
        'mpesa_transactions', (SELECT count(*) FROM public."MpesaTransaction"),
        'fulfilled_orders', (SELECT count(*) FROM public.order_fulfillment WHERE status = 'fulfilled'),
        'payment_audit_records', (SELECT count(*) FROM public.payment_audit_ledger)
    )
)::text;
\o
SELECT pg_sleep(180) /* ${SNAP_TAG} */;
COMMIT;
SQL
SNAP_PID=$!

SNAP_JSON=""
for _ in $(seq 1 40); do
  RAW="$(docker exec "${CID}" cat "${REMOTE_SNAP}" 2>/dev/null || true)"
  if [[ "${RAW}" == \{* ]]; then
    SNAP_JSON="${RAW}"
    break
  fi
  sleep 0.5
done

if [[ -z "${SNAP_JSON}" ]]; then
  echo "Failed to export consistent PostgreSQL snapshot for backup" >&2
  exit 1
fi

SNAPSHOT_ID="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["snapshot_id"])' "${SNAP_JSON}")"
DUMP_PATH="${STAGING_DIR}/database.dump"

docker exec "${CID}" pg_dump --format=custom --schema=public "--snapshot=${SNAPSHOT_ID}" -U "${DB_USER}" -d "${DB_NAME}" -f "${REMOTE_DUMP}"
docker cp "${CID}:${REMOTE_DUMP}" "${DUMP_PATH}"

for rel in "compose.staging.yaml" "infra/docker/Caddyfile" "docs/templates/opening-stock.json"; do
  src="${REPO_ROOT}/${rel}"
  if [[ -e "${src}" ]]; then
    dest="${STAGING_DIR}/config/${rel}"
    mkdir -p "$(dirname "${dest}")"
    cp -r "${src}" "${dest}"
  fi
done

if [[ -e "${REPO_ROOT}/web/static" ]]; then
  mkdir -p "${STAGING_DIR}/assets/web"
  cp -r "${REPO_ROOT}/web/static" "${STAGING_DIR}/assets/web/static"
fi

TAR_PATH="${BACKUP_DIR}/bundle.tar.gz"
ENC_PATH="${BACKUP_DIR}/bundle.tar.gz.enc"
tar -czf "${TAR_PATH}" -C "${STAGING_DIR}" .
openssl enc -aes-256-cbc -pbkdf2 -salt -in "${TAR_PATH}" -out "${ENC_PATH}" -pass "file:${PASSPHRASE_FILE}"

python3 - "${SNAP_JSON}" "${DB_NAME}" "${ENC_PATH}" "${DUMP_PATH}" "${RETENTION_DAYS}" "${PASSPHRASE_FILE}" "${BACKUP_DIR}/manifest.json" <<'PY'
import datetime
import hashlib
import hmac
import json
import sys

snap_info = json.loads(sys.argv[1])
db_name = sys.argv[2]
enc_path = sys.argv[3]
dump_path = sys.argv[4]
retention_days = int(sys.argv[5])
pass_path = sys.argv[6]
manifest_path = sys.argv[7]

def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()

b = snap_info["baseline"]
baseline_ordered = {
    "orders_total": int(b["orders_total"]),
    "paid_orders": int(b["paid_orders"]),
    "paid_total_kes": int(b["paid_total_kes"]),
    "mpesa_transactions": int(b["mpesa_transactions"]),
    "fulfilled_orders": int(b["fulfilled_orders"]),
    "payment_audit_records": int(b["payment_audit_records"]),
}

body = {
    "snapshot_at_utc": str(snap_info["snapshot_at_utc"]),
    "created_at_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f0Z"),
    "database": db_name,
    "encrypted_archive": "bundle.tar.gz.enc",
    "encrypted_sha256": sha256_file(enc_path),
    "dump_sha256": sha256_file(dump_path),
    "retention_days": retention_days,
    "baseline": baseline_ordered,
}

canonical = json.dumps(body, separators=(",", ":")).encode("utf-8")
with open(pass_path, "rb") as pf:
    mac_key = hashlib.sha256(pf.read()).digest()
body["hmac_sha256"] = hmac.new(mac_key, canonical, hashlib.sha256).hexdigest()

with open(manifest_path, "w", encoding="utf-8") as mf:
    json.dump(body, mf, indent=2)
PY

find "${RESOLVED_ROOT}" -maxdepth 1 -mindepth 1 -type d -name 'backup-*' -mtime +"${RETENTION_DAYS}" -exec rm -rf {} +

echo "${BACKUP_DIR}"
