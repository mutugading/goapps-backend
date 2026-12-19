#!/usr/bin/env bash
# [T084b] Simulasi skrip retirement dengan sqlplus PALSU (testdata/fake_sqlplus), tanpa Oracle. Membuktikan DoD T084b:
#   1. target synonym berisi LF + HOST: retire.sh generate berhenti, NAMES.lst berisi X|NAMA-ANEH|SYN_TARGET, tanpa berkas keluaran
#   2. DB_NAME/DB_UNIQUE_NAME huruf kecil (+ titik) lolos check + generate
#   3. retire_03_drop.sql menolak: tanpa marker, marker DBID beda, marker < 14 hari; menerima marker DBID sama >= 14 hari
#   4. retire_02_revoke.sql menolak berkas > 24 jam / DBID lain dan menulis RETIRE_REVOKE.DONE bila lulus (non-CDB: nilai
#      con_dbid '-' dikutip; fake_sqlplus meniru lanjutan '-' di akhir baris SQL*Plus)
#   5. NLS di blok prasyarat; 6. multitenant: kontainer lain ditolak, kontainer sama lulus sampai prasyarat DROP
#   0. keseimbangan kurung semua retire_0*.sql (testdata/paren_check.py; fake_sqlplus tidak mem-parse SQL)
# Pemakaian: bash testdata/simulate.sh   (exit 0 = semua lulus). Tes bash lengkap retire.sh = retire_test.sh (T084c).
set -euo pipefail
LC_ALL=C
export LC_ALL
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ora=$(dirname "$here")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Langkah persiapan (check/generate dasar) yang gagal = tes gagal, bukan berhenti diam-diam.
trap 'echo "FAIL persiapan baris $LINENO (lihat keluaran di atas)"; echo "ADA YANG GAGAL"' ERR
export PATH="$here/shim:$PATH" SQLPLUS="$here/fake_sqlplus" ORACLE_HOST=fake ORACLE_PORT=1521 ORACLE_SERVICE=fake RETIRE_USERNAME=fake RETIRE_PASSWORD=fake
fail=0
ok() { echo "ok   $1"; }
bad() {
  echo "FAIL $1"
  fail=1
}

# run_out <folder> <berkas keluaran> : jalankan berkas keluaran lewat sqlplus palsu dari folder itu, cetak output
run_out() { (cd "$1" && printf '@%s\n' "$2" | "$SQLPLUS" -S /nolog); }

# --- 0. kurung seimbang (abaikan komentar dan literal) ------------------------------------------------------------
if out=$(python3 -I "$here/paren_check.py" "$ora"/retire_0*.sql); then
  ok "0 kurung seimbang di semua retire_0*.sql"
else
  bad "0 kurung: $out"
fi

# --- 1. injeksi target synonym ---------------------------------------------------------------------------------------
export FAKE_SCENARIO="$here/base.txt"
FAKE_NOW='2027-03-01 08:00:00' bash "$ora/retire.sh" check "$work/c1" "$here/MANIFEST.json" >/dev/null
export FAKE_SCENARIO="$here/base.txt:$here/syn_target_inject.txt"
rc=0
FAKE_NOW='2027-03-01 09:00:00' bash "$ora/retire.sh" generate "$work/g1" "$work/c1" "$here/TABLES.lst" >"$work/g1.out" 2>&1 || rc=$?
others=$(find "$work/g1" -mindepth 1 ! -name NAMES.lst | wc -l)
if [ "$rc" -eq 2 ] && grep -q '^X|NAMA-ANEH|SYN_TARGET|hex=' "$work/g1/NAMES.lst" && [ "$others" -eq 0 ]; then
  ok "1 target synonym LF+HOST: berhenti (exit $rc), NAMES.lst X|NAMA-ANEH|SYN_TARGET, tanpa berkas lain"
else
  bad "1 target synonym LF+HOST (rc=$rc, berkas lain=$others)"
  cat "$work/g1.out"
fi
# Kontrol: kind SYN_TARGET benar-benar dicari di retire_00_names.sql (fake_sqlplus gagal exit 2 bila kind tak disaring).
if grep -q "'SYN_TARGET', table_name FROM dba_synonyms" "$ora/retire_00_names.sql"; then
  ok "1b SYN_TARGET ada di retire_00_names.sql"
else
  bad "1b SYN_TARGET tidak ada di retire_00_names.sql"
fi

# --- 2. DB_NAME huruf kecil ------------------------------------------------------------------------------------------
export FAKE_SCENARIO="$here/base.txt:$here/dbname_lower.txt"
rc=0
{ FAKE_NOW='2027-03-01 08:00:00' bash "$ora/retire.sh" check "$work/c2" "$here/MANIFEST.json" &&
  FAKE_NOW='2027-03-01 09:00:00' bash "$ora/retire.sh" generate "$work/g2" "$work/c2" "$here/TABLES.lst"; } >"$work/g2.out" 2>&1 || rc=$?
