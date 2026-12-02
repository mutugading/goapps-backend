#!/usr/bin/env bash
# [T084] Pembungkus skrip retirement legacy (08§7, D-88 (5)). Hanya menjalankan skrip SELECT:
#   retire.sh check    <folder-kosong> <MANIFEST.json arsip>
#       retire_01_check.sql: laporan + FINGERPRINT.lst; BERSIH = tidak ada rujukan luar keep=N (bagian C) dan jumlah baris
#       tiap tabel = MANIFEST.json. TABLES.lst di folder MANIFEST.json wajib ada dan sha256-nya = tables_lst_sha256 manifest.
#       Lulus = CHECK.OK (dbid + sha256 MANIFEST.json, TABLES.lst, FINGERPRINT.lst): baseline sidik isi untuk generate.
#   retire.sh check    <folder-kosong> -no-manifest
#       [T084c] pra-check pertama T085 (belum ada arsip): laporan + FINGERPRINT.lst saja; jumlah baris tidak dibandingkan dan
#       CHECK.OK TIDAK ditulis (folder ini tidak pernah bisa menjadi baseline generate).
#   retire.sh generate <folder-kosong> <folder-check-lulus> <TABLES.lst arsip>
#       retire_02_generate.sql: TEKS retire_02_revoke.sql + retire_03_drop.sql. Ditolak (berkas diganti nama .DITOLAK) bila
#       check belum lulus/DB lain, rujukan luar muncul lagi, daftar tabel != arsip, sidik isi != baseline check, atau satu
#       baris non-komentar di luar whitelist (BADCMD.lst). CHECK.OK diverifikasi dulu (3 sha256, MANIFEST.json = sebelah
#       TABLES.lst). Lulus = SHA256SUMS ditulis lalu diverifikasi (`sha256sum -c`) + whitelist diulang.
#   retire.sh verify   <folder-generate> [tanpa Oracle]
#       [T084c] sebelum DBA menjalankan berkas (T086/T087, folder kerja salinan): `sha256sum -c SHA256SUMS`, whitelist baris
#       kedua berkas, dan format RETIRE_REVOKE.DONE bila ada (berkas itu di-@ oleh retire_03_drop.sql).
# Skrip ini TIDAK PERNAH menjalankan berkas hasil generate. retire_02_revoke.sql / retire_03_drop.sql dijalankan DBA secara
# manual sesudah sign-off 3.8 (runbook-retirement.md); jangan dimasukkan ke /batch, cron, atau pipeline.
# Env: ORACLE_HOST ORACLE_PORT ORACLE_SERVICE RETIRE_USERNAME (akun DBA/SELECT_CATALOG_ROLE); RETIRE_PASSWORD (opsional: bila
#      kosong dan ada terminal, diminta tanpa gema); SQLPLUS (default: sqlplus, Instant Client >= 12.2).
#      Kredensial lewat stdin sqlplus, bukan argv. RETIRE_PASSWORD yang diekspor (set -a; . .env) terbaca di
#      /proc/<pid>/environ proses retire.sh oleh uid yang sama/root selama skrip jalan; skrip ini meng-unset-nya sebelum
#      menjalankan sqlplus/grep/awk (anak tidak mewarisinya). Lebih aman: jangan taruh di .env, biarkan skrip memintanya.
# Exit: 0 lulus, 1 ditolak (BELUM-BERSIH / tidak cocok / di luar whitelist), 2 pemakaian/gagal jalan/berkas hilang.
set -euo pipefail
# [T084c] (9) semua grep/sort/awk/diff di bawah membandingkan nama byte demi byte, apa pun locale operator.
LC_ALL=C
export LC_ALL
shopt -u patsub_replacement 2>/dev/null || true

