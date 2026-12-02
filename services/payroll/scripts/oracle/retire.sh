#!/usr/bin/env bash
# [T084] Pembungkus skrip retirement legacy (08§7, D-88 (5)). Hanya menjalankan skrip SELECT:
#   retire.sh check    <folder-kosong> <MANIFEST.json arsip>
#       retire_01_check.sql: laporan + FINGERPRINT.lst; BERSIH = tidak ada rujukan luar keep=N (bagian C) dan jumlah baris
#       tiap tabel = MANIFEST.json. Lulus = CHECK.OK (baseline sidik isi untuk generate).
#   retire.sh generate <folder-kosong> <folder-check-lulus> <TABLES.lst arsip>
#       retire_02_generate.sql: TEKS retire_02_revoke.sql + retire_03_drop.sql. Ditolak (berkas diganti nama .DITOLAK) bila
#       check belum lulus/DB lain, rujukan luar muncul lagi, daftar tabel != arsip, atau sidik isi != baseline check.
# Skrip ini TIDAK PERNAH menjalankan berkas hasil generate. retire_02_revoke.sql / retire_03_drop.sql dijalankan DBA secara
# manual sesudah sign-off 3.8 (runbook-retirement.md); jangan dimasukkan ke /batch, cron, atau pipeline.
# Env: ORACLE_HOST ORACLE_PORT ORACLE_SERVICE RETIRE_USERNAME RETIRE_PASSWORD (akun DBA/SELECT_CATALOG_ROLE; muat dari .env:
#      set -a; . .env; set +a); SQLPLUS (default: sqlplus, Instant Client >= 12.2). Kredensial lewat stdin, bukan argv.
# Exit: 0 lulus, 1 ditolak (BELUM-BERSIH / tidak cocok), 2 pemakaian/gagal jalan.
set -euo pipefail

usage() {
  echo "usage: retire.sh check <folder-kosong> <MANIFEST.json> | retire.sh generate <folder-kosong> <folder-check> <TABLES.lst>" >&2
  exit 2
}
die() {
  echo "$1" >&2
  exit 2
}
abspath() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }

mode=${1:-}
dest=${2:-}
case "$mode" in
  check)
    [ $# -eq 3 ] || usage
    script=retire_01_check.sql
    manifest=$3
    [ -f "$manifest" ] || die "MANIFEST tidak ada: $manifest"
    command -v jq >/dev/null || die "jq dibutuhkan untuk membaca MANIFEST.json"
    manifest=$(abspath "$manifest")
    ;;
  generate)
    [ $# -eq 4 ] || usage
    script=retire_02_generate.sql
    checkdir=$3
    tables=$4
    [ -f "$checkdir/CHECK.OK" ] || die "folder check belum lulus (CHECK.OK tidak ada): $checkdir"
    [ -f "$checkdir/FINGERPRINT.lst" ] || die "FINGERPRINT.lst tidak ada di $checkdir"
    [ -f "$tables" ] || die "TABLES.lst tidak ada: $tables"
    checkdir=$(cd "$checkdir" && pwd)
    tables=$(abspath "$tables")
    ;;
  *) usage ;;
esac
[ -n "$dest" ] || usage

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${ORACLE_HOST:?} ${ORACLE_PORT:?} ${ORACLE_SERVICE:?} ${RETIRE_USERNAME:?} ${RETIRE_PASSWORD:?}"
sqlplus_bin=${SQLPLUS:-sqlplus}