if [ "$rc" -eq 0 ] && [ ! -s "$work/g2/NAMES.lst" ] && grep -q "<> 'PRODDB'" "$work/g2/retire_03_drop.sql" &&
  grep -q 'DROP-PAYROLL-PRODDB' "$work/g2/retire_03_drop.sql"; then
  ok "2 DB_NAME huruf kecil 'proddb' / 'proddb.site1' lolos; berkas keluaran membandingkan UPPER (PRODDB)"
else
  bad "2 DB_NAME huruf kecil (rc=$rc)"
  cat "$work/g2.out"
fi

# --- 3/4. berkas keluaran: revoke (24 jam, marker) lalu drop (marker) ----------------------------------------------
export FAKE_SCENARIO="$here/base.txt"
FAKE_NOW='2027-03-01 08:00:00' bash "$ora/retire.sh" check "$work/c3" "$here/MANIFEST.json" >/dev/null
FAKE_NOW='2027-03-01 09:00:00' bash "$ora/retire.sh" generate "$work/g3" "$work/c3" "$here/TABLES.lst" >/dev/null
mkdir -p "$work/r3"
cp "$work/g3/retire_02_revoke.sql" "$work/g3/retire_03_drop.sql" "$work/r3/"
chmod u+w "$work/r3"/*.sql

out=$(FAKE_NOW='2027-03-02 09:00:01' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB run_out "$work/r3" retire_02_revoke.sql) && rc=0 || rc=$?
if [ "$rc" -ne 0 ] && grep -q 'ORA-20027' <<<"$out" && [ ! -e "$work/r3/RETIRE_REVOKE.DONE" ]; then
  ok "4a retire_02_revoke.sql > 24 jam ditolak (-20027), tanpa marker"
else
  bad "4a revoke > 24 jam (rc=$rc): $out"
fi
out=$(FAKE_NOW='2027-03-01 10:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB run_out "$work/r3" retire_02_revoke.sql) && rc=0 || rc=$?
if [ "$rc" -eq 0 ] && grep -qx 'DEFINE revoke_dbid = 1234567890' "$work/r3/RETIRE_REVOKE.DONE" &&
  grep -qx 'DEFINE revoke_at = "2027-03-01 10:00:00"' "$work/r3/RETIRE_REVOKE.DONE"; then
  ok "4b retire_02_revoke.sql lulus menulis RETIRE_REVOKE.DONE (dbid + SYSDATE)"
else
  bad "4b revoke lulus (rc=$rc): $out"
fi
mv "$work/r3/RETIRE_REVOKE.DONE" "$work/marker.ok"
if grep -qx 'DEFINE revoke_con_dbid = "-"' "$work/marker.ok"; then
  ok "4c marker non-CDB: con_dbid '-' dikutip (bukan lanjutan baris)"
else
  bad "4c marker non-CDB: $(cat "$work/marker.ok")"
fi
out=$(FAKE_SCENARIO="$here/base.txt:$here/dbid_other.txt" FAKE_NOW='2027-03-01 10:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB \
  run_out "$work/r3" retire_02_revoke.sql) && rc=0 || rc=$?
if [ "$rc" -ne 0 ] && grep -q 'ORA-20021' <<<"$out" && [ ! -e "$work/r3/RETIRE_REVOKE.DONE" ]; then
  ok "4d retire_02_revoke.sql di DB lain (DBID beda) ditolak (-20021), tanpa marker"
else
  bad "4d revoke DBID beda (rc=$rc): $out"
fi

# drop: berkas generate harus < 24 jam saat dijalankan; generate ulang "sesudah masa tunggu" (pola runbook).
FAKE_NOW='2027-03-15 09:00:00' bash "$ora/retire.sh" check "$work/c4" "$here/MANIFEST.json" >/dev/null
FAKE_NOW='2027-03-15 09:30:00' bash "$ora/retire.sh" generate "$work/g4" "$work/c4" "$here/TABLES.lst" >/dev/null
drop_case() { # <nama> <isi marker atau -> <FAKE_NOW> <harapan: tolak|lulus> <pola output> [frasa]
  local d="$work/d_$1" out rc=0
  mkdir -p "$d"
  cp "$work/g4/retire_03_drop.sql" "$d/"
  [ "$2" = - ] || printf '%s\n' "$2" >"$d/RETIRE_REVOKE.DONE"
  out=$(FAKE_NOW=$3 FAKE_KONFIRMASI=${6:-DROP-PAYROLL-PRODDB} run_out "$d" retire_03_drop.sql) || rc=$?
  if { [ "$4" = tolak ] && [ "$rc" -ne 0 ]; } || { [ "$4" = lulus ] && [ "$rc" -eq 0 ]; }; then
    if grep -q "$5" <<<"$out"; then
      ok "3 retire_03 $1: $4 ($5)"
      return
    fi
  fi
  bad "3 retire_03 $1 (rc=$rc): $out"
}
m_ok=$(cat "$work/marker.ok")
drop_case tanpa-marker - '2027-03-15 10:00:00' tolak 'ORA-20033'
drop_case marker-dbid-beda "${m_ok/1234567890/999}" '2027-03-15 10:00:00' tolak 'ORA-20033'
drop_case marker-rusak 'DEFINE revoke_at = "kemarin"' '2027-03-15 10:00:00' tolak 'ORA-20033'
drop_case marker-13-hari "$m_ok" '2027-03-15 09:59:59' tolak 'ORA-20033'
drop_case marker-14-hari-nonCDB "$m_ok" '2027-03-15 10:00:00' lulus 'PRASYARAT LULUS'
drop_case frasa-salah "$m_ok" '2027-03-15 10:00:00' tolak 'ORA-20032' DROP-PAYROLL-LAIN

# Berkas keluaran: satu-satunya DDL di blok prasyarat = ALTER SESSION lewat EXECUTE IMMEDIATE.
if grep -q "EXECUTE IMMEDIATE q'~ALTER SESSION SET NLS_SORT = BINARY" "$work/g4/retire_03_drop.sql" &&
  ! grep -qE '^[[:space:]]*ALTER ' "$work/g4/retire_03_drop.sql" "$work/g4/retire_02_revoke.sql"; then
  ok "5 NLS dipasang di blok prasyarat (EXECUTE IMMEDIATE ALTER SESSION), tanpa baris ALTER lepas"
else
  bad "5 NLS di berkas keluaran"
fi

# --- 6. multitenant ------------------------------------------------------------------------------------------------
export FAKE_SCENARIO="$here/base.txt:$here/cdb.txt"
FAKE_NOW='2027-03-01 08:00:00' bash "$ora/retire.sh" check "$work/c6" "$here/MANIFEST.json" >/dev/null
FAKE_NOW='2027-03-01 09:00:00' bash "$ora/retire.sh" generate "$work/g6" "$work/c6" "$here/TABLES.lst" >/dev/null
mkdir -p "$work/r6"
cp "$work/g6/retire_02_revoke.sql" "$work/r6/"
out=$(FAKE_SCENARIO="$here/base.txt:$here/cdb_other.txt" FAKE_NOW='2027-03-01 10:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB \
  run_out "$work/r6" retire_02_revoke.sql) && rc=0 || rc=$?
if [ "$rc" -ne 0 ] && grep -q 'ORA-20021' <<<"$out"; then
  ok "6a revoke di kontainer lain (CON_DBID beda) ditolak (-20021)"
else
  bad "6a revoke kontainer lain (rc=$rc): $out"
fi
out=$(FAKE_NOW='2027-03-01 10:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB run_out "$work/r6" retire_02_revoke.sql) && rc=0 || rc=$?
if [ "$rc" -eq 0 ] && grep -qx 'DEFINE revoke_con_dbid = "777001"' "$work/r6/RETIRE_REVOKE.DONE"; then
  ok "6b revoke di kontainer sama lulus, marker memuat con_dbid 777001"
else
  bad "6b revoke kontainer sama (rc=$rc): $out"
fi
FAKE_NOW='2027-03-15 09:00:00' bash "$ora/retire.sh" check "$work/c7" "$here/MANIFEST.json" >/dev/null
FAKE_NOW='2027-03-15 09:30:00' bash "$ora/retire.sh" generate "$work/g7" "$work/c7" "$here/TABLES.lst" >/dev/null
for case in sama lain; do
  d="$work/d6_$case"
  mkdir -p "$d"
  cp "$work/g7/retire_03_drop.sql" "$work/r6/RETIRE_REVOKE.DONE" "$d/"
  sc="$here/base.txt:$here/cdb.txt"
  [ "$case" = lain ] && sc="$here/base.txt:$here/cdb_other.txt"
  out=$(FAKE_SCENARIO=$sc FAKE_NOW='2027-03-15 10:00:00' FAKE_KONFIRMASI=DROP-PAYROLL-PRODDB run_out "$d" retire_03_drop.sql) && rc=0 || rc=$?
  if { [ "$case" = sama ] && [ "$rc" -eq 0 ] && grep -q 'PRASYARAT LULUS' <<<"$out"; } ||
    { [ "$case" = lain ] && [ "$rc" -ne 0 ] && grep -q 'ORA-20031' <<<"$out"; }; then
    ok "6c retire_03 kontainer $case: $([ "$case" = sama ] && echo lulus || echo 'tolak (-20031)')"
  else
    bad "6c retire_03 kontainer $case (rc=$rc): $out"
  fi
done

if [ "$fail" -eq 0 ]; then echo "SEMUA LULUS"; else echo "ADA YANG GAGAL"; fi
exit "$fail"
