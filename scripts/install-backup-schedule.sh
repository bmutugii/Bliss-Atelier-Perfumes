#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
ACTION=""
MODE="systemd"
RUN_USER=""
AT_TIME="02:00"
PROJECT_NAME="bliss-staging"
BACKUP_ROOT="/var/backups/bliss-atelier"
PASSPHRASE_FILE="/etc/bliss-atelier/backup.key"
SYSTEMD_DIR="/etc/systemd/system"
CRON_FILE="/etc/cron.d/bliss-atelier-backup"
CRON_LAYOUT="crond"
SERVICE_NAME="bliss-atelier-backup"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --install) ACTION="install"; shift ;;
    --status) ACTION="status"; shift ;;
    --uninstall) ACTION="uninstall"; shift ;;
    --mode) MODE="$2"; shift 2 ;;
    --user) RUN_USER="$2"; shift 2 ;;
    --at) AT_TIME="$2"; shift 2 ;;
    --project-name) PROJECT_NAME="$2"; shift 2 ;;
    --backup-root) BACKUP_ROOT="$2"; shift 2 ;;
    --passphrase-file) PASSPHRASE_FILE="$2"; shift 2 ;;
    --repo-root) REPO_ROOT="$2"; shift 2 ;;
    --systemd-dir) SYSTEMD_DIR="$2"; shift 2 ;;
    --cron-file) CRON_FILE="$2"; shift 2 ;;
    --cron-layout) CRON_LAYOUT="$2"; shift 2 ;;
    --service-name) SERVICE_NAME="$2"; shift 2 ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [[ -z "${ACTION}" ]]; then
  ACTION="install"
fi

if [[ "${MODE}" != "systemd" && "${MODE}" != "cron" ]]; then
  echo "Unsupported --mode: ${MODE} (expected systemd or cron)" >&2
  exit 2
fi

if [[ "${ACTION}" == "uninstall" ]]; then
  if [[ "${MODE}" == "systemd" ]]; then
    if command -v systemctl >/dev/null 2>&1; then
      systemctl disable --now "${SERVICE_NAME}.timer" >/dev/null 2>&1 || true
    fi
    rm -f "${SYSTEMD_DIR}/${SERVICE_NAME}.service" "${SYSTEMD_DIR}/${SERVICE_NAME}.timer"
    if command -v systemctl >/dev/null 2>&1; then
      systemctl daemon-reload >/dev/null 2>&1 || true
    fi
  else
    rm -f "${CRON_FILE}"
  fi
  printf '{"service":"%s","mode":"%s","status":"uninstalled"}\n' "${SERVICE_NAME}" "${MODE}"
  exit 0
fi

if [[ "${ACTION}" == "status" ]]; then
  if [[ "${MODE}" == "systemd" ]]; then
    UNIT_FILE="${SYSTEMD_DIR}/${SERVICE_NAME}.service"
    TIMER_FILE="${SYSTEMD_DIR}/${SERVICE_NAME}.timer"
    if [[ ! -f "${UNIT_FILE}" || ! -f "${TIMER_FILE}" ]]; then
      printf '{"service":"%s","mode":"systemd","installed":false,"enabled":"missing","active":"inactive"}\n' "${SERVICE_NAME}"
      exit 0
    fi
    ENABLED_STATE="unavailable"
    ACTIVE_STATE="unavailable"
    if command -v systemctl >/dev/null 2>&1; then
      ENABLED_STATE="$(systemctl is-enabled "${SERVICE_NAME}.timer" 2>/dev/null || true)"
      ACTIVE_STATE="$(systemctl is-active "${SERVICE_NAME}.timer" 2>/dev/null || true)"
    fi
    IS_INSTALLED="false"
    if [[ "${ENABLED_STATE}" == "enabled" && "${ACTIVE_STATE}" == "active" ]]; then
      IS_INSTALLED="true"
    fi
    USER_VAL="$(sed -n 's/^User=//p' "${UNIT_FILE}" | head -n 1)"
    CAL_VAL="$(sed -n 's/^OnCalendar=//p' "${TIMER_FILE}" | head -n 1)"
    printf '{"service":"%s","mode":"systemd","installed":%s,"enabled":"%s","active":"%s","principal_user":"%s","unattended":%s,"schedule":"%s","unit_file":"%s"}\n' "${SERVICE_NAME}" "${IS_INSTALLED}" "${ENABLED_STATE}" "${ACTIVE_STATE}" "${USER_VAL}" "${IS_INSTALLED}" "${CAL_VAL}" "${TIMER_FILE}"
  else
    if [[ ! -f "${CRON_FILE}" ]]; then
      printf '{"service":"%s","mode":"cron","installed":false}\n' "${SERVICE_NAME}"
      exit 0
    fi
    LINE="$(grep -v '^#' "${CRON_FILE}" | head -n 1 || true)"
    printf '{"service":"%s","mode":"cron","installed":true,"unattended":true,"cron_file":"%s","entry":"%s"}\n' "${SERVICE_NAME}" "${CRON_FILE}" "${LINE//\"/\\\"}"
  fi
  exit 0
fi

if [[ -z "${RUN_USER}" ]]; then
  echo "--user is required to configure an explicit least-privilege unattended account" >&2
  exit 1