mkdir -p "$dest"
if [ -n "$(find "$dest" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  die "folder tujuan harus kosong: $dest"
fi
cd "$dest"

# Password production dapat memuat '@': dikutip (ORA-12262 bila tidak).
sql_rc=0
printf '%s\n' \
  "connect ${RETIRE_USERNAME}/\"${RETIRE_PASSWORD}\"@//${ORACLE_HOST}:${ORACLE_PORT}/${ORACLE_SERVICE}" \
  "@${here}/${script}" |
  "$sqlplus_bin" -S /nolog || sql_rc=$?
# Saringan nama (review F1) dilaporkan dulu: SQL berhenti -20013 tanpa menulis laporan/perintah.
if grep -q '^X|NAMA-ANEH|' NAMES.lst 2>/dev/null; then
  grep '^X|NAMA-ANEH|' NAMES.lst >&2
  die "nama katalog di luar ^[A-Z0-9_\$#]+\$ (NAMES.lst, hex): $script berhenti sebelum menulis; tinjau manual bersama IT"
fi
[ "$sql_rc" -eq 0 ] || die "sqlplus gagal ($script, exit $sql_rc); lihat berkas di $dest"
grep -q '^DONE ' DONE.LST 2>/dev/null || die "DONE.LST tidak ada atau tidak diawali DONE: $script terputus"
# "dbid=<n>" dari DONE.LST: identitas DB untuk mencegah check dan generate dari DB berbeda.
dbid=$(grep -o 'dbid=[0-9]*' DONE.LST || true)
[ -n "$dbid" ] || die "DONE.LST tanpa dbid"

rc=0
if [ "$mode" = check ]; then
  grep '^Z|SUMMARY|' retire_01_check.txt || true
  # Rujukan dari luar cakupan yang tidak dipertahankan (keep=N) = syarat 4 belum terpenuhi.
  if grep -q '^C|.*|keep=N$' retire_01_check.txt; then
    echo "status=BELUM-BERSIH: rujukan dari luar cakupan masih ada (baris C keep=N di retire_01_check.txt)" >&2
    rc=1
  else
    echo "status=BERSIH"
  fi
  # Jumlah baris Oracle sekarang = baris per tabel di arsip (tabel SECONDARY tidak dihitung, ikut induknya).
  # Tabel SECONDARY dibuang dari pembanding dengan nama PERSIS (kolom 1), bukan pencocokan substring.
  awk -F'|' '$4 ~ /^SECONDARY/ {print $1}' FINGERPRINT.lst >SECONDARY.lst
  if ! diff <(jq -r '.files[] | "\(.table)|\(.rows)"' "$manifest" |
    awk -F'|' 'FILENAME == ARGV[1] {sec[$0] = 1; next} !($1 in sec)' SECONDARY.lst - | LC_ALL=C sort) \
    <(awk -F'|' '$4 !~ /^SECONDARY/ {print $1 "|" $2}' FINGERPRINT.lst | LC_ALL=C sort) >ROWCOUNT.diff; then
    echo "jumlah baris Oracle != MANIFEST.json arsip (ROWCOUNT.diff): arsip ulang dulu" >&2
    rc=1
  else
    echo "jumlah baris cocok dengan $(basename "$manifest")"
  fi
  if [ "$rc" -eq 0 ]; then
    {
      echo "$dbid"
      sha256sum "$manifest" | cut -d' ' -f1
    } >CHECK.OK
    echo "CHECK.OK ditulis: folder ini baseline sidik isi untuk retire.sh generate"
  fi
else
  reject=()
  [ "$dbid" = "$(head -1 "$checkdir/CHECK.OK")" ] || reject+=("check dari DB lain ($(head -1 "$checkdir/CHECK.OK") != $dbid)")
  grep -q '^C|.*|keep=N$' EXTDEP.lst && reject+=("rujukan luar keep=N muncul lagi (EXTDEP.lst)")
  diff <(LC_ALL=C sort "$tables") <(LC_ALL=C sort RETIRE_TABLES.lst) >RETIRE_TABLES.diff ||
    reject+=("RETIRE_TABLES.lst != TABLES.lst arsip (RETIRE_TABLES.diff)")
  # Sidik isi tabel yang akan di-DROP (saat generate) = baseline check yang baris-nya cocok dengan arsip.
  diff <(awk -F'|' '$4 == "DROP" {print $1 "|" $2 "|" $3}' "$checkdir/FINGERPRINT.lst" | LC_ALL=C sort) \
    <(sed -n 's/^-- FP|//p' retire_03_drop.sql | LC_ALL=C sort) >FINGERPRINT.diff ||
    reject+=("isi tabel berubah sejak check/arsip (FINGERPRINT.diff): arsip ulang + check ulang")
  # Lapisan kedua saringan nama (review F1): setiap baris perintah harus berbentuk persis salah satu pola ini.
  # Owner dikunci ke MGTDAT (= DEFINE owner di retire_00_scope.sql): perintah ke schema lain = ditolak.
  id='"[A-Z0-9_$#]+"'
  own='"MGTDAT"'
  cmd_re="^(REVOKE [A-Z ]+ ON ${own}\\.${id} FROM ${id};|DROP PUBLIC SYNONYM ${id};|DROP TABLE ${own}\\.${id} CASCADE CONSTRAINTS PURGE;|PURGE TABLE ${own}\\.\"BIN\\\$[A-Za-z0-9+/=]+\\\$[0-9]+\";)\$"
  if grep -hE '^[[:space:]]*(REVOKE|DROP|PURGE|TRUNCATE|GRANT|ALTER|CREATE|DELETE|INSERT|UPDATE)' retire_02_revoke.sql retire_03_drop.sql |
    grep -vE "$cmd_re" >BADCMD.lst; then
    reject+=("baris perintah di luar pola yang diizinkan (BADCMD.lst)")
  fi
  if [ "${#reject[@]}" -gt 0 ]; then
    printf 'DITOLAK: %s\n' "${reject[@]}" >&2
    mv retire_02_revoke.sql retire_02_revoke.sql.DITOLAK
    mv retire_03_drop.sql retire_03_drop.sql.DITOLAK
    rc=1
  fi
  chmod 0400 retire_02_revoke.sql* retire_03_drop.sql*
  sha256sum retire_02_revoke.sql* retire_03_drop.sql* RETIRE_TABLES.lst >SHA256SUMS
  cat SHA256SUMS
  echo "berkas teks perintah TIDAK dijalankan. Lanjut hanya lewat runbook-retirement.md setelah sign-off 3.8."
fi
exit "$rc"
