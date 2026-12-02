#!/usr/bin/env bash
# [T084c] Tes otomatis retire.sh (review T084 temuan 12), bash + sqlplus PALSU (testdata/fake_sqlplus), tanpa Oracle:
#   A  jalur lulus: check -> generate (whitelist + sha256sum -c) -> verify; non-CDB dan CDB; PURGE TABLE BIN$
#   B  whitelist baris: nama aneh (berhenti di NAMES.lst), huruf kecil, HOST, @, !, EXEC, BEGIN lepas, dua perintah satu
#      baris, owner lain, sisipan di header dan di tengah blok sidik, berkas terpotong, tabel DROP != sidik
#   C  berkas hilang: DONE.LST, EXTDEP.lst, FINGERPRINT.lst, TABLES.lst arsip (exit 2, bukan dianggap "tidak ada temuan")
#   D  CHECK.OK tidak cocok: MANIFEST.json, TABLES.lst, FINGERPRINT.lst, dbid, CHECK.OK format lama
#   E  SHA256SUMS: berkas diubah, SHA256SUMS dirusak/kurang berkas; marker RETIRE_REVOKE.DONE di luar format
#   F  check -no-manifest (pra-check T085) tanpa CHECK.OK; G  RETIRE_PASSWORD tidak diwarisi proses sqlplus
#   S  testdata/simulate.sh (DoD T084b) ikut dijalankan
# Pemakaian: bash retire_test.sh   (exit 0 = semua lulus)
set -uo pipefail
LC_ALL=C
export LC_ALL
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
td="$here/testdata"
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
export SQLPLUS="$td/fake_sqlplus" ORACLE_HOST=fake ORACLE_PORT=1521 ORACLE_SERVICE=fake RETIRE_USERNAME=fake RETIRE_PASSWORD=fake
export FAKE_SCENARIO="$td/base.txt" FAKE_NOW='2027-03-01 08:00:00'
fail=0
n=0
ok() {
  n=$((n + 1))
  echo "ok   $1"
}
bad() {
  n=$((n + 1))
  echo "FAIL $1"
  fail=1
}
R() { bash "$here/retire.sh" "$@"; }
# expect <nama> <exit diharapkan> <pola wajib di keluaran|-> <perintah...>
expect() {
  local name=$1 want=$2 pat=$3 out rc=0
  shift 3
  out=$("$@" 2>&1) || rc=$?
  if [ "$rc" -eq "$want" ] && { [ "$pat" = - ] || grep -qE -- "$pat" <<<"$out"; }; then
    ok "$name (exit $rc)"
  else
    bad "$name (exit $rc, harap $want, pola '$pat')"
    printf '%s\n' "$out" | sed 's/^/     | /' | head -20
  fi
}

# Arsip palsu: TABLES.lst + MANIFEST.json berdampingan (generate membaca MANIFEST.json di sebelah TABLES.lst).
mkarsip() {
  mkdir -p "$1"
  cp "$td/TABLES.lst" "$td/MANIFEST.json" "$1/"
}
A="$work/arsip"
mkarsip "$A"
R check "$work/c" "$A/MANIFEST.json" >/dev/null 2>&1 || {
  echo "FAIL persiapan: check dasar gagal"
  exit 1
}

# --- A. jalur lulus ------------------------------------------------------------------------------------------------
expect "A1 generate non-CDB lulus + sha256sum -c" 0 'sha256sum -c SHA256SUMS: OK' R generate "$work/g" "$work/c" "$A/TABLES.lst"
if [ -f "$work/g/retire_02_revoke.sql" ] && [ ! -s "$work/g/BADCMD.lst" ] &&
  grep -q '^PURGE TABLE "MGTDAT"."BIN\$' "$work/g/retire_03_drop.sql" &&
  grep -q 'sys.odcivarchar2list' "$work/g/retire_03_drop.sql" && grep -q '^@RETIRE_REVOKE.DONE$' "$work/g/retire_03_drop.sql"; then
  ok "A2 keluaran memuat PURGE BIN\$, blok FK odcivarchar2list, @RETIRE_REVOKE.DONE; BADCMD.lst kosong"
