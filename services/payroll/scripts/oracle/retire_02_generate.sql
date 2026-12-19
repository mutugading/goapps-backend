-- [T084] PENGHASIL TEKS perintah penghapusan data gaji legacy (08§7 langkah 1 dan 4–5, D-88 (5)). HANYA SELECT: skrip ini
-- tidak menjalankan REVOKE/DROP/TRUNCATE/PURGE apa pun; semua perintah hanya muncul sebagai string yang di-SELECT atau ditulis
-- lewat DBMS_OUTPUT ke berkas. Dijalankan DBA dari folder keluaran KOSONG lewat retire.sh generate. Cakupan: retire_00_scope.sql.
-- Keluaran (tidak pernah dieksekusi oleh skrip mana pun di repo):
--   retire_02_revoke.sql  T086: REVOKE per grant pemilik di DBA_TAB_PRIVS/DBA_COL_PRIVS (tabel + kode payroll, KECUALI tabel
--                         keep_re) dan DROP PUBLIC SYNONYM lokal; diakhiri cek sisa grant = 0
--   retire_03_drop.sql    T087: prasyarat saat dijalankan (DB, frasa, umur berkas <= 24 jam, marker RETIRE_REVOKE.DONE dari
--                         DBID sama dan >= 14 hari,
--                         sisa grant tabel+kolom/synonym = 0,
--                         FK masuk = 0, isi tiap tabel = saat generate), lalu DROP TABLE ... PURGE per tabel kelas DROP,
--                         PURGE TABLE per sisa recyclebin cakupan, cek akhir. Tabel HELD (keep_re/FDA/MV/eksternal) tidak di-DROP.
--   RETIRE_TABLES.lst     semua tabel cakupan; retire.sh mewajibkan isinya = TABLES.lst arsip (T082/T085)
--   EXTDEP.lst            rujukan dari luar cakupan (retire_00_extdep.sql, sama dengan bagian C check); retire.sh menolak
--                         berkas keluaran bila ada baris keep=N (= syarat check BERSIH)
--   NAMES.lst             saringan nama katalog (retire_00_names.sql): nama aneh = baris X|NAMA-ANEH dan generate berhenti
--   DONE.LST              ditulis terakhir, diawali "DONE"
-- Komentar di keluaran selalu di baris sendiri (SQL*Plus tidak menerima komentar sesudah ';').
-- Kedua berkas keluaran: header "DIJALANKAN DBA SETELAH SIGN-OFF 3.8, JANGAN DI-BATCH", berhenti di error pertama, menolak DB lain
-- (DB_NAME + DB_UNIQUE_NAME + DBID, + CON_NAME/CON_DBID bila multitenant; nama dibandingkan UPPER), dan meminta frasa
-- konfirmasi; jawaban kosong/EOF/bertanda kutip = gagal (fail-closed). Keduanya berlaku 24 jam sejak generate.
-- [T084b] Tanggal REVOKE tidak diketik operator: retire_02_revoke.sql yang lulus cek akhir men-SPOOL RETIRE_REVOKE.DONE
-- (DEFINE dbid + con_dbid + SYSDATE, format tetap); retire_03_drop.sql memuatnya dari folder kerjanya (@RETIRE_REVOKE.DONE)
-- dan berhenti bila tidak ada/rusak, DBID beda, atau < 14 hari. Batas: berkas teks, bukan bukti kriptografis (runbook T084c).
-- Blok penjaga di keluaran memasang NLS yang sama (nls_set) lewat EXECUTE IMMEDIATE, bukan baris ALTER di berkas keluaran.
@@retire_00_scope.sql
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
WHENEVER OSERROR EXIT FAILURE ROLLBACK
SET TERMOUT OFF FEEDBACK OFF VERIFY OFF HEADING OFF PAGESIZE 0 LINESIZE 32767 TRIMSPOOL ON NUMWIDTH 20 LONG 32767
ALTER SESSION SET &nls_set;