fi

if [[ "${RUN_USER}" == "root" ]]; then
  echo "Unattended backup user must be a dedicated non-root least-privilege account" >&2
  exit 1
fi

RUN_UID="$(id -u "${RUN_USER}" 2>/dev/null || true)"
if [[ -z "${RUN_UID}" || "${RUN_UID}" == "0" ]]; then
  echo "User '${RUN_USER}' does not exist or resolves to UID 0 (root is forbidden)" >&2
  exit 1
fi

if [[ ! -f "${PASSPHRASE_FILE}" ]]; then
  echo "Backup passphrase file not found: ${PASSPHRASE_FILE}" >&2
  exit 1
fi

if ! su -s /bin/sh "${RUN_USER}" -c "test -r '${PASSPHRASE_FILE}'" >/dev/null 2>&1; then
  echo "User '${RUN_USER}' cannot read passphrase file: ${PASSPHRASE_FILE}" >&2
  exit 1
fi

mkdir -p "${BACKUP_ROOT}"
if ! su -s /bin/sh "${RUN_USER}" -c "test -w '${BACKUP_ROOT}'" >/dev/null 2>&1; then
  echo "User '${RUN_USER}' cannot write to backup root: ${BACKUP_ROOT}" >&2
  exit 1
fi

if ! su -s /bin/sh "${RUN_USER}" -c "docker info >/dev/null 2>&1"; then
  echo "User '${RUN_USER}' cannot access Docker daemon (add user to docker group or rootless socket)" >&2
  exit 1
fi

BACKUP_SCRIPT="${SCRIPT_DIR}/backup-bliss-recovery.sh"
if [[ -w "${BACKUP_SCRIPT}" ]]; then
  chmod +x "${BACKUP_SCRIPT}"
fi

HH="${AT_TIME%%:*}"
MM="${AT_TIME##*:}"
if [[ -z "${HH}" || -z "${MM}" || "${HH}" == "${AT_TIME}" ]]; then
  echo "Invalid --at format '${AT_TIME}', expected HH:MM" >&2
  exit 2
fi

CMD="bash \"${BACKUP_SCRIPT}\" --project-name \"${PROJECT_NAME}\" --backup-root \"${BACKUP_ROOT}\" --passphrase-file \"${PASSPHRASE_FILE}\" --repo-root \"${REPO_ROOT}\""

if [[ "${MODE}" == "systemd" ]]; then
  if ! command -v systemctl >/dev/null 2>&1; then
    echo "systemctl is required for --mode systemd; use --mode cron on non-systemd hosts" >&2
    exit 1
  fi

  mkdir -p "${SYSTEMD_DIR}"
  cat >"${SYSTEMD_DIR}/${SERVICE_NAME}.service" <<EOF
[Unit]
Description=Bliss Atelier daily encrypted off-volume backup (24h RPO)
After=docker.service
Requires=docker.service

[Service]
Type=oneshot
User=${RUN_USER}
WorkingDirectory=${REPO_ROOT}
ExecStart=/usr/bin/env bash ${BACKUP_SCRIPT} --project-name ${PROJECT_NAME} --backup-root ${BACKUP_ROOT} --passphrase-file ${PASSPHRASE_FILE} --repo-root ${REPO_ROOT}
EOF

  cat >"${SYSTEMD_DIR}/${SERVICE_NAME}.timer" <<EOF
[Unit]
Description=Daily Bliss Atelier backup timer (24h RPO)

[Timer]
OnCalendar=*-*-* ${HH}:${MM}:00
Persistent=true

[Install]
WantedBy=timers.target
EOF

  systemctl daemon-reload
  systemctl enable --now "${SERVICE_NAME}.timer"
  if ! systemctl is-enabled --quiet "${SERVICE_NAME}.timer" || ! systemctl is-active --quiet "${SERVICE_NAME}.timer"; then
    echo "Failed to enable or activate ${SERVICE_NAME}.timer" >&2
    exit 1
  fi

  printf '{"service":"%s","mode":"systemd","installed":true,"enabled":"enabled","active":"active","principal_user":"%s","unattended":true,"schedule":"daily at %s"}\n' "${SERVICE_NAME}" "${RUN_USER}" "${AT_TIME}"
else
  mkdir -p "$(dirname "${CRON_FILE}")"
  if [[ "${CRON_LAYOUT}" == "busybox" ]]; then
    printf '%d %d * * * %s\n' "$((10#${MM}))" "$((10#${HH}))" "${CMD}" >"${CRON_FILE}"
    chmod 0600 "${CRON_FILE}"
  else
    printf 'SHELL=/bin/bash\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n%d %d * * * %s %s\n' "$((10#${MM}))" "$((10#${HH}))" "${RUN_USER}" "${CMD}" >"${CRON_FILE}"
    chmod 0644 "${CRON_FILE}"
  fi
  printf '{"service":"%s","mode":"cron","installed":true,"principal_user":"%s","unattended":true,"schedule":"daily at %s","cron_file":"%s"}\n' "${SERVICE_NAME}" "${RUN_USER}" "${AT_TIME}" "${CRON_FILE}"
fi