else
  bad "A2 isi keluaran generate"
fi
expect "A3 verify folder generate" 0 'verify LULUS' R verify "$work/g"
mkdir -p "$work/cdb"
FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" R check "$work/cdb/c" "$A/MANIFEST.json" >/dev/null 2>&1
expect "A4 generate CDB (CON_NAME/CON_DBID) lulus" 0 'sha256sum -c SHA256SUMS: OK' \
  env FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" bash "$here/retire.sh" generate "$work/cdb/g" "$work/cdb/c" "$A/TABLES.lst"
# Marker hasil revoke (sqlplus palsu) diterima verify; marker sisipan HOST ditolak.
mkdir -p "$work/r"
cp "$work/g/retire_02_revoke.sql" "$work/g/retire_03_drop.sql" "$work/g/RETIRE_TABLES.lst" "$work/g/SHA256SUMS" "$work/r/"
(cd "$work/r" && printf '@retire_02_revoke.sql\n' | FAKE_NOW='2027-03-01 09:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB "$SQLPLUS" -S /nolog >/dev/null)
expect "A5 verify folder kerja + RETIRE_REVOKE.DONE asli" 0 'verify LULUS' R verify "$work/r"

# --- B. whitelist baris --------------------------------------------------------------------------------------------
expect "B0 nama aneh (target synonym LF+HOST): berhenti sebelum menulis" 2 'NAMA-ANEH' \
  env FAKE_SCENARIO="$td/base.txt:$td/syn_target_inject.txt" bash "$here/retire.sh" generate "$work/b0" "$work/c" "$A/TABLES.lst"
i=0
# inj <nama> <variabel FAKE_INJECT_*> <baris (escape \n)>: generate harus exit 1, berkas .DITOLAK, BADCMD.lst berisi.
inj() {
  i=$((i + 1))
  local d="$work/b$i" out rc=0
  out=$(env "$2=$3" bash "$here/retire.sh" generate "$d" "$work/c" "$A/TABLES.lst" 2>&1) || rc=$?
  if [ "$rc" -eq 1 ] && [ -s "$d/BADCMD.lst" ] && [ -f "$d/retire_02_revoke.sql.DITOLAK" ] &&
    [ -f "$d/retire_03_drop.sql.DITOLAK" ] && [ ! -e "$d/retire_03_drop.sql" ]; then
    ok "B$i $1 ditolak (BADCMD.lst + .DITOLAK)"
  else
    bad "B$i $1 (exit $rc)"
    printf '%s\n' "$out" | sed 's/^/     | /' | head -10
  fi
}
inj "huruf kecil" FAKE_INJECT_REVOKE 'revoke select on "MGTDAT"."MGT_PAYROLL_MAIN" from "APP";'
inj "kata kunci campuran" FAKE_INJECT_REVOKE 'Revoke SELECT ON "MGTDAT"."MGT_PAYROLL_MAIN" FROM "APP";'
inj "HOST" FAKE_INJECT_REVOKE 'HOST rm -rf /tmp/x'
inj "HOST di header" FAKE_INJECT_HEAD 'HOST id'
inj "@skrip" FAKE_INJECT_DROP '@/tmp/x.sql'
inj "@@skrip" FAKE_INJECT_REVOKE '@@x.sql'
inj "! perintah OS" FAKE_INJECT_DROP '!ls'
inj "EXEC" FAKE_INJECT_REVOKE "EXEC DBMS_OUTPUT.PUT_LINE('x');"
inj "BEGIN di luar blok prasyarat" FAKE_INJECT_DROP "BEGIN EXECUTE IMMEDIATE 'GRANT DBA TO APP'; END;"
inj "dua perintah satu baris" FAKE_INJECT_REVOKE 'REVOKE SELECT ON "MGTDAT"."MGT_PAYROLL_MAIN" FROM "APP"; GRANT DBA TO "APP";'
inj "GRANT" FAKE_INJECT_REVOKE 'GRANT DBA TO "APP";'
inj "owner lain" FAKE_INJECT_DROP 'DROP TABLE "SYS"."MGT_PAYROLL_MAIN" CASCADE CONSTRAINTS PURGE;'
inj "nama berkutip berisi kutip" FAKE_INJECT_REVOKE 'DROP PUBLIC SYNONYM "A""B";'
inj "spasi awal (lolos pola longgar)" FAKE_INJECT_REVOKE '  REVOKE SELECT ON "MGTDAT"."MGT_PAYROLL_MAIN" FROM "APP";'
inj "REVOKE sesudah DROP TABLE (urutan)" FAKE_INJECT_DROP 'REVOKE SELECT ON "MGTDAT"."MGT_PAYROLL_MAIN" FROM "APP";'
inj "DROP TABLE tabel tanpa sidik" FAKE_INJECT_DROP 'DROP TABLE "MGTDAT"."MGT_PAYROLL_LAIN" CASCADE CONSTRAINTS PURGE;'
inj "SET DEFINE di header" FAKE_INJECT_HEAD 'SET DEFINE OFF'
inj "DEFINE marker tambahan" FAKE_INJECT_HEAD 'DEFINE revoke_at = "2000-01-01 00:00:00"'

# Mutasi langsung berkas lulus (SHA256SUMS dihitung ulang supaya yang diuji = whitelist verify, bukan checksum).
m=0
mut() { # mut <nama> <berkas> <ekspresi sed>
  m=$((m + 1))
  local d="$work/m$m"
  cp -r "$work/g" "$d"
  chmod -R u+w "$d"
  sed -i "$3" "$d/$2"
  (cd "$d" && sha256sum retire_02_revoke.sql retire_03_drop.sql RETIRE_TABLES.lst >SHA256SUMS)
  expect "B-mut$m $1" 1 'verify GAGAL' bash "$here/retire.sh" verify "$d"
}
mut "baris sisipan di tengah blok sidik (literal multi-baris)" retire_03_drop.sql '/^ || CHR(124) || ORA_HASH("NAMA")$/a HOST id'
mut "blok sidik tanpa / penutup" retire_03_drop.sql '/INTO n, h; IF n <> 5 /{n;d}'
# shellcheck disable=SC2016 # ekspresi sed, bukan variabel shell
mut "berkas terpotong (EXIT hilang)" retire_03_drop.sql '$d'
# shellcheck disable=SC2016 # ekspresi sed, bukan variabel shell
mut "revoke terpotong (cek akhir hilang)" retire_02_revoke.sql '/^SPOOL RETIRE_REVOKE.DONE$/,$d'
mut "tabel di daftar FK beda dari DROP" retire_03_drop.sql "0,/^     'MGT_THR_DETAIL'\$/s//     'MGT_THR_LAIN'/"
mut "blok prasyarat: kondisi DB dibuang" retire_02_revoke.sql '/OR dbid_ <> [0-9]* THEN$/s/OR dbid_ <> [0-9]*/OR 1 = 0/'
mut "frasa konfirmasi diganti" retire_02_revoke.sql "s/<> 'REVOKE-PAYROLL-PRODDB' THEN/<> NVL(NULL, '~') THEN/"
mut "@RETIRE_REVOKE.DONE diganti" retire_03_drop.sql 's/^@RETIRE_REVOKE.DONE$/@\/tmp\/RETIRE_REVOKE.DONE/'

# --- C. berkas hilang (fail-closed) --------------------------------------------------------------------------------
expect "C1 generate tanpa EXTDEP.lst" 2 'EXTDEP.lst tidak ada' \
  env FAKE_SKIP=EXTDEP.lst bash "$here/retire.sh" generate "$work/c1" "$work/c" "$A/TABLES.lst"
expect "C2 generate tanpa DONE.LST" 2 'DONE.LST' \
  env FAKE_SKIP=DONE.LST bash "$here/retire.sh" generate "$work/c2" "$work/c" "$A/TABLES.lst"
expect "C3 check tanpa FINGERPRINT.lst" 2 'FINGERPRINT.lst tidak ada' \
  env FAKE_SKIP=FINGERPRINT.lst bash "$here/retire.sh" check "$work/c3" "$A/MANIFEST.json"
expect "C4 check tanpa retire_01_check.txt" 2 'retire_01_check.txt tidak ada' \
  env FAKE_SKIP=retire_01_check.txt bash "$here/retire.sh" check "$work/c4" "$A/MANIFEST.json"
mkdir -p "$work/arsip-tanpa-tables"
cp "$td/MANIFEST.json" "$work/arsip-tanpa-tables/"
expect "C5 check: TABLES.lst tidak ada di sebelah MANIFEST.json" 2 'TABLES.lst tidak ada' \
  R check "$work/c5" "$work/arsip-tanpa-tables/MANIFEST.json"
expect "C6 generate: MANIFEST.json tidak ada di sebelah TABLES.lst" 2 'MANIFEST.json tidak ada' \
  R generate "$work/c6" "$work/c" "$td/../retire_00_scope.sql"

# --- D. CHECK.OK tidak cocok ---------------------------------------------------------------------------------------
d_case() { # d_case <nama> <persiapan: fungsi> <pola>
  local d="$work/d_$1"
  cp -r "$work/c" "$d/"
  mkarsip "$d.arsip"
  "$2" "$d" "$d.arsip"
  expect "D $1" 2 "$3" R generate "$d.gen" "$d" "$d.arsip/TABLES.lst"
}
# shellcheck disable=SC2317 # dipanggil tidak langsung lewat d_case
mod_manifest() { sed -i 's/"rows": 5/"rows": 6/' "$2/MANIFEST.json"; }
# shellcheck disable=SC2317
mod_tables() { printf 'MGT_THR_DETAIL\nMGT_PAYROLL_MAIN\n' >"$2/TABLES.lst"; }
# shellcheck disable=SC2317
mod_fp() { sed -i 's/|111|/|112|/' "$1/FINGERPRINT.lst"; }
# shellcheck disable=SC2317
mod_okold() { printf 'dbid=1234567890\n%s\n' "$(sha256sum "$2/MANIFEST.json" | cut -d' ' -f1)" >"$1/CHECK.OK"; }
# shellcheck disable=SC2317
mod_okdup() { echo 'manifest_sha256=0' >>"$1/CHECK.OK"; }
d_case manifest-beda mod_manifest 'MANIFEST.json beda'
d_case tables-beda mod_tables 'TABLES.lst beda'
d_case fingerprint-diubah mod_fp 'FINGERPRINT.lst berubah'
d_case checkok-format-lama mod_okold 'CHECK.OK tanpa'
d_case checkok-kunci-dobel mod_okdup 'dobel manifest_sha256'
expect "D dbid check != dbid generate" 1 'check dari DB lain' \
  env FAKE_SCENARIO="$td/base.txt:$td/dbid_other.txt" bash "$here/retire.sh" generate "$work/d_dbid" "$work/c" "$A/TABLES.lst"
printf '{"version": 1, "tables_lst_sha256": "00", "files": []}\n' >"$work/arsip-rusak.json"
mkdir -p "$work/arsip-rusak" && cp "$td/TABLES.lst" "$work/arsip-rusak/" && cp "$work/arsip-rusak.json" "$work/arsip-rusak/MANIFEST.json"
expect "D check: tables_lst_sha256 manifest != TABLES.lst" 2 'tables_lst_sha256' R check "$work/d_ts" "$work/arsip-rusak/MANIFEST.json"

# --- E. SHA256SUMS + marker ----------------------------------------------------------------------------------------
e_case() { # e_case <nama> <ekspresi shell di folder salinan> <pola>
  local d="$work/e_$1"
  cp -r "$work/r" "$d"
  chmod -R u+w "$d"
  (cd "$d" && eval "$2")
  expect "E $1" 1 "$3" R verify "$d"
}
e_case berkas-diubah "sed -i 's/FROM \"APP\";/FROM \"APP2\";/' retire_02_revoke.sql" 'sha256sum -c SHA256SUMS GAGAL'
e_case sums-rusak "sed -i '1s/^./0/' SHA256SUMS" 'sha256sum -c SHA256SUMS GAGAL'
e_case sums-kurang-berkas "sed -i '/RETIRE_TABLES/d' SHA256SUMS" 'tidak memuat tepat'
e_case sums-baris-lain "echo '0000  /etc/passwd' >>SHA256SUMS" 'tidak memuat tepat'
e_case marker-host "printf 'HOST id\n' >>RETIRE_REVOKE.DONE" 'baris marker di luar format'
e_case marker-dobel "sed -n 1p RETIRE_REVOKE.DONE >>RETIRE_REVOKE.DONE" 'tepat 3 DEFINE'
e_case marker-tanpa-kutip "sed -i 's/revoke_con_dbid = \"-\"/revoke_con_dbid = -/' RETIRE_REVOKE.DONE" 'baris marker di luar format'
expect "E verify folder tanpa SHA256SUMS" 2 'SHA256SUMS tidak ada' R verify "$work/c"

# --- F. -no-manifest -----------------------------------------------------------------------------------------------
expect "F1 check -no-manifest lulus tanpa CHECK.OK" 0 'CHECK.OK tidak ditulis' R check "$work/f1" -no-manifest
if [ ! -e "$work/f1/CHECK.OK" ] && [ -s "$work/f1/FINGERPRINT.lst" ]; then
  ok "F2 folder -no-manifest: FINGERPRINT.lst ada, CHECK.OK tidak ada"
else
  bad "F2 folder -no-manifest"
fi
expect "F3 generate dengan folder -no-manifest ditolak" 2 'CHECK.OK tidak ada' R generate "$work/f3" "$work/f1" "$A/TABLES.lst"
expect "F4 argumen manifest salah eja" 2 'MANIFEST tidak ada' R check "$work/f4" -no-manifes

# --- G. RETIRE_PASSWORD tidak diwarisi sqlplus -----------------------------------------------------------------------
cat >"$work/env_sqlplus" <<EOF
#!/usr/bin/env bash
env >"$work/sqlplus.env"
exec "$td/fake_sqlplus" "\$@"
EOF
chmod +x "$work/env_sqlplus"
RETIRE_PASSWORD='rahasia@G' SQLPLUS="$work/env_sqlplus" R check "$work/g1" "$A/MANIFEST.json" >/dev/null 2>&1
if [ -s "$work/sqlplus.env" ] && ! grep -q 'RETIRE_PASSWORD\|rahasia@G' "$work/sqlplus.env"; then
  ok "G1 lingkungan proses sqlplus tanpa RETIRE_PASSWORD (password hanya lewat stdin)"
else
  bad "G1 RETIRE_PASSWORD terlihat di lingkungan sqlplus"
fi
expect "G2 RETIRE_PASSWORD kosong tanpa terminal = berhenti" 2 'tidak ada terminal' \
  env RETIRE_PASSWORD= setsid bash "$here/retire.sh" check "$work/g2" "$A/MANIFEST.json"

# --- S. simulasi T084b -------------------------------------------------------------------------------------------
if out=$(bash "$td/simulate.sh" 2>&1) && grep -q 'SEMUA LULUS' <<<"$out"; then
  ok "S testdata/simulate.sh ($(grep -c '^ok' <<<"$out") butir)"
else
  bad "S testdata/simulate.sh"
  grep -v '^ok' <<<"$out" | sed 's/^/     | /'
fi

echo "$n tes"
if [ "$fail" -eq 0 ]; then echo "SEMUA LULUS"; else echo "ADA YANG GAGAL"; fi
exit "$fail"