-- Saringan nama katalog (review F1): nama di luar ^[A-Z0-9_$#]+$ = baris X|NAMA-ANEH (hex) lalu berhenti sebelum menulis apa pun.
SPOOL NAMES.lst
@@retire_00_names.sql
SPOOL OFF

-- Nol tabel = hak katalog kurang atau schema salah: hentikan sebelum menulis berkas apa pun.
DECLARE
  n PLS_INTEGER;
BEGIN
  SELECT COUNT(*) INTO n FROM dba_tables
   WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re') AND temporary = 'N';
  IF n = 0 THEN
    RAISE_APPLICATION_ERROR(-20011, 'retire_02: DBA_TABLES tidak mengembalikan tabel (hak SELECT_CATALOG_ROLE?)');
  END IF;
END;
/

SPOOL RETIRE_TABLES.lst
SELECT table_name FROM dba_tables
 WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re') AND temporary = 'N'
 ORDER BY table_name;
SPOOL OFF

SPOOL EXTDEP.lst
@@retire_00_extdep.sql
SPOOL OFF

-- Identitas DB untuk penjaga di berkas keluaran.
COLUMN db_name_ NEW_VALUE db_name_ NOPRINT
COLUMN db_uniq_ NEW_VALUE db_uniq_ NOPRINT
COLUMN db_id_   NEW_VALUE db_id_   NOPRINT
COLUMN gen_at_  NEW_VALUE gen_at_  NOPRINT
SELECT UPPER(SYS_CONTEXT('USERENV', 'DB_NAME')) AS db_name_, UPPER(SYS_CONTEXT('USERENV', 'DB_UNIQUE_NAME')) AS db_uniq_,
       TO_CHAR(d.dbid) AS db_id_, TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') AS gen_at_
  FROM v$database d;

-- Di teks keluaran, CHR(38) = tanda substitusi yang baru diisi saat berkas keluaran DIJALANKAN (jawaban ACCEPT), bukan saat
-- generate. Jawaban dibungkus q-quote, jadi tanda kutip tidak memutus literal; jawaban apa pun selain frasa = berhenti.

SPOOL retire_02_revoke.sql
SELECT '-- ================================================================================' || CHR(10)
    || '-- DIJALANKAN DBA SETELAH SIGN-OFF 3.8, JANGAN DI-BATCH' || CHR(10)
    || '-- T086 / 08§7 langkah 1: REVOKE grant objek payroll + DROP PUBLIC SYNONYM. Data belum dihapus.' || CHR(10)
    || '-- Sesudahnya: disable menu Forms/Reports (langkah 2) lalu masa tunggu >= 2 minggu (langkah 3) sebelum T087.' || CHR(10)
    || '-- Digenerate &gen_at_ oleh ' || USER || ' dari DB &db_name_ (unique &db_uniq_, dbid &db_id_), retire_02_generate.sql T084.' || CHR(10)
    || '-- REVOKE REFERENCES tanpa CASCADE CONSTRAINTS: bila ada FK schema lain yang memakai hak itu, REVOKE gagal (ORA-01981)' || CHR(10)
    || '-- dan skrip berhenti; FK itu harus dialihkan pemiliknya dulu (bagian C check), tidak dihapus diam-diam.' || CHR(10)
    || '-- Grant turunan (WITH GRANT OPTION) ikut tercabut berantai saat grant induknya dicabut.' || CHR(10)
    || '-- Tabel keep_re (&keep_re) dipertahankan: grant-nya TIDAK dicabut di sini.' || CHR(10)
    || '-- ================================================================================' || CHR(10)
    || 'WHENEVER SQLERROR EXIT FAILURE ROLLBACK' || CHR(10)
    || 'WHENEVER OSERROR EXIT FAILURE ROLLBACK' || CHR(10)
    || 'SET DEFINE ON ECHO ON FEEDBACK ON VERIFY OFF TIMING ON SERVEROUTPUT ON' || CHR(10)
    || 'SPOOL retire_02_revoke_' || TO_CHAR(SYSDATE, 'YYYYMMDD') || '.log' || CHR(10)
    || 'ACCEPT konfirmasi CHAR PROMPT ''Ketik REVOKE-PAYROLL-&db_name_ untuk lanjut: ''' || CHR(10)
    || 'DECLARE' || CHR(10)
    || '  dbid_  NUMBER;' || CHR(10)
    || '  con_   VARCHAR2(128);' || CHR(10)
    || '  cdbid_ VARCHAR2(40);' || CHR(10)
    || 'BEGIN' || CHR(10)
    || '  -- NLS sesi sama dengan saat generate (sidik isi, REGEXP biner); satu-satunya DDL = ALTER SESSION.' || CHR(10)
    || '  EXECUTE IMMEDIATE q''~ALTER SESSION SET ' || q'~&nls_set~' || '~'';' || CHR(10)
    || '  SELECT dbid INTO dbid_ FROM v$database;' || CHR(10)
    || '  IF UPPER(SYS_CONTEXT(''USERENV'', ''DB_NAME'')) <> ''&db_name_''' || CHR(10)
    || '     OR UPPER(SYS_CONTEXT(''USERENV'', ''DB_UNIQUE_NAME'')) <> ''&db_uniq_'' OR dbid_ <> &db_id_ THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20021, ''DB salah: berkas ini untuk &db_name_ / &db_uniq_ / dbid &db_id_'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Multitenant (CON_NAME ada saat generate): kontainer harus sama juga.' || CHR(10)
    || '  IF ''&con_name_'' <> ''-'' THEN' || CHR(10)
    || '    EXECUTE IMMEDIATE q''~SELECT UPPER(SYS_CONTEXT(''USERENV'', ''CON_NAME'')), SYS_CONTEXT(''USERENV'', ''CON_DBID'') FROM dual~''' || CHR(10)
    || '      INTO con_, cdbid_;' || CHR(10)
    || '    IF NVL(con_, ''-'') <> ''&con_name_'' OR NVL(cdbid_, ''-'') <> ''&con_dbid_'' THEN' || CHR(10)
    || '      RAISE_APPLICATION_ERROR(-20021, ''kontainer salah: berkas ini untuk &con_name_ / con_dbid &con_dbid_'');' || CHR(10)
    || '    END IF;' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Berkas berlaku 24 jam sejak generate: lebih lama = rujukan luar/isi/grant harus dicek ulang (check + generate baru).' || CHR(10)
    || '  IF SYSDATE > TO_DATE(''&gen_at_'', ''YYYY-MM-DD HH24:MI:SS'') + 1 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20027, ''berkas digenerate &gen_at_, lebih dari 24 jam: generate ulang'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Jawaban kosong/EOF = NULL di Oracle; NVL membuatnya tidak cocok (fail-closed). Jawaban di dalam q-quote.' || CHR(10)
    || '  IF NVL(q''~' || CHR(38) || 'konfirmasi~'', ''~'') <> ''REVOKE-PAYROLL-&db_name_'' THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20022, ''konfirmasi tidak cocok, tidak ada yang dijalankan'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || 'END;' || CHR(10)
    || '/'
  FROM dual;
SELECT '-- ' || p.grantee || ' ' || p.privilege || ' ' || p.table_name || ' grantor=' || p.grantor || CHR(10)
    || 'REVOKE ' || p.privilege || ' ON "' || p.owner || '"."' || p.table_name || '" FROM "' || p.grantee || '";'
  FROM dba_tab_privs p
 WHERE p.owner = '&owner' AND (REGEXP_LIKE(p.table_name, '&tbl_re') OR REGEXP_LIKE(p.table_name, '&code_re'))
   AND NOT REGEXP_LIKE(p.table_name, '&keep_re')
   AND p.grantor = p.owner
 ORDER BY p.grantee, p.table_name, p.privilege;
SELECT '-- grant turunan (grantor bukan pemilik, tercabut berantai bila grant induk dicabut): '
       || p.grantee || ' ' || p.privilege || ' ' || p.table_name || ' grantor=' || p.grantor
  FROM dba_tab_privs p
 WHERE p.owner = '&owner' AND (REGEXP_LIKE(p.table_name, '&tbl_re') OR REGEXP_LIKE(p.table_name, '&code_re'))
   AND NOT REGEXP_LIKE(p.table_name, '&keep_re')
   AND p.grantor <> p.owner
 ORDER BY p.grantee, p.table_name, p.privilege;
SELECT '-- DIPERTAHANKAN (keep_re, tidak dicabut): ' || p.grantee || ' ' || p.privilege || ' ' || p.table_name
  FROM dba_tab_privs p
 WHERE p.owner = '&owner' AND REGEXP_LIKE(p.table_name, '&tbl_re') AND REGEXP_LIKE(p.table_name, '&keep_re')
 ORDER BY p.grantee, p.table_name, p.privilege;
SELECT '-- hak kolom ' || c.grantee || ' ' || c.privilege || ' ' || c.table_name || CHR(10)
    || 'REVOKE ' || c.privilege || ' ON "' || c.owner || '"."' || c.table_name || '" FROM "' || c.grantee || '";'
  FROM (SELECT DISTINCT owner, table_name, grantee, privilege FROM dba_col_privs
         WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re') AND NOT REGEXP_LIKE(table_name, '&keep_re')
           AND grantor = owner) c
 -- Hak kolom yang (grantee, privilege, tabel)-nya sudah dicabut REVOKE tingkat tabel di atas ikut hilang; REVOKE lagi = ORA-01927.
 WHERE NOT EXISTS (SELECT 1 FROM dba_tab_privs p
                    WHERE p.owner = c.owner AND p.table_name = c.table_name AND p.grantee = c.grantee
                      AND p.privilege = c.privilege AND p.grantor = p.owner)
 ORDER BY c.grantee, c.table_name, c.privilege;
SELECT '-- synonym publik -> ' || s.table_owner || '.' || s.table_name || CHR(10)
    || 'DROP PUBLIC SYNONYM "' || s.synonym_name || '";'
  FROM dba_synonyms s
 WHERE s.owner = 'PUBLIC' AND s.table_owner = '&owner' AND s.db_link IS NULL
   AND (REGEXP_LIKE(s.table_name, '&tbl_re') OR REGEXP_LIKE(s.table_name, '&code_re'))
   AND NOT REGEXP_LIKE(s.table_name, '&keep_re')
 ORDER BY s.synonym_name;
SELECT '-- synonym privat / lewat db_link (tidak dihapus di sini, hanya dicatat): ' || s.owner || '.' || s.synonym_name
       || ' -> ' || s.table_name || NVL2(s.db_link, '@' || s.db_link, '')
  FROM dba_synonyms s
 WHERE (s.owner <> 'PUBLIC' OR s.db_link IS NOT NULL) AND s.table_owner = '&owner'
   AND (REGEXP_LIKE(s.table_name, '&tbl_re') OR REGEXP_LIKE(s.table_name, '&code_re'))
 ORDER BY s.owner, s.synonym_name;
SELECT '-- Cek akhir: sisa grant pada objek cakupan (selain keep_re) harus 0.' || CHR(10)
    || 'DECLARE' || CHR(10)
    || '  n NUMBER;' || CHR(10)
    || 'BEGIN' || CHR(10)
    || '  SELECT COUNT(*) INTO n FROM dba_tab_privs' || CHR(10)
    || '   WHERE owner = ''&owner'' AND (REGEXP_LIKE(table_name, ''&tbl_re'') OR REGEXP_LIKE(table_name, ''&code_re''))' || CHR(10)
    || '     AND NOT REGEXP_LIKE(table_name, ''&keep_re'');' || CHR(10)
    || '  SELECT n + COUNT(*) INTO n FROM dba_col_privs' || CHR(10)
    || '   WHERE owner = ''&owner'' AND REGEXP_LIKE(table_name, ''&tbl_re'') AND NOT REGEXP_LIKE(table_name, ''&keep_re'');' || CHR(10)
    || '  IF n > 0 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20025, ''masih ada '' || n || '' grant pada objek payroll: cek DBA_TAB_PRIVS/DBA_COL_PRIVS'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  DBMS_OUTPUT.PUT_LINE(''REVOKE selesai '' || TO_CHAR(SYSDATE, ''YYYY-MM-DD HH24:MI:SS'') || '': marker RETIRE_REVOKE.DONE ditulis'');' || CHR(10)
    || 'END;' || CHR(10)
    || '/' || CHR(10)
    || 'SPOOL OFF' || CHR(10)
    || '-- Marker untuk retire_03_drop.sql, hanya tercapai bila semua REVOKE + cek akhir lulus: DBID + waktu dari DB, bukan ketikan.' || CHR(10)
    || '-- Nilai DEFINE dikutip: con_dbid non-CDB = ''-'', dan ''-'' di akhir baris = lanjutan baris SQL*Plus.' || CHR(10)
    || 'SET ECHO OFF FEEDBACK OFF TIMING OFF HEADING OFF PAGESIZE 0 LINESIZE 200 TRIMSPOOL ON' || CHR(10)
    || 'SPOOL RETIRE_REVOKE.DONE' || CHR(10)
    || 'SELECT ''DEFINE revoke_dbid = '' || d.dbid || CHR(10) || ''DEFINE revoke_con_dbid = "&con_dbid_"'' || CHR(10)' || CHR(10)
    || '       || ''DEFINE revoke_at = "'' || TO_CHAR(SYSDATE, ''YYYY-MM-DD HH24:MI:SS'') || ''"'' FROM v$database d;' || CHR(10)
    || 'SPOOL OFF' || CHR(10)
    || 'EXIT'
  FROM dual;
SPOOL OFF

SPOOL retire_03_drop.sql
SELECT '-- ================================================================================' || CHR(10)
    || '-- DIJALANKAN DBA SETELAH SIGN-OFF 3.8, JANGAN DI-BATCH' || CHR(10)
    || '-- T087 / 08§7 langkah 4-5: DROP tabel data gaji + purge recyclebin cakupan. TIDAK DAPAT DIBATALKAN.' || CHR(10)
    || '-- Syarat: T086 selesai, masa tunggu >= 2 minggu tanpa keluhan, sign-off KEDUA, arsip T085 teruji restore,' || CHR(10)
    || '-- isi tabel = baseline arsip (retire.sh generate), IT mengonfirmasi retensi flashback/RMAN.' || CHR(10)
    || '-- Digenerate &gen_at_ oleh ' || USER || ' dari DB &db_name_ (unique &db_uniq_, dbid &db_id_), retire_02_generate.sql T084.' || CHR(10)
    || '-- Generate ulang sesudah masa tunggu; jangan pakai berkas lama. Prasyarat di bawah dicek ulang saat berkas ini jalan;' || CHR(10)
    || '-- satu saja gagal = berhenti sebelum DROP pertama.' || CHR(10)
    || '-- ================================================================================' || CHR(10)
    || 'WHENEVER SQLERROR EXIT FAILURE ROLLBACK' || CHR(10)
    || 'WHENEVER OSERROR EXIT FAILURE ROLLBACK' || CHR(10)
    || 'SET DEFINE ON ECHO ON FEEDBACK ON VERIFY OFF TIMING ON SERVEROUTPUT ON' || CHR(10)
    || 'SPOOL retire_03_drop_' || TO_CHAR(SYSDATE, 'YYYYMMDD') || '.log' || CHR(10)
    || 'ACCEPT konfirmasi CHAR PROMPT ''Ketik DROP-PAYROLL-&db_name_ untuk lanjut: ''' || CHR(10)
    || '-- Marker T086 (ditulis retire_02_revoke.sql yang lulus): salin RETIRE_REVOKE.DONE ke folder kerja ini. Tidak ada/rusak' || CHR(10)
    || '-- = SP2-0310 lalu nilai bawaan ''-'' di bawah tetap dan blok prasyarat berhenti (-20033); keduanya fail-closed.' || CHR(10)
    || 'DEFINE revoke_dbid = ''-''' || CHR(10)
    || 'DEFINE revoke_con_dbid = ''-''' || CHR(10)
    || 'DEFINE revoke_at = ''-''' || CHR(10)
    || '@RETIRE_REVOKE.DONE' || CHR(10)
    || 'DECLARE' || CHR(10)
    || '  dbid_  NUMBER;' || CHR(10)
    || '  con_   VARCHAR2(128);' || CHR(10)
    || '  cdbid_ VARCHAR2(40);' || CHR(10)
    || '  rv     DATE;' || CHR(10)
    || '  n      NUMBER;' || CHR(10)
    || 'BEGIN' || CHR(10)
    || '  -- NLS sesi sama dengan saat generate (sidik isi, REGEXP biner); satu-satunya DDL = ALTER SESSION.' || CHR(10)
    || '  EXECUTE IMMEDIATE q''~ALTER SESSION SET ' || q'~&nls_set~' || '~'';' || CHR(10)
    || '  SELECT dbid INTO dbid_ FROM v$database;' || CHR(10)
    || '  IF UPPER(SYS_CONTEXT(''USERENV'', ''DB_NAME'')) <> ''&db_name_''' || CHR(10)
    || '     OR UPPER(SYS_CONTEXT(''USERENV'', ''DB_UNIQUE_NAME'')) <> ''&db_uniq_'' OR dbid_ <> &db_id_ THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20031, ''DB salah: berkas ini untuk &db_name_ / &db_uniq_ / dbid &db_id_'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Multitenant (CON_NAME ada saat generate): kontainer harus sama juga.' || CHR(10)
    || '  IF ''&con_name_'' <> ''-'' THEN' || CHR(10)
    || '    EXECUTE IMMEDIATE q''~SELECT UPPER(SYS_CONTEXT(''USERENV'', ''CON_NAME'')), SYS_CONTEXT(''USERENV'', ''CON_DBID'') FROM dual~''' || CHR(10)
    || '      INTO con_, cdbid_;' || CHR(10)
    || '    IF NVL(con_, ''-'') <> ''&con_name_'' OR NVL(cdbid_, ''-'') <> ''&con_dbid_'' THEN' || CHR(10)
    || '      RAISE_APPLICATION_ERROR(-20031, ''kontainer salah: berkas ini untuk &con_name_ / con_dbid &con_dbid_'');' || CHR(10)
    || '    END IF;' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Berkas berlaku 24 jam sejak generate: lebih lama = rujukan luar/isi/grant harus dicek ulang (check + generate baru).' || CHR(10)
    || '  IF SYSDATE > TO_DATE(''&gen_at_'', ''YYYY-MM-DD HH24:MI:SS'') + 1 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20037, ''berkas digenerate &gen_at_, lebih dari 24 jam: generate ulang'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Jawaban kosong/EOF = NULL di Oracle; NVL membuatnya tidak cocok (fail-closed). Jawaban di dalam q-quote.' || CHR(10)
    || '  IF NVL(q''~' || CHR(38) || 'konfirmasi~'', ''~'') <> ''DROP-PAYROLL-&db_name_'' THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20032, ''konfirmasi tidak cocok, tidak ada yang dijalankan'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- Masa tunggu 08§7 langkah 3 / D-88 (5): REVOKE (marker RETIRE_REVOKE.DONE, DB sama) minimal 14 hari sebelum DROP.' || CHR(10)
    || '  IF NOT REGEXP_LIKE(q''~' || CHR(38) || 'revoke_dbid~'', ''^[0-9]{1,20}$'')' || CHR(10)
    || '     OR NOT REGEXP_LIKE(q''~' || CHR(38) || 'revoke_at~'', ''^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$'') THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20033, ''marker RETIRE_REVOKE.DONE tidak ada/rusak: T086 (retire_02_revoke.sql) belum lulus di DB ini'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  IF TO_NUMBER(q''~' || CHR(38) || 'revoke_dbid~'') <> dbid_ OR q''~' || CHR(38) || 'revoke_con_dbid~'' <> ''&con_dbid_'' THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20033, ''marker RETIRE_REVOKE.DONE dari DB lain (dbid '' || q''~' || CHR(38) || 'revoke_dbid~'' || '')'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  rv := TO_DATE(q''~' || CHR(38) || 'revoke_at~'', ''YYYY-MM-DD HH24:MI:SS'');' || CHR(10)
    || '  IF rv > SYSDATE OR SYSDATE - rv < 14 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20033, ''masa tunggu belum 14 hari sejak REVOKE '' || TO_CHAR(rv, ''YYYY-MM-DD HH24:MI:SS''));' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- T086 sudah jalan: tidak ada grant/synonym publik tersisa pada objek cakupan (selain keep_re).' || CHR(10)
    || '  SELECT COUNT(*) INTO n FROM dba_tab_privs' || CHR(10)
    || '   WHERE owner = ''&owner'' AND (REGEXP_LIKE(table_name, ''&tbl_re'') OR REGEXP_LIKE(table_name, ''&code_re''))' || CHR(10)
    || '     AND NOT REGEXP_LIKE(table_name, ''&keep_re'');' || CHR(10)
    || '  SELECT n + COUNT(*) INTO n FROM dba_col_privs' || CHR(10)
    || '   WHERE owner = ''&owner'' AND REGEXP_LIKE(table_name, ''&tbl_re'') AND NOT REGEXP_LIKE(table_name, ''&keep_re'');' || CHR(10)
    || '  IF n > 0 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20034, ''masih ada '' || n || '' grant pada objek payroll: T086 belum selesai'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  SELECT COUNT(*) INTO n FROM dba_synonyms' || CHR(10)
    || '   WHERE owner = ''PUBLIC'' AND table_owner = ''&owner'' AND db_link IS NULL' || CHR(10)
    || '     AND (REGEXP_LIKE(table_name, ''&tbl_re'') OR REGEXP_LIKE(table_name, ''&code_re''))' || CHR(10)
    || '     AND NOT REGEXP_LIKE(table_name, ''&keep_re'');' || CHR(10)
    || '  IF n > 0 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20034, ''masih ada '' || n || '' synonym publik ke objek payroll: T086 belum selesai'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || '  -- CASCADE CONSTRAINTS di DROP hanya boleh menghapus FK antar-tabel cakupan, bukan FK schema/tabel lain.' || CHR(10)
    || '  SELECT COUNT(*) INTO n FROM dba_constraints c' || CHR(10)
    || '    JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name' || CHR(10)
    || '   WHERE c.constraint_type = ''R'' AND p.owner = ''&owner'' AND REGEXP_LIKE(p.table_name, ''&tbl_re'')' || CHR(10)
    || '     AND NOT (c.owner = ''&owner'' AND REGEXP_LIKE(c.table_name, ''&tbl_re'') AND NOT REGEXP_LIKE(c.table_name, ''&keep_re''));' || CHR(10)
    || '  IF n > 0 THEN' || CHR(10)
    || '    RAISE_APPLICATION_ERROR(-20035, n || '' FK dari luar cakupan merujuk tabel payroll: alihkan dulu (bagian C check)'');' || CHR(10)
    || '  END IF;' || CHR(10)
    || 'END;' || CHR(10)
    || '/' || CHR(10)
    || '-- Isi tiap tabel kelas DROP harus sama dengan saat generate (jumlah baris + sidik ORA_HASH).'
  FROM dual;
DEFINE fp_mode = 'GEN'
@@retire_00_tables.sql
-- Recyclebin: sisa DROP lama tabel cakupan (sebelum generate) dipurge per objek; DROP di atas sudah PURGE. Tidak ada
-- PURGE RECYCLEBIN generik (akan menghapus recyclebin non-payroll milik akun pelaksana).
SELECT '-- recyclebin: dulu ' || r.original_name || ' drop ' || r.droptime || CHR(10)
    || 'PURGE TABLE "' || r.owner || '"."' || r.object_name || '";'
  FROM dba_recyclebin r
 WHERE r.owner = '&owner' AND r.type = 'TABLE' AND REGEXP_LIKE(r.original_name, '&tbl_re')
 ORDER BY r.droptime;
SELECT '-- Cek akhir (dicatat di runbook / pyr_migration_log, langkah 6):' || CHR(10)
    || '--  1) tabel tersisa (harus hanya yang DITAHAN):' || CHR(10)
    || 'SELECT table_name FROM dba_tables WHERE owner = ''&owner'' AND REGEXP_LIKE(table_name, ''&tbl_re'') ORDER BY 1;' || CHR(10)
    || '--  2) recyclebin cakupan (harus 0 baris):' || CHR(10)
    || 'SELECT original_name, object_name FROM dba_recyclebin WHERE owner = ''&owner'' AND REGEXP_LIKE(original_name, ''&tbl_re'');' || CHR(10)
    || '--  3) Flashback Data Archive cakupan dan flashback database:' || CHR(10)
    || 'SELECT table_name, flashback_archive_name FROM dba_flashback_archive_tables WHERE owner_name = ''&owner'';' || CHR(10)
    || 'SELECT flashback_on FROM v$database;' || CHR(10)
    || 'SPOOL OFF' || CHR(10)
    || 'EXIT'
  FROM dual;
SPOOL OFF

SPOOL DONE.LST
SELECT 'DONE retire_02_generate &gen_at_ db=&db_name_ dbid=&db_id_' FROM dual;
SPOOL OFF
UNDEFINE owner tbl_re code_re txt_re keep_re nls_set fp_mode bad_names db_name_ db_uniq_ db_id_ gen_at_ con_name_ con_dbid_
EXIT
