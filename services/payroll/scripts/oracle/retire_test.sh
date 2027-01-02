#!/usr/bin/env bash
# [T084c] Tes otomatis retire.sh (review T084 temuan 12), bash + sqlplus PALSU (testdata/fake_sqlplus), tanpa Oracle:
#   A  jalur lulus: check -> generate (whitelist + sha256sum -c) -> verify; non-CDB dan CDB; PURGE TABLE BIN$
#   B  whitelist baris: nama aneh (berhenti di NAMES.lst), huruf kecil, HOST, @, !, EXEC, BEGIN lepas, dua perintah satu
#      baris, owner lain, sisipan di header dan di tengah blok sidik, berkas terpotong, tabel DROP != sidik
#   C  berkas hilang: DONE.LST, EXTDEP.lst, FINGERPRINT.lst, TABLES.lst arsip (exit 2, bukan dianggap "tidak ada temuan")
#   D  CHECK.OK tidak cocok: MANIFEST.json, TABLES.lst, FINGERPRINT.lst, dbid, CHECK.OK format lama
#   E  SHA256SUMS: berkas diubah, SHA256SUMS dirusak/kurang berkas; marker RETIRE_REVOKE.DONE di luar format
#   F  check -no-manifest (pra-check T085) tanpa CHECK.OK; G  RETIRE_PASSWORD tidak diwarisi proses sqlplus
#   H  [T084d] semantik: nama (tbl_re/keep_re/TABLES.lst/grantee/synonym laporan check), angka di blok (DBID, @TS@, n/h
#      sidik yang dieksekusi vs komentar vs FINGERPRINT.lst), FINGERPRINT.lst kosong, awk palsu exit 2, password " / LF;
#      tiap mutasi ditolak generate (keluaran sqlplus palsu dimutasi, FAKE_POST) DAN verify (SHA256SUMS dihitung ulang)
#   S  testdata/simulate.sh (DoD T084b) ikut dijalankan
# Pemakaian: bash retire_test.sh   (exit 0 = semua lulus)
# Dependensi tes: bash, python3 (testdata/fake_sqlplus, paren_check.py), jq, gawk, setsid (util-linux), GNU coreutils
# (sha256sum, stat, date, touch -d @epoch). testdata/shim/{date,awk} = shim di depan PATH: `date +%s` = FAKE_NOW (jam DB
# palsu), FAKE_AWK_FAIL membuat awk whitelist/semantik exit 2.
set -uo pipefail
LC_ALL=C
export LC_ALL
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
td="$here/testdata"
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
export PATH="$td/shim:$PATH" SQLPLUS="$td/fake_sqlplus" ORACLE_HOST=fake ORACLE_PORT=1521 ORACLE_SERVICE=fake RETIRE_USERNAME=fake RETIRE_PASSWORD=fake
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
expect "A3 verify folder generate" 0 'verify LULUS' R verify "$work/g" "$work/c"
mkdir -p "$work/cdb"
FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" R check "$work/cdb/c" "$A/MANIFEST.json" >/dev/null 2>&1
expect "A4 generate CDB (CON_NAME/CON_DBID) lulus" 0 'sha256sum -c SHA256SUMS: OK' \
  env FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" bash "$here/retire.sh" generate "$work/cdb/g" "$work/cdb/c" "$A/TABLES.lst"
