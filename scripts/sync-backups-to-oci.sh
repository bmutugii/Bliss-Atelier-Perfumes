#!/usr/bin/env bash
set -euo pipefail

BACKUP_ROOT="${1:-/var/backups/bliss-atelier}"
PAR_FILE="${2:-/etc/bliss-atelier/oci-backup-par}"

if [[ ! -r "${PAR_FILE}" ]]; then
  echo "PAR file not readable: ${PAR_FILE}" >&2
  exit 1
fi

PAR_URL="$(tr -d '[:space:]' < "${PAR_FILE}")"
if [[ -z "${PAR_URL}" ]]; then
  echo "PAR file is empty: ${PAR_FILE}" >&2
  exit 1
fi
[[ "${PAR_URL}" == */ ]] || PAR_URL="${PAR_URL}/"

if [[ ! -d "${BACKUP_ROOT}" ]]; then
  echo "Backup root not found: ${BACKUP_ROOT}" >&2
  exit 1
fi

command -v curl >/dev/null 2>&1 || { echo "curl binary not found" >&2; exit 1; }

synced=0
for dir in "${BACKUP_ROOT}"/backup-*; do
  [[ -d "${dir}" ]] || continue
  if [[ -f "${dir}/.oci-synced" ]]; then
    continue
  fi
  name="$(basename "${dir}")"
  for artifact in manifest.json bundle.tar.gz.enc; do
    file_path="${dir}/${artifact}"
    if [[ ! -f "${file_path}" ]]; then
      echo "Missing expected backup artifact: ${file_path}" >&2
      exit 1
    fi
    curl -fsS --retry 3 --retry-delay 2 -T "${file_path}" "${PAR_URL}${name}/${artifact}" >/dev/null
  done
  touch "${dir}/.oci-synced"
  synced=$((synced + 1))
done

echo "OCI_BACKUP_SYNC_OK synced=${synced}"