usage() {
  echo "usage: retire.sh check <folder-kosong> <MANIFEST.json>|-no-manifest" >&2
  echo "       retire.sh generate <folder-kosong> <folder-check> <TABLES.lst>" >&2
  echo "       retire.sh verify <folder-generate>" >&2
  exit 2
}
die() {
  echo "$1" >&2
  exit 2
}
abspath() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
sha() { sha256sum "$1" | cut -d' ' -f1; }
# has <pola ERE> <berkas>: 0 ada, 1 tidak ada; berkas hilang/tak terbaca (grep exit 2) = berhenti, bukan "tidak ada".
has() {
  local rc=0
  grep -qE -- "$1" "$2" || rc=$?
  case "$rc" in
    0) return 0 ;;
    1) return 1 ;;
    *) die "grep gagal (exit $rc) pada $2: berkas hilang/tidak terbaca" ;;
  esac
}
need() { # need <berkas>...: semua berkas keluaran wajib ada (fail-closed)
  local f
  for f in "$@"; do
    [ -f "$f" ] || die "berkas keluaran $f tidak ada: skrip terputus atau folder salah"
  done
}
# CHECK.OK: satu nilai per kunci, format tetap; kunci hilang/dobel = berhenti.
okval() {
  local v
  v=$(grep -E "^$1=" "$2" || true)
  if [ -z "$v" ] || [ "$(printf '%s\n' "$v" | wc -l)" -ne 1 ]; then die "CHECK.OK tanpa/dobel $1: check ulang"; fi
  printf '%s\n' "${v#*=}"
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# --- whitelist baris berkas keluaran (review T084 (2) + (1) lapis 2) ---------------------------------------------------
# Setiap baris non-komentar dan non-kosong harus cocok PERSIS dengan template berurutan (header, blok prasyarat dengan
# penanda awal DECLARE / akhir '/', cek akhir, marker) atau satu pola perintah tetap. Template ditulis dari teks SELECT di
# retire_02_generate.sql / retire_00_tables.sql; cakupan (owner, tbl_re, code_re, keep_re, nls_set) dibaca dari
# retire_00_scope.sql. Token: @DB@ nama DB UPPER, @N@ angka, @TS@ waktu generate, @YMD@ tanggal, @CON@/@CONID@ kontainer
# ('-' bila non-CDB). Huruf kecil, HOST, @, !, EXEC, BEGIN di luar blok, dua perintah satu baris = tidak cocok = ditolak.
scope_val() {
  local v
  v=$(sed -n "s/^DEFINE $1 *= *[\"']\(.*\)[\"'] *\$/\1/p" "$here/retire_00_scope.sql")
  if [ -z "$v" ] || [ "$(printf '%s\n' "$v" | wc -l)" -ne 1 ]; then die "retire_00_scope.sql: DEFINE $1 tidak ditemukan"; fi
  printf '%s' "$v"
}
lines_templates() {
  local owner tbl code keep nls
  owner=$(scope_val owner)
  tbl=$(scope_val tbl_re)
  code=$(scope_val code_re)
  keep=$(scope_val keep_re)
  nls=$(scope_val nls_set)
  local t
  t=$(cat <<'TPL'
hdr_revoke	WHENEVER SQLERROR EXIT FAILURE ROLLBACK
hdr_revoke	WHENEVER OSERROR EXIT FAILURE ROLLBACK
hdr_revoke	SET DEFINE ON ECHO ON FEEDBACK ON VERIFY OFF TIMING ON SERVEROUTPUT ON
hdr_revoke	SPOOL retire_02_revoke_@YMD@.log
hdr_revoke	ACCEPT konfirmasi CHAR PROMPT 'Ketik REVOKE-PAYROLL-@DB@ untuk lanjut: '
pre_revoke	DECLARE
pre_revoke	  dbid_  NUMBER;
pre_revoke	  con_   VARCHAR2(128);
pre_revoke	  cdbid_ VARCHAR2(40);
pre_revoke	BEGIN
pre_revoke	  EXECUTE IMMEDIATE q'~ALTER SESSION SET @NLS@~';
pre_revoke	  SELECT dbid INTO dbid_ FROM v$database;
pre_revoke	  IF UPPER(SYS_CONTEXT('USERENV', 'DB_NAME')) <> '@DB@'
pre_revoke	     OR UPPER(SYS_CONTEXT('USERENV', 'DB_UNIQUE_NAME')) <> '@DB@' OR dbid_ <> @N@ THEN
pre_revoke	    RAISE_APPLICATION_ERROR(-20021, 'DB salah: berkas ini untuk @DB@ / @DB@ / dbid @N@');
pre_revoke	  END IF;
pre_revoke	  IF '@CON@' <> '-' THEN
pre_revoke	    EXECUTE IMMEDIATE q'~SELECT UPPER(SYS_CONTEXT('USERENV', 'CON_NAME')), SYS_CONTEXT('USERENV', 'CON_DBID') FROM dual~'
pre_revoke	      INTO con_, cdbid_;
pre_revoke	    IF NVL(con_, '-') <> '@CON@' OR NVL(cdbid_, '-') <> '@CONID@' THEN
pre_revoke	      RAISE_APPLICATION_ERROR(-20021, 'kontainer salah: berkas ini untuk @CON@ / con_dbid @CONID@');
pre_revoke	    END IF;
pre_revoke	  END IF;
pre_revoke	  IF SYSDATE > TO_DATE('@TS@', 'YYYY-MM-DD HH24:MI:SS') + 1 THEN
pre_revoke	    RAISE_APPLICATION_ERROR(-20027, 'berkas digenerate @TS@, lebih dari 24 jam: generate ulang');
pre_revoke	  END IF;
pre_revoke	  IF NVL(q'~&konfirmasi~', '~') <> 'REVOKE-PAYROLL-@DB@' THEN
pre_revoke	    RAISE_APPLICATION_ERROR(-20022, 'konfirmasi tidak cocok, tidak ada yang dijalankan');
pre_revoke	  END IF;
pre_revoke	END;
pre_revoke	/
end_revoke	DECLARE
end_revoke	  n NUMBER;
end_revoke	BEGIN
end_revoke	  SELECT COUNT(*) INTO n FROM dba_tab_privs
end_revoke	   WHERE owner = '@OWNER@' AND (REGEXP_LIKE(table_name, '@TBL@') OR REGEXP_LIKE(table_name, '@CODE@'))
end_revoke	     AND NOT REGEXP_LIKE(table_name, '@KEEP@');
end_revoke	  SELECT n + COUNT(*) INTO n FROM dba_col_privs
end_revoke	   WHERE owner = '@OWNER@' AND REGEXP_LIKE(table_name, '@TBL@') AND NOT REGEXP_LIKE(table_name, '@KEEP@');
end_revoke	  IF n > 0 THEN
end_revoke	    RAISE_APPLICATION_ERROR(-20025, 'masih ada ' || n || ' grant pada objek payroll: cek DBA_TAB_PRIVS/DBA_COL_PRIVS');
end_revoke	  END IF;
end_revoke	  DBMS_OUTPUT.PUT_LINE('REVOKE selesai ' || TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') || ': marker RETIRE_REVOKE.DONE ditulis');
end_revoke	END;
end_revoke	/
end_revoke	SPOOL OFF
end_revoke	SET ECHO OFF FEEDBACK OFF TIMING OFF HEADING OFF PAGESIZE 0 LINESIZE 200 TRIMSPOOL ON
end_revoke	SPOOL RETIRE_REVOKE.DONE
end_revoke	SELECT 'DEFINE revoke_dbid = ' || d.dbid || CHR(10) || 'DEFINE revoke_con_dbid = "@CONID@"' || CHR(10)
end_revoke	       || 'DEFINE revoke_at = "' || TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') || '"' FROM v$database d;
end_revoke	SPOOL OFF
end_revoke	EXIT
hdr_drop	WHENEVER SQLERROR EXIT FAILURE ROLLBACK
hdr_drop	WHENEVER OSERROR EXIT FAILURE ROLLBACK
hdr_drop	SET DEFINE ON ECHO ON FEEDBACK ON VERIFY OFF TIMING ON SERVEROUTPUT ON
hdr_drop	SPOOL retire_03_drop_@YMD@.log
hdr_drop	ACCEPT konfirmasi CHAR PROMPT 'Ketik DROP-PAYROLL-@DB@ untuk lanjut: '
hdr_drop	DEFINE revoke_dbid = '-'
hdr_drop	DEFINE revoke_con_dbid = '-'
hdr_drop	DEFINE revoke_at = '-'
hdr_drop	@RETIRE_REVOKE.DONE
pre_drop	DECLARE
pre_drop	  dbid_  NUMBER;
pre_drop	  con_   VARCHAR2(128);
pre_drop	  cdbid_ VARCHAR2(40);
pre_drop	  rv     DATE;
pre_drop	  n      NUMBER;
pre_drop	BEGIN
pre_drop	  EXECUTE IMMEDIATE q'~ALTER SESSION SET @NLS@~';
pre_drop	  SELECT dbid INTO dbid_ FROM v$database;
pre_drop	  IF UPPER(SYS_CONTEXT('USERENV', 'DB_NAME')) <> '@DB@'
pre_drop	     OR UPPER(SYS_CONTEXT('USERENV', 'DB_UNIQUE_NAME')) <> '@DB@' OR dbid_ <> @N@ THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20031, 'DB salah: berkas ini untuk @DB@ / @DB@ / dbid @N@');
pre_drop	  END IF;
pre_drop	  IF '@CON@' <> '-' THEN
pre_drop	    EXECUTE IMMEDIATE q'~SELECT UPPER(SYS_CONTEXT('USERENV', 'CON_NAME')), SYS_CONTEXT('USERENV', 'CON_DBID') FROM dual~'
pre_drop	      INTO con_, cdbid_;
pre_drop	    IF NVL(con_, '-') <> '@CON@' OR NVL(cdbid_, '-') <> '@CONID@' THEN
pre_drop	      RAISE_APPLICATION_ERROR(-20031, 'kontainer salah: berkas ini untuk @CON@ / con_dbid @CONID@');
pre_drop	    END IF;
pre_drop	  END IF;
pre_drop	  IF SYSDATE > TO_DATE('@TS@', 'YYYY-MM-DD HH24:MI:SS') + 1 THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20037, 'berkas digenerate @TS@, lebih dari 24 jam: generate ulang');
pre_drop	  END IF;
pre_drop	  IF NVL(q'~&konfirmasi~', '~') <> 'DROP-PAYROLL-@DB@' THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20032, 'konfirmasi tidak cocok, tidak ada yang dijalankan');
pre_drop	  END IF;
pre_drop	  IF NOT REGEXP_LIKE(q'~&revoke_dbid~', '^[0-9]{1,20}$')
pre_drop	     OR NOT REGEXP_LIKE(q'~&revoke_at~', '^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$') THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20033, 'marker RETIRE_REVOKE.DONE tidak ada/rusak: T086 (retire_02_revoke.sql) belum lulus di DB ini');
pre_drop	  END IF;
pre_drop	  IF TO_NUMBER(q'~&revoke_dbid~') <> dbid_ OR q'~&revoke_con_dbid~' <> '@CONID@' THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20033, 'marker RETIRE_REVOKE.DONE dari DB lain (dbid ' || q'~&revoke_dbid~' || ')');
pre_drop	  END IF;
pre_drop	  rv := TO_DATE(q'~&revoke_at~', 'YYYY-MM-DD HH24:MI:SS');
pre_drop	  IF rv > SYSDATE OR SYSDATE - rv < 14 THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20033, 'masa tunggu belum 14 hari sejak REVOKE ' || TO_CHAR(rv, 'YYYY-MM-DD HH24:MI:SS'));
pre_drop	  END IF;
pre_drop	  SELECT COUNT(*) INTO n FROM dba_tab_privs
pre_drop	   WHERE owner = '@OWNER@' AND (REGEXP_LIKE(table_name, '@TBL@') OR REGEXP_LIKE(table_name, '@CODE@'))
pre_drop	     AND NOT REGEXP_LIKE(table_name, '@KEEP@');
pre_drop	  SELECT n + COUNT(*) INTO n FROM dba_col_privs
pre_drop	   WHERE owner = '@OWNER@' AND REGEXP_LIKE(table_name, '@TBL@') AND NOT REGEXP_LIKE(table_name, '@KEEP@');
pre_drop	  IF n > 0 THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20034, 'masih ada ' || n || ' grant pada objek payroll: T086 belum selesai');
pre_drop	  END IF;
pre_drop	  SELECT COUNT(*) INTO n FROM dba_synonyms
pre_drop	   WHERE owner = 'PUBLIC' AND table_owner = '@OWNER@' AND db_link IS NULL
pre_drop	     AND (REGEXP_LIKE(table_name, '@TBL@') OR REGEXP_LIKE(table_name, '@CODE@'))
pre_drop	     AND NOT REGEXP_LIKE(table_name, '@KEEP@');
pre_drop	  IF n > 0 THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20034, 'masih ada ' || n || ' synonym publik ke objek payroll: T086 belum selesai');
pre_drop	  END IF;
pre_drop	  SELECT COUNT(*) INTO n FROM dba_constraints c
pre_drop	    JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
pre_drop	   WHERE c.constraint_type = 'R' AND p.owner = '@OWNER@' AND REGEXP_LIKE(p.table_name, '@TBL@')
pre_drop	     AND NOT (c.owner = '@OWNER@' AND REGEXP_LIKE(c.table_name, '@TBL@') AND NOT REGEXP_LIKE(c.table_name, '@KEEP@'));
pre_drop	  IF n > 0 THEN
pre_drop	    RAISE_APPLICATION_ERROR(-20035, n || ' FK dari luar cakupan merujuk tabel payroll: alihkan dulu (bagian C check)');
pre_drop	  END IF;
pre_drop	END;
pre_drop	/
fk	DECLARE n NUMBER; BEGIN
fk	  SELECT COUNT(*) INTO n FROM dba_constraints c
fk	    JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
fk	   WHERE c.constraint_type = 'R' AND p.owner = '@OWNER@' AND p.table_name IN (SELECT column_value FROM TABLE(sys.odcivarchar2list(
fk	@LIST@
fk	     )))
fk	     AND NOT (c.owner = '@OWNER@' AND c.table_name IN (SELECT column_value FROM TABLE(sys.odcivarchar2list(
fk	@LIST@
fk	     ))));
fk	  IF n > 0 THEN RAISE_APPLICATION_ERROR(-20035, n || ' FK dari tabel DITAHAN/luar cakupan merujuk tabel DROP: tahan induknya juga atau alihkan FK dulu'); END IF;
fk	END;
fk	/
tail_drop	SELECT table_name FROM dba_tables WHERE owner = '@OWNER@' AND REGEXP_LIKE(table_name, '@TBL@') ORDER BY 1;
tail_drop	SELECT original_name, object_name FROM dba_recyclebin WHERE owner = '@OWNER@' AND REGEXP_LIKE(original_name, '@TBL@');
tail_drop	SELECT table_name, flashback_archive_name FROM dba_flashback_archive_tables WHERE owner_name = '@OWNER@';
tail_drop	SELECT flashback_on FROM v$database;
tail_drop	SPOOL OFF
tail_drop	EXIT
cmd_revoke	REVOKE @PRIV@ ON "@OWNER@"."@ID@" FROM "@ID@";
cmd_revoke	DROP PUBLIC SYNONYM "@ID@";
cmd_drop	DROP TABLE "@OWNER@"."@ID@" CASCADE CONSTRAINTS PURGE;
cmd_purge	PURGE TABLE "@OWNER@"."BIN@D@@B64@@D@@N@";
fp_first	DECLARE n NUMBER; h NUMBER; BEGIN EXECUTE IMMEDIATE 'SELECT COUNT(*), NVL(SUM(ORA_HASH(@COL@@TAIL@
fp_mid	 || CHR(124) || @COL@@TAIL@
TPL
  )
  # Nilai cakupan = teks literal (disisipkan sebelum escape); token pola disisipkan sesudah escape.
  t=${t//@OWNER@/$owner}
  t=${t//@TBL@/$tbl}
  t=${t//@CODE@/$code}
  t=${t//@KEEP@/$keep}
  t=${t//@NLS@/$nls}
  t=$(printf '%s\n' "$t" | sed 's/[][\.^$*+?(){}|]/\\&/g')
  local q="''" col tail
  # Ekspresi kolom sidik (retire_00_tables.sql fp_query) di dalam literal EXECUTE IMMEDIATE (kutip digandakan).
  col="ORA_HASH\\(\"@ID@\"\\)"
  col+="|ORA_HASH\\(TO_CHAR\\(\"@ID@\", ${q}TM9${q}, ${q}NLS_NUMERIC_CHARACTERS=${q}${q}\\.,${q}${q}${q}\\)\\)"
  col+="|ORA_HASH\\(TO_CHAR\\(\"@ID@\", ${q}SYYYYMMDDHH24MISS(FF9)?${q}, ${q}NLS_CALENDAR=GREGORIAN${q}\\)\\)"
  col+="|ORA_HASH\\(RAWTOHEX\\(\"@ID@\"\\)\\)"
  col+="|ORA_HASH\\(TO_CHAR\\(DBMS_LOB\\.GETLENGTH\\(\"@ID@\"\\), ${q}TM9${q}, ${q}NLS_NUMERIC_CHARACTERS=${q}${q}\\.,${q}${q}${q}\\) \\|\\| CHR\\(58\\) \\|\\| TO_CHAR\\(DBMS_LOB\\.SUBSTR\\(\"@ID@\", 1000, 1\\)\\)\\)"
  col+="|ORA_HASH\\(TO_CHAR\\(DBMS_LOB\\.GETLENGTH\\(\"@ID@\"\\), ${q}TM9${q}, ${q}NLS_NUMERIC_CHARACTERS=${q}${q}\\.,${q}${q}${q}\\)\\)"
  tail="(\\)\\), 0\\) FROM \"${owner}\"\\.\"@ID@\"' INTO n, h; IF n <> @N@ OR h <> @N@ THEN RAISE_APPLICATION_ERROR\\(-20036, 'isi @ID@ berubah sejak generate: arsip ulang \\(T085\\), generate ulang, jangan lanjut'\\); END IF; END;)?"
  t=${t//@COL@/($col)}
  t=${t//@TAIL@/$tail}
  t=${t//@ID@/[A-Z0-9_\$#]+}
  t=${t//@PRIV@/[A-Z][A-Z ]*[A-Z]}
  t=${t//@DB@/[A-Z0-9_\$#.]+}
  t=${t//@CONID@/([0-9]+|-)}
  t=${t//@CON@/([A-Z0-9_\$#.]+|-)}
  t=${t//@TS@/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9] [0-9][0-9]:[0-9][0-9]:[0-9][0-9]}
  t=${t//@YMD@/[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]}
  t=${t//@B64@/[A-Za-z0-9+\/=]+}
  t=${t//@D@/\\\$}
  t=${t//@N@/[0-9]+}
  printf '%s\n' "$t"
}

# check_lines <revoke|drop> <berkas>: 0 = semua baris cocok; selain itu baris pertama yang menyimpang ke stdout.
# Tata urut revoke: hdr, prasyarat, (REVOKE | DROP PUBLIC SYNONYM)*, cek akhir + marker + EXIT.
# Tata urut drop: hdr (+ DEFINE marker, @RETIRE_REVOKE.DONE), prasyarat, blok sidik isi (1+), blok FK -20035, DROP TABLE (1+),
# PURGE TABLE (0+), cek akhir + EXIT. Nama tabel di sidik = di daftar FK (dua kali) = di DROP TABLE, urutan sama.
check_lines() {
  local tpl
  tpl=$(mktemp)
  lines_templates >"$tpl"
  local rc=0
  awk -v kind="$1" -v tplf="$tpl" '
    function fail(why) { printf "%s:%d: %s: %s\n", FILENAME, FNR, why, $0; bad = 1; exit 1 }
    function fp_name(s) {  # tabel di akhir blok sidik: ."<ID>" lalu kutip INTO
      if (!match(s, /\."[A-Z0-9_$#]+"\x27 INTO/)) return ""
      return substr(s, RSTART + 2, RLENGTH - 9)
    }
    function dr_name(s) {  # tabel di DROP TABLE: ."<ID>" CASCADE
      if (!match(s, /\."[A-Z0-9_$#]+" CASCADE/)) return ""
      return substr(s, RSTART + 2, RLENGTH - 11)
    }
    BEGIN {
      while ((getline l < tplf) > 0) {
        i = index(l, "\t"); b = substr(l, 1, i - 1); n[b]++; T[b, n[b]] = "^" substr(l, i + 1) "$"
      }
      if (kind == "revoke") { nseg = split("T:hdr_revoke T:pre_revoke R:cmd_revoke T:end_revoke", S, " ") }
      else { nseg = split("T:hdr_drop T:pre_drop F:fp T:fk R:cmd_drop R:cmd_purge T:tail_drop", S, " ") }
      seg = 1; pos = 1; fpn = 0; dn = 0; ln = 0; lists = 0; mid = 0; slash = 0
    }
    {
      if (mid || slash) {  # di dalam blok sidik: tanpa lompat komentar (literal multi-baris)
        if (slash) { if ($0 != "/") fail("blok sidik tanpa / penutup"); slash = 0; next }
        if ($0 !~ T["fp_mid", 1]) fail("baris sidik di luar pola")
        if (index($0, "\x27 INTO n, h;")) { mid = 0; slash = 1; fp[++fpn] = fp_name($0) }
        next
      }
      if ($0 ~ /^[ \t]*$/ || $0 ~ /^[ \t]*--/) next
      while (1) {
        if (seg > nseg) fail("baris sesudah EXIT")
        ty = substr(S[seg], 1, 1); b = substr(S[seg], 3)
        if (ty == "T") {
          if (T[b, pos] == "^@LIST@$") {
            if ($0 ~ /^     \x27[A-Z0-9_$#]+\x27,?$/) { x = $0; gsub(/[ ,\x27]/, "", x); L[lists, ++lc[lists]] = x; next }
            lists++; pos++; continue
          }
          if ($0 !~ T[b, pos]) fail("tidak cocok template " b " baris " pos)
          if (++pos > n[b]) { seg++; pos = 1 }
          next
        }
        if (ty == "R") {
          for (k = 1; k <= n[b]; k++) if ($0 ~ T[b, k]) break
          if (k <= n[b]) { if (b == "cmd_drop") dr[++dn] = dr_name($0); next }
          if (b == "cmd_drop" && dn == 0) fail("tanpa DROP TABLE")
          seg++; pos = 1; continue
        }
        # F: blok sidik isi, minimal satu
        if ($0 ~ T["fp_first", 1]) {
          if (index($0, "\x27 INTO n, h;")) { slash = 1; fp[++fpn] = fp_name($0) } else mid = 1
          next
        }
        if (fpn == 0) fail("tanpa blok sidik isi sebelum DROP")
        seg++; pos = 1; continue
      }
    }
    END {
      if (bad) exit 1
      if (mid || slash || seg <= nseg) { printf "%s: berkas berakhir sebelum %s (terpotong)\n", FILENAME, S[seg]; exit 1 }
      if (kind == "drop") {
        if (fpn != dn || lc[0] != dn || lc[1] != dn) { printf "%s: jumlah tabel sidik=%d FK=%d/%d DROP=%d beda\n", FILENAME, fpn, lc[0], lc[1], dn; exit 1 }
        for (i = 1; i <= dn; i++)
          if (fp[i] != dr[i] || L[0, i] != dr[i] || L[1, i] != dr[i]) { printf "%s: tabel ke-%d beda: sidik=%s FK=%s/%s DROP=%s\n", FILENAME, i, fp[i], L[0, i], L[1, i], dr[i]; exit 1 }
      }
    }' "$2" || rc=$?
  rm -f "$tpl"
  return "$rc"
}

# check_marker <RETIRE_REVOKE.DONE>: berkas yang di-@ retire_03_drop.sql hanya boleh berisi 3 DEFINE berformat tetap.
check_marker() {
  awk '
    /^[ \t]*$/ { next }
    /^DEFINE revoke_dbid = [0-9]+$/ { a++; next }
    /^DEFINE revoke_con_dbid = "([0-9]+|-)"$/ { b++; next }
    /^DEFINE revoke_at = "[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9] [0-9][0-9]:[0-9][0-9]:[0-9][0-9]"$/ { c++; next }
    { printf "%s:%d: baris marker di luar format: %s\n", FILENAME, FNR, $0; bad = 1; exit 1 }
    END { if (bad) exit 1; if (a != 1 || b != 1 || c != 1) { printf "%s: marker harus tepat 3 DEFINE\n", FILENAME; exit 1 } }
  ' "$1"
}

# verify_dir <folder>: SHA256SUMS (tepat tiga berkas, sha256sum -c) + whitelist kedua berkas + marker bila ada.
verify_dir() {
  local d=$1 rc=0
  need "$d/SHA256SUMS" "$d/retire_02_revoke.sql" "$d/retire_03_drop.sql" "$d/RETIRE_TABLES.lst"
  [ "$(awk '{print $2}' "$d/SHA256SUMS" | sort | tr '\n' ' ')" = "RETIRE_TABLES.lst retire_02_revoke.sql retire_03_drop.sql " ] ||
    { echo "SHA256SUMS tidak memuat tepat retire_02_revoke.sql, retire_03_drop.sql, RETIRE_TABLES.lst" >&2; return 1; }
  (cd "$d" && sha256sum -c --strict --quiet SHA256SUMS) >&2 || { echo "sha256sum -c SHA256SUMS GAGAL: berkas berubah sejak generate" >&2; return 1; }
  check_lines revoke "$d/retire_02_revoke.sql" >&2 || rc=1
  check_lines drop "$d/retire_03_drop.sql" >&2 || rc=1
  if [ -e "$d/RETIRE_REVOKE.DONE" ]; then check_marker "$d/RETIRE_REVOKE.DONE" >&2 || rc=1; fi
  return "$rc"
}

mode=${1:-}
dest=${2:-}
manifest=
case "$mode" in
  verify)
    [ $# -eq 2 ] || usage
    if verify_dir "$dest"; then
      echo "verify LULUS: sha256sum -c SHA256SUMS cocok, semua baris dalam whitelist"
      exit 0
    fi
    echo "verify GAGAL: jangan jalankan berkas di $dest" >&2
    exit 1
    ;;
  check)
    [ $# -eq 3 ] || usage
    script=retire_01_check.sql
    if [ "$3" != -no-manifest ]; then
      manifest=$3
      [ -f "$manifest" ] || die "MANIFEST tidak ada: $manifest"
      command -v jq >/dev/null || die "jq dibutuhkan untuk membaca MANIFEST.json"
      manifest=$(abspath "$manifest")
      arsip_tables="$(dirname "$manifest")/TABLES.lst"
      [ -f "$arsip_tables" ] || die "TABLES.lst tidak ada di sebelah MANIFEST.json: $arsip_tables"
      [ "$(jq -r '.tables_lst_sha256 // ""' "$manifest")" = "$(sha "$arsip_tables")" ] ||
        die "sha256 TABLES.lst != tables_lst_sha256 di MANIFEST.json: arsip tidak utuh"
    fi
    ;;
  generate)
    [ $# -eq 4 ] || usage
    script=retire_02_generate.sql
    checkdir=$3
    tables=$4
    [ -f "$checkdir/CHECK.OK" ] || die "folder check belum lulus (CHECK.OK tidak ada): $checkdir"
    need "$checkdir/FINGERPRINT.lst" "$tables"
    checkdir=$(cd "$checkdir" && pwd)
    tables=$(abspath "$tables")
    arsip_manifest="$(dirname "$tables")/MANIFEST.json"
    need "$arsip_manifest"
    # (6) CHECK.OK mengikat folder check ke arsip yang sama: tiga sha256 harus cocok sebelum menyentuh Oracle.
    ok_manifest=$(okval manifest_sha256 "$checkdir/CHECK.OK")
    ok_tables=$(okval tables_sha256 "$checkdir/CHECK.OK")
    ok_fp=$(okval fingerprint_sha256 "$checkdir/CHECK.OK")
    check_dbid=$(okval dbid "$checkdir/CHECK.OK")
    [ "$ok_manifest" = "$(sha "$arsip_manifest")" ] || die "CHECK.OK: MANIFEST.json beda dari saat check ($arsip_manifest)"
    [ "$ok_tables" = "$(sha "$tables")" ] || die "CHECK.OK: TABLES.lst beda dari saat check"
    [ "$ok_fp" = "$(sha "$checkdir/FINGERPRINT.lst")" ] || die "CHECK.OK: FINGERPRINT.lst berubah sesudah check"
    ;;
  *) usage ;;
esac
[ -n "$dest" ] || usage

: "${ORACLE_HOST:?} ${ORACLE_PORT:?} ${ORACLE_SERVICE:?} ${RETIRE_USERNAME:?}"
retire_pw=${RETIRE_PASSWORD:-}
unset RETIRE_PASSWORD
if [ -z "$retire_pw" ]; then
  { : </dev/tty; } 2>/dev/null || die "RETIRE_PASSWORD kosong dan tidak ada terminal untuk memintanya"
  read -rsp "password $RETIRE_USERNAME: " retire_pw </dev/tty
  echo >&2
fi
sqlplus_bin=${SQLPLUS:-sqlplus}

mkdir -p "$dest"
if [ -n "$(find "$dest" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  die "folder tujuan harus kosong: $dest"
fi
cd "$dest"

# Password production dapat memuat '@': dikutip (ORA-12262 bila tidak). printf = builtin, password tidak muncul di argv.
sql_rc=0
printf '%s\n' \
  "connect ${RETIRE_USERNAME}/\"${retire_pw}\"@//${ORACLE_HOST}:${ORACLE_PORT}/${ORACLE_SERVICE}" \
  "@${here}/${script}" |
  "$sqlplus_bin" -S /nolog || sql_rc=$?
retire_pw=
# Saringan nama (review F1) dilaporkan dulu: SQL berhenti -20013 tanpa menulis laporan/perintah.
if [ -f NAMES.lst ] && has '^X\|NAMA-ANEH\|' NAMES.lst; then
  grep -E '^X\|NAMA-ANEH\|' NAMES.lst >&2
  die "nama katalog di luar ^[A-Z0-9_\$#]+\$ (NAMES.lst, hex): $script berhenti sebelum menulis; tinjau manual bersama IT"
fi
[ "$sql_rc" -eq 0 ] || die "sqlplus gagal ($script, exit $sql_rc); lihat berkas di $dest"
need DONE.LST NAMES.lst
has '^DONE ' DONE.LST || die "DONE.LST tidak diawali DONE: $script terputus"
# "dbid=<n>" dari DONE.LST: identitas DB untuk mencegah check dan generate dari DB berbeda.
dbid=$(grep -o 'dbid=[0-9]*' DONE.LST || true)
[ -n "$dbid" ] || die "DONE.LST tanpa dbid"

rc=0
if [ "$mode" = check ]; then
  need retire_01_check.txt FINGERPRINT.lst
  grep '^Z|SUMMARY|' retire_01_check.txt || true
  # Rujukan dari luar cakupan yang tidak dipertahankan (keep=N) = syarat 4 belum terpenuhi.
  if has '^C\|.*\|keep=N$' retire_01_check.txt; then
    echo "status=BELUM-BERSIH: rujukan dari luar cakupan masih ada (baris C keep=N di retire_01_check.txt)" >&2
    rc=1
  else
    echo "status=BERSIH"
  fi
  if [ -z "$manifest" ]; then
    echo "-no-manifest: jumlah baris tidak dibandingkan, CHECK.OK tidak ditulis (bukan baseline generate)"
    exit "$rc"
  fi
  # Jumlah baris Oracle sekarang = baris per tabel di arsip (tabel SECONDARY tidak dihitung, ikut induknya).
  # Tabel SECONDARY dibuang dari pembanding dengan nama PERSIS (kolom 1), bukan pencocokan substring.
  awk -F'|' '$4 ~ /^SECONDARY/ {print $1}' FINGERPRINT.lst >SECONDARY.lst
  if ! diff <(jq -r '.files[] | "\(.table)|\(.rows)"' "$manifest" |
    awk -F'|' 'FILENAME == ARGV[1] {sec[$0] = 1; next} !($1 in sec)' SECONDARY.lst - | sort) \
    <(awk -F'|' '$4 !~ /^SECONDARY/ {print $1 "|" $2}' FINGERPRINT.lst | sort) >ROWCOUNT.diff; then
    echo "jumlah baris Oracle != MANIFEST.json arsip (ROWCOUNT.diff): arsip ulang dulu" >&2
    rc=1
  else
    echo "jumlah baris cocok dengan $(basename "$manifest")"
  fi
  if [ "$rc" -eq 0 ]; then
    {
      echo "$dbid"
      echo "manifest_sha256=$(sha "$manifest")"
      echo "tables_sha256=$(sha "$arsip_tables")"
      echo "fingerprint_sha256=$(sha FINGERPRINT.lst)"
    } >CHECK.OK
    echo "CHECK.OK ditulis: folder ini baseline sidik isi untuk retire.sh generate"
  fi
else
  need EXTDEP.lst RETIRE_TABLES.lst retire_02_revoke.sql retire_03_drop.sql
  reject=()
  [ "$dbid" = "dbid=$check_dbid" ] || reject+=("check dari DB lain (dbid=$check_dbid != $dbid)")
  if has '^C\|.*\|keep=N$' EXTDEP.lst; then reject+=("rujukan luar keep=N muncul lagi (EXTDEP.lst)"); fi
  diff <(sort "$tables") <(sort RETIRE_TABLES.lst) >RETIRE_TABLES.diff ||
    reject+=("RETIRE_TABLES.lst != TABLES.lst arsip (RETIRE_TABLES.diff)")
  # Sidik isi tabel yang akan di-DROP (saat generate) = baseline check yang baris-nya cocok dengan arsip.
  diff <(awk -F'|' '$4 == "DROP" {print $1 "|" $2 "|" $3}' "$checkdir/FINGERPRINT.lst" | sort) \
    <(sed -n 's/^-- FP|//p' retire_03_drop.sql | sort) >FINGERPRINT.diff ||
    reject+=("isi tabel berubah sejak check/arsip (FINGERPRINT.diff): arsip ulang + check ulang")
  # Lapisan kedua saringan nama (review F1, T084c): whitelist SEMUA baris non-komentar kedua berkas.
  : >BADCMD.lst
  check_lines revoke retire_02_revoke.sql >>BADCMD.lst || true
  check_lines drop retire_03_drop.sql >>BADCMD.lst || true
  [ ! -s BADCMD.lst ] || reject+=("baris di luar whitelist (BADCMD.lst)")
  if [ "${#reject[@]}" -gt 0 ]; then
    printf 'DITOLAK: %s\n' "${reject[@]}" >&2
    mv retire_02_revoke.sql retire_02_revoke.sql.DITOLAK
    mv retire_03_drop.sql retire_03_drop.sql.DITOLAK
    rc=1
  fi
  chmod 0400 retire_02_revoke.sql* retire_03_drop.sql*
  sha256sum retire_02_revoke.sql* retire_03_drop.sql* RETIRE_TABLES.lst >SHA256SUMS
  cat SHA256SUMS
  if [ "$rc" -eq 0 ]; then
    # (7) diverifikasi sebelum diserahkan: perintah yang sama wajib diulang DBA di folder kerjanya (runbook).
    verify_dir . || die "verifikasi SHA256SUMS/whitelist sesudah generate gagal"
    echo "sha256sum -c SHA256SUMS: OK"
  fi
  echo "berkas teks perintah TIDAK dijalankan. Lanjut hanya lewat runbook-retirement.md setelah sign-off 3.8."
fi
exit "$rc"
