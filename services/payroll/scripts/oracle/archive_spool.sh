#!/usr/bin/env bash
# [T082] Pembungkus archive_spool.sql: spool arsip legacy ke folder KOSONG lalu `archive manifest`.
# Pemakaian: archive_spool.sh <folder-tujuan>
# Env: ORACLE_HOST ORACLE_PORT ORACLE_SERVICE MGTDAT_USERNAME MGTDAT_PASSWORD (muat dulu dari .env: set -a; . .env; set +a);
#      SQLPLUS (default: sqlplus, Instant Client >= 12.2); ARCHIVE_BIN (default: go run ./cmd/archive, jalankan dari services/payroll).
# Kredensial dikirim lewat stdin, bukan argv. Skrip ini tidak mengubah data Oracle (archive_spool.sql hanya SELECT).
set -euo pipefail

dest=${1:?usage: archive_spool.sh <folder-tujuan>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${ORACLE_HOST:?} ${ORACLE_PORT:?} ${ORACLE_SERVICE:?} ${MGTDAT_USERNAME:?} ${MGTDAT_PASSWORD:?}"
sqlplus_bin=${SQLPLUS:-sqlplus}

mkdir -p "$dest"
if [ -n "$(find "$dest" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  echo "folder tujuan harus kosong: $dest" >&2
  exit 2
fi

cd "$dest"
# Password production dapat memuat '@': dikutip (ORA-12262 bila tidak).
printf '%s\n' \
  "connect ${MGTDAT_USERNAME}/\"${MGTDAT_PASSWORD}\"@//${ORACLE_HOST}:${ORACLE_PORT}/${ORACLE_SERVICE}" \
  "@${here}/archive_spool.sql" |
  "$sqlplus_bin" -S /nolog

if [ -n "${ARCHIVE_BIN:-}" ]; then
  "$ARCHIVE_BIN" manifest -dir "$dest"
else
  (cd "$here/../.." && go run ./cmd/archive manifest -dir "$dest")
fi