# Marker hasil revoke (sqlplus palsu) diterima verify; marker sisipan HOST ditolak.
mkdir -p "$work/r"
cp -p "$work/g/retire_02_revoke.sql" "$work/g/retire_03_drop.sql" "$work/g/RETIRE_TABLES.lst" "$work/g/SHA256SUMS" "$work/r/"
(cd "$work/r" && printf '@retire_02_revoke.sql\n' | FAKE_NOW='2027-03-01 09:00:00' FAKE_KONFIRMASI=REVOKE-PAYROLL-PRODDB "$SQLPLUS" -S /nolog >/dev/null)
expect "A5 verify folder kerja + RETIRE_REVOKE.DONE asli" 0 'verify LULUS' R verify "$work/r" "$work/c"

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
# resum <folder> <folder asal>: SHA256SUMS dihitung ulang, mtime asal dipertahankan (pemalsu yang teliti; @TS@ tetap dalam jendela).
resum() {
  (cd "$1" && sha256sum retire_02_revoke.sql retire_03_drop.sql RETIRE_TABLES.lst >SHA256SUMS)
  touch -r "$2/SHA256SUMS" "$1/SHA256SUMS"
}
mut() { # mut <nama> <berkas> <ekspresi sed>
  m=$((m + 1))
  local d="$work/m$m"
  cp -rp "$work/g" "$d"
  chmod -R u+w "$d"
  sed -i "$3" "$d/$2"
  resum "$d" "$work/g"
  expect "B-mut$m $1" 1 'verify GAGAL' bash "$here/retire.sh" verify "$d" "$work/c"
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
# shellcheck disable=SC2317
mod_report() { echo 'B|TABPRIV|EVIL|SELECT|MGT_THR_DETAIL|grantor=MGTDAT|grantable=NO' >>"$1/retire_01_check.txt"; }
# shellcheck disable=SC2317
mod_ctables() { echo 'MGT_PAYROLL_LAIN' >>"$1/TABLES.lst"; }
d_case manifest-beda mod_manifest 'MANIFEST.json beda'
d_case tables-beda mod_tables 'TABLES.lst beda'
d_case fingerprint-diubah mod_fp 'FINGERPRINT.lst berubah'
d_case checkok-format-lama mod_okold 'CHECK.OK tanpa'
d_case checkok-kunci-dobel mod_okdup 'dobel manifest_sha256'
d_case laporan-check-diubah mod_report 'retire_01_check.txt berubah'
d_case tables-folder-check-diubah mod_ctables 'TABLES.lst beda dari saat check'
expect "D dbid check != dbid generate" 1 'check dari DB lain' \
  env FAKE_SCENARIO="$td/base.txt:$td/dbid_other.txt" bash "$here/retire.sh" generate "$work/d_dbid" "$work/c" "$A/TABLES.lst"
printf '{"version": 1, "tables_lst_sha256": "00", "files": []}\n' >"$work/arsip-rusak.json"
mkdir -p "$work/arsip-rusak" && cp "$td/TABLES.lst" "$work/arsip-rusak/" && cp "$work/arsip-rusak.json" "$work/arsip-rusak/MANIFEST.json"
expect "D check: tables_lst_sha256 manifest != TABLES.lst" 2 'tables_lst_sha256' R check "$work/d_ts" "$work/arsip-rusak/MANIFEST.json"

# --- E. SHA256SUMS + marker ----------------------------------------------------------------------------------------
e_case() { # e_case <nama> <ekspresi shell di folder salinan> <pola>
  local d="$work/e_$1"
  cp -rp "$work/r" "$d"
  chmod -R u+w "$d"
  (cd "$d" && eval "$2")
  expect "E $1" 1 "$3" R verify "$d" "$work/c"
}
e_case berkas-diubah "sed -i 's/FROM \"APP\";/FROM \"APP2\";/' retire_02_revoke.sql" 'sha256sum -c SHA256SUMS GAGAL'
e_case sums-rusak "sed -i '1s/^./0/' SHA256SUMS" 'sha256sum -c SHA256SUMS GAGAL'
e_case sums-kurang-berkas "sed -i '/RETIRE_TABLES/d' SHA256SUMS" 'tidak memuat tepat'
e_case sums-baris-lain "echo '0000  /etc/passwd' >>SHA256SUMS" 'tidak memuat tepat'
e_case marker-host "printf 'HOST id\n' >>RETIRE_REVOKE.DONE" 'baris marker di luar format'
e_case marker-dobel "sed -n 1p RETIRE_REVOKE.DONE >>RETIRE_REVOKE.DONE" 'tepat 3 DEFINE'
e_case marker-tanpa-kutip "sed -i 's/revoke_con_dbid = \"-\"/revoke_con_dbid = -/' RETIRE_REVOKE.DONE" 'baris marker di luar format'
expect "E verify folder tanpa SHA256SUMS" 2 'SHA256SUMS tidak ada' R verify "$work/c" "$work/c"
expect "E verify tanpa folder check" 2 'usage' R verify "$work/g"
expect "E verify dengan folder check tanpa CHECK.OK" 2 'CHECK.OK tidak ada' R verify "$work/g" "$work/f1"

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

# --- H. semantik (T084d) -------------------------------------------------------------------------------------------
# sem <nama> <pola alasan> <berkas keluaran...> -- <ekspresi sed>: mutasi berbentuk sah (lolos whitelist bentuk baris) harus
# DITOLAK generate (sqlplus palsu memutasi keluarannya sendiri lewat FAKE_POST) dan verify (salinan lulus + SHA256SUMS ulang).
# SEM_CHK/SEM_GEN (opsional) = folder check + folder generate lulus lain (mis. CDB, dengan FAKE_SCENARIO-nya).
h=0
sem() {
  local name=$1 pat=$2 files=() expr d out rc=0
  shift 2
  while [ "$1" != -- ]; do files+=("$1"); shift; done
  expr=$2
  h=$((h + 1))
  d="$work/h$h"
  local chk=${SEM_CHK:-$work/c} gen=${SEM_GEN:-$work/g}
  out=$(SEM_SED=$expr FAKE_POST='sed -i "$SEM_SED" retire_02_revoke.sql retire_03_drop.sql' \
    bash "$here/retire.sh" generate "$d" "$chk" "$A/TABLES.lst" 2>&1) || rc=$?
  # sed pada kedua berkas: ekspresi yang tidak cocok di satu berkas tidak mengubahnya.
  if [ "$rc" -eq 1 ] && [ -f "$d/retire_03_drop.sql.DITOLAK" ] && grep -qE -- "$pat" "$d/BADCMD.lst"; then
    ok "H$h $name: generate ditolak ($pat)"
  else
    bad "H$h $name: generate (exit $rc)"
    { printf '%s\n' "$out"; cat "$d/BADCMD.lst" 2>/dev/null; } | sed 's/^/     | /' | head -12
  fi
  cp -rp "$gen" "$d.v"
  chmod -R u+w "$d.v"
  (cd "$d.v" && sed -i "$expr" "${files[@]}")
  resum "$d.v" "$gen"
  expect "H$h $name: verify ditolak" 1 "$pat" R verify "$d.v" "$chk"
}
# shellcheck disable=SC2016 # ekspresi sed
sem "DROP tabel di luar tbl_re" 'di luar cakupan' retire_03_drop.sql -- 's/MGT_THR_DETAIL/APP_THR_DETAIL/g'
sem "DROP tabel tidak ada di TABLES.lst" 'tidak ada di TABLES.lst' retire_03_drop.sql -- 's/MGT_THR_DETAIL/MGT_THR_LAIN/g'
sem "REVOKE ke grantee yang tidak dilaporkan" 'grantee/hak tidak ada' retire_02_revoke.sql -- '0,/FROM "APP";$/s//FROM "EVIL";/'
sem "REVOKE hak yang tidak dilaporkan" 'grantee/hak tidak ada' retire_02_revoke.sql -- '0,/REVOKE SELECT /s//REVOKE DELETE /'
sem "DROP PUBLIC SYNONYM yang tidak dilaporkan" 'synonym tidak ada' retire_02_revoke.sql -- 's/^DROP PUBLIC SYNONYM "MGT_PAYROLL_MAIN";$/DROP PUBLIC SYNONYM "DUAL";/'
sem "DBID beda di satu blok" 'DBID 555 ' retire_03_drop.sql -- 's/dbid_ <> 1234567890 THEN$/dbid_ <> 555 THEN/'
sem "DBID beda di pesan saja" 'DBID 555 ' retire_02_revoke.sql -- 's/dbid 1234567890\x27);$/dbid 555\x27);/'
sem "@TS@ digeser (kedua berkas, konsisten)" '@TS@ .* di luar waktu generate' retire_02_revoke.sql retire_03_drop.sql -- 's/2027-03-01 08:00:00/2027-02-20 08:00:00/g'
sem "@TS@ digeser di satu baris" '@TS@ .* beda' retire_03_drop.sql -- 's/digenerate 2027-03-01 08:00:00, lebih/digenerate 2027-03-01 08:00:01, lebih/'
sem "n/h blok sidik != komentar" 'dieksekusi .* != komentar' retire_03_drop.sql -- 's/IF n <> 5 OR h <> 222 THEN/IF n <> 6 OR h <> 222 THEN/'
sem "n/h blok + komentar diubah sama-sama" 'tidak ada di FINGERPRINT.lst baseline' retire_03_drop.sql -- 's/IF n <> 5 OR h <> 222 THEN/IF n <> 6 OR h <> 222 THEN/; s/^-- FP|MGT_THR_DETAIL|5|222$/-- FP|MGT_THR_DETAIL|6|222/'
sem "nama di pesan -20036 beda dari tabel" 'pesan menyebut' retire_03_drop.sql -- 's/isi MGT_THR_DETAIL berubah/isi MGT_PAYROLL_MAIN berubah/'
sem "DB_NAME beda di frasa" 'DB_NAME' retire_03_drop.sql -- "s/<> 'DROP-PAYROLL-PRODDB' THEN/<> 'DROP-PAYROLL-LAIN' THEN/"
sem "DB_NAME diganti konsisten (semua baris)" 'DB_NAME LAINDB .* != saat check' retire_02_revoke.sql retire_03_drop.sql -- 's/PRODDB/LAINDB/g'
sem "CON_* non-CDB diisi kontainer palsu" 'CON_NAME PAYPDB .* != saat check' retire_02_revoke.sql retire_03_drop.sql -- "s/IF '-' <> '-' THEN/IF 'PAYPDB' <> '-' THEN/; s/NVL(con_, '-') <> '-'/NVL(con_, '-') <> 'PAYPDB'/; s/untuk - \/ con_dbid/untuk PAYPDB \/ con_dbid/"
# shellcheck disable=SC2016 # ekspresi sed / skrip bash -c, bukan variabel shell
sem "PURGE nama BIN\$ diganti" 'tidak ada di F.RECYCLEBIN' retire_03_drop.sql -- 's/BIN\$q1w2e3r4t5y6u7i8o9p0Aw==\$0/BIN$zzzzzzzzzzzzzzzzzzzzzz==$0/'
# shellcheck disable=SC2016 # ekspresi sed / skrip bash -c, bukan variabel shell
sem "PURGE tambahan disisipkan" 'tidak ada di F.RECYCLEBIN' retire_03_drop.sql -- '/^PURGE TABLE /a PURGE TABLE "MGTDAT"."BIN$AAAAAAAAAAAAAAAAAAAAAA==$0";'
sem "PURGE dobel" 'perintah dobel' retire_03_drop.sql -- '/^PURGE TABLE /p'
sem "REVOKE dobel" 'perintah dobel' retire_02_revoke.sql -- '0,/^REVOKE /{/^REVOKE /p}'
sem "DROP PUBLIC SYNONYM dobel" 'perintah dobel' retire_02_revoke.sql -- '/^DROP PUBLIC SYNONYM /p'
# Multitenant (review T084d 1): guard kontainer dimatikan dengan '-' di kedua berkas; dbid v$database sama untuk semua PDB.
SEM_CHK="$work/cdb/c" SEM_GEN="$work/cdb/g" FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" \
  sem "CDB: CON_NAME/CON_DBID diganti '-' (guard kontainer mati)" "CON_(NAME|DBID) - .* != saat check" retire_02_revoke.sql retire_03_drop.sql -- 's/PAYPDB/-/g; s/777001/-/g'
SEM_CHK="$work/cdb/c" SEM_GEN="$work/cdb/g" FAKE_SCENARIO="$td/base.txt:$td/cdb.txt" \
  sem "CDB: CON_DBID kontainer lain (konsisten)" 'CON_DBID 777999 .* != saat check' retire_02_revoke.sql retire_03_drop.sql -- 's/777001/777999/g'

# keep_re: salinan folder skrip dengan keep_re = MGT_THR_DETAIL (fake_sqlplus tetap meng-DROP semua tabel = katalog tersusupi).
kd="$work/keep"
mkdir -p "$kd"
cp -r "$here"/retire.sh "$here"/retire_0*.sql "$td" "$kd/"
sed -i "s/^DEFINE keep_re = '^\$'\$/DEFINE keep_re = '^MGT_THR_DETAIL\$'/" "$kd/retire_00_scope.sql"
if grep -q "^DEFINE keep_re = '^MGT_THR_DETAIL\$'$" "$kd/retire_00_scope.sql"; then
  bash "$kd/retire.sh" check "$kd/c" "$A/MANIFEST.json" >/dev/null 2>&1
  expect "H keep_re: generate DROP tabel keep_re ditolak" 1 'DITOLAK' \
    env SQLPLUS="$kd/testdata/fake_sqlplus" bash "$kd/retire.sh" generate "$kd/g" "$kd/c" "$A/TABLES.lst"
  if grep -q 'cocok keep_re' "$kd/g/BADCMD.lst" 2>/dev/null; then ok "H keep_re: BADCMD.lst menyebut keep_re"; else bad "H keep_re: BADCMD.lst"; fi
  # verify: keluaran yang sama dengan .DITOLAK dilepas + SHA256SUMS ulang (pemalsu) tetap ditolak semantik keep_re.
  mkdir -p "$kd/v"
  for f in retire_02_revoke.sql retire_03_drop.sql; do cp -p "$kd/g/$f.DITOLAK" "$kd/v/$f"; done
  cp -p "$kd/g/RETIRE_TABLES.lst" "$kd/v/"
  chmod -R u+w "$kd/v"
  resum "$kd/v" "$kd/g"
  expect "H keep_re: verify keluaran DROP tabel keep_re ditolak" 1 'cocok keep_re' bash "$kd/retire.sh" verify "$kd/v" "$kd/c"
else
  bad "H keep_re: persiapan scope salinan"
fi

# Pembanding jumlah baris kosong di check (review T084c (a)): files[] kosong / FINGERPRINT.lst kosong = BELUM lulus, tanpa CHECK.OK.
mkdir -p "$work/arsip-kosong"
cp "$td/TABLES.lst" "$work/arsip-kosong/"
jq -c '.files = []' "$td/MANIFEST.json" >"$work/arsip-kosong/MANIFEST.json"
expect "H check: MANIFEST.json files[] kosong ditolak" 1 'daftar jumlah baris kosong' R check "$work/h-mk" "$work/arsip-kosong/MANIFEST.json"
expect "H check: FINGERPRINT.lst kosong ditolak" 1 'daftar jumlah baris kosong' \
  env FAKE_POST=': >FINGERPRINT.lst' bash "$here/retire.sh" check "$work/h-fk" "$A/MANIFEST.json"
if [ ! -e "$work/h-mk/CHECK.OK" ] && [ ! -e "$work/h-fk/CHECK.OK" ]; then ok "H check daftar kosong: CHECK.OK tidak ditulis"; else bad "H check daftar kosong: CHECK.OK ditulis"; fi
# shellcheck disable=SC2016 # ekspresi sed / skrip bash -c, bukan variabel shell
expect "H laporan check tanpa header identitas: verify ditolak" 1 'header # retire_01_check' \
  bash -c 'd=$1/c-nohdr; cp -rp "$1/c" "$d"; sed -i "/^# retire_01_check /d" "$d/retire_01_check.txt"
    sed -i "s/^check_sha256=.*/check_sha256=$(sha256sum "$d/retire_01_check.txt" | cut -d" " -f1)/" "$d/CHECK.OK"
    bash "$2/retire.sh" verify "$1/g" "$d"' _ "$work" "$here"

# FINGERPRINT.lst baseline kosong (CHECK.OK ikut dihitung ulang: pemalsu folder check yang teliti).
fe="$work/c-fp-kosong"
cp -rp "$work/c" "$fe"
: >"$fe/FINGERPRINT.lst"
sed -i "s/^fingerprint_sha256=.*/fingerprint_sha256=$(sha256sum "$fe/FINGERPRINT.lst" | cut -d' ' -f1)/" "$fe/CHECK.OK"
expect "H FINGERPRINT.lst kosong: generate ditolak" 1 'DITOLAK' R generate "$work/h-fe" "$fe" "$A/TABLES.lst"
if grep -q 'tanpa baris DROP' "$work/h-fe/BADCMD.lst" 2>/dev/null; then ok "H FINGERPRINT.lst kosong: BADCMD.lst"; else bad "H FINGERPRINT.lst kosong: BADCMD.lst"; fi
expect "H FINGERPRINT.lst kosong: verify ditolak" 1 'tanpa baris DROP' R verify "$work/g" "$fe"

# awk palsu exit 2 tanpa keluaran (whitelist, lalu semantik): tidak boleh dianggap "tidak ada temuan".
for k in kind sem; do
  expect "H awk palsu exit 2 ($k): generate ditolak" 1 'DITOLAK' env FAKE_AWK_FAIL=$k bash "$here/retire.sh" generate "$work/h-awk-$k" "$work/c" "$A/TABLES.lst"
  expect "H awk palsu exit 2 ($k): verify ditolak" 1 'awk exit 2' env FAKE_AWK_FAIL=$k bash "$here/retire.sh" verify "$work/g" "$work/c"
done

# Password berisi " atau LF/CR: ditolak sebelum connect, sqlplus tidak dijalankan.
for pw in 'ab"c' $'ab\nHOST id' $'ab\rc'; do
  rm -f "$work/sqlplus.env"
  expect "H password $(printf '%q' "$pw") ditolak" 2 'ditolak sebelum connect' \
    env RETIRE_PASSWORD="$pw" SQLPLUS="$work/env_sqlplus" bash "$here/retire.sh" check "$work/h-pw-$h" "$A/MANIFEST.json"
  h=$((h + 1))
  if [ ! -e "$work/sqlplus.env" ]; then ok "H password: sqlplus tidak dijalankan"; else bad "H password: sqlplus dijalankan"; fi
done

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
