-- [T084] Saringan nama katalog (review F1). Oracle membolehkan LF, CR, tanda kutip, dan ';' di identifier berkutip; nama
-- seperti itu yang ditulis apa adanya ke berkas keluaran bisa menyelundupkan perintah ke retire_02_revoke.sql /
-- retire_03_drop.sql yang dijalankan DBA. Karena itu SEMUA nama yang bisa ditulis oleh check/generate (owner, tabel, kolom,
-- objek kode, grantee, grantor, synonym, db_link, perujuk dependensi/FK/source/job, recyclebin, FDA, MV, DB, user) dicek
-- dulu terhadap ^[A-Z0-9_$#]{1,128}$ (recyclebin BIN$: ^BIN\$[A-Za-z0-9+/=]+\$[0-9]+$).
-- Nama yang tidak cocok TIDAK ditulis mentah: hanya "X|NAMA-ANEH|<jenis>|hex=<RAWTOHEX nama>" (tanpa LF/kutip, bisa dicari
-- DBA dengan UTL_RAW). Ada satu saja = RAISE -20013 (pesan tanpa nama), sehingga check/generate berhenti sebelum menulis
-- laporan atau perintah apa pun. Dipanggil @@ paling awal di dalam SPOOL NAMES.lst. Hanya SELECT; baris X ditulis oleh SELECT
-- (bukan DBMS_OUTPUT) supaya tetap tercetak sebelum blok penjaga RAISE.
-- [T084b] (review T084 temuan 1) target synonym (DBA_SYNONYMS.TABLE_NAME, SYN_TARGET) ikut disaring: semua synonym ke owner,
-- bukan hanya yang cocok tbl_re (tbl_re tanpa anchor akhir, jadi 'MGT_PAYROLL_X' + LF + 'HOST ...' cocok tbl_re). Saringan
-- utama mencari karakter terlarang di MANA PUN (tanpa anchor: tidak bergantung arti '$' di depan LF) + batas 128 karakter.
-- (temuan 3) nama DB (DB_NAME, DB_UNIQUE_NAME, CON_NAME) boleh huruf kecil dan titik: [A-Za-z0-9_$#.]; dibandingkan UPPER.
-- (temuan 11) identitas kontainer (CON_NAME/CON_DBID, Oracle >= 12.1) diambil di sini; DB non-CDB 11g (ORA-02003) = NULL,
-- lalu con_name_/con_dbid_ = '-'. Dipakai header laporan dan penjaga DB di berkas keluaran.
-- Rentang [A-Z] biner karena retire_00_scope (nls_set) memasang NLS_SORT=BINARY sebelum skrip ini.
VARIABLE con_name VARCHAR2(128)
VARIABLE con_dbid VARCHAR2(40)
BEGIN
  :con_name := NULL;
  :con_dbid := NULL;
  BEGIN
    EXECUTE IMMEDIATE q'~SELECT SYS_CONTEXT('USERENV', 'CON_NAME'), SYS_CONTEXT('USERENV', 'CON_DBID') FROM dual~'
      INTO :con_name, :con_dbid;
  EXCEPTION
    WHEN OTHERS THEN
      IF SQLCODE <> -2003 THEN
        RAISE;
      END IF;
  END;
END;
/
DEFINE bad_names = 0
COLUMN bad_names_ NEW_VALUE bad_names NOPRINT
SELECT 'X|NAMA-ANEH|' || x.kind || '|hex=' || NVL(RAWTOHEX(UTL_RAW.CAST_TO_RAW(SUBSTR(x.nm, 1, 128))), '-') AS line_,
       COUNT(*) OVER () AS bad_names_
  FROM (
  SELECT kind, nm FROM (
    SELECT 'DB' AS kind, SYS_CONTEXT('USERENV', 'DB_NAME') AS nm FROM dual
    UNION ALL SELECT 'DB_UNIQUE', SYS_CONTEXT('USERENV', 'DB_UNIQUE_NAME') FROM dual
    UNION ALL SELECT 'DB_CON', :con_name FROM dual WHERE :con_name IS NOT NULL
    UNION ALL SELECT 'DB_CONID', :con_dbid FROM dual WHERE :con_dbid IS NOT NULL
    UNION ALL SELECT 'USER', USER FROM dual
    UNION ALL SELECT 'OWNER', '&owner' FROM dual
    -- tabel cakupan, tabel berawalan sama di schema lain, dan kolom tabel cakupan
    UNION ALL SELECT 'TABLE', table_name FROM dba_tables WHERE REGEXP_LIKE(table_name, '&tbl_re')
    UNION ALL SELECT 'TABLE_OWNER', owner FROM dba_tables WHERE REGEXP_LIKE(table_name, '&tbl_re')
    UNION ALL SELECT 'COLUMN', column_name FROM dba_tab_columns WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re')
    -- objek cakupan (kode, view, dst.)
    UNION ALL SELECT 'OBJECT', object_name FROM dba_objects
               WHERE owner = '&owner' AND (REGEXP_LIKE(object_name, '&tbl_re') OR REGEXP_LIKE(object_name, '&code_re'))
    -- grant objek + kolom, hak sistem
    UNION ALL SELECT 'GRANTEE', grantee FROM dba_tab_privs
               WHERE owner = '&owner' AND (REGEXP_LIKE(table_name, '&tbl_re') OR REGEXP_LIKE(table_name, '&code_re'))
    UNION ALL SELECT 'GRANTOR', grantor FROM dba_tab_privs
               WHERE owner = '&owner' AND (REGEXP_LIKE(table_name, '&tbl_re') OR REGEXP_LIKE(table_name, '&code_re'))
    UNION ALL SELECT 'COL_GRANTEE', grantee FROM dba_col_privs WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re')
    UNION ALL SELECT 'COL_GRANTOR', grantor FROM dba_col_privs WHERE owner = '&owner' AND REGEXP_LIKE(table_name, '&tbl_re')
    UNION ALL SELECT 'SYS_GRANTEE', grantee FROM dba_sys_privs
    -- synonym yang menunjuk objek cakupan
    UNION ALL SELECT 'SYN_OWNER', owner FROM dba_synonyms WHERE table_owner = '&owner'
    UNION ALL SELECT 'SYNONYM', synonym_name FROM dba_synonyms WHERE table_owner = '&owner'
    UNION ALL SELECT 'SYN_TARGET', table_name FROM dba_synonyms WHERE table_owner = '&owner'
    UNION ALL SELECT 'DB_LINK', REGEXP_REPLACE(db_link, '[.@]', '_') FROM dba_synonyms
               WHERE table_owner = '&owner' AND db_link IS NOT NULL
    -- perujuk dari luar (retire_00_extdep.sql)
    UNION ALL SELECT 'DEP_OWNER', owner FROM dba_dependencies WHERE referenced_owner = '&owner'
    UNION ALL SELECT 'DEP_NAME', name FROM dba_dependencies WHERE referenced_owner = '&owner'
    UNION ALL SELECT 'DEPSYN_OWNER', d.owner FROM dba_dependencies d
                JOIN dba_synonyms y ON y.owner = d.referenced_owner AND y.synonym_name = d.referenced_name
               WHERE y.table_owner = '&owner'
    UNION ALL SELECT 'DEPSYN_NAME', d.name FROM dba_dependencies d
                JOIN dba_synonyms y ON y.owner = d.referenced_owner AND y.synonym_name = d.referenced_name
               WHERE y.table_owner = '&owner'
    UNION ALL SELECT 'FK_OWNER', c.owner FROM dba_constraints c
                JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
               WHERE c.constraint_type = 'R' AND p.owner = '&owner' AND REGEXP_LIKE(p.table_name, '&tbl_re')
    UNION ALL SELECT 'FK_TABLE', c.table_name FROM dba_constraints c
                JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
               WHERE c.constraint_type = 'R' AND p.owner = '&owner' AND REGEXP_LIKE(p.table_name, '&tbl_re')
    UNION ALL SELECT 'FK_NAME', c.constraint_name FROM dba_constraints c
                JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
               WHERE c.constraint_type = 'R' AND p.owner = '&owner' AND REGEXP_LIKE(p.table_name, '&tbl_re')
    UNION ALL SELECT DISTINCT 'SOURCE_OWNER', owner FROM dba_source WHERE REGEXP_LIKE(UPPER(text), '&txt_re')
    UNION ALL SELECT DISTINCT 'SOURCE_NAME', name FROM dba_source WHERE REGEXP_LIKE(UPPER(text), '&txt_re')
    UNION ALL SELECT 'JOB_OWNER', owner FROM dba_scheduler_jobs
    UNION ALL SELECT 'JOB_NAME', job_name FROM dba_scheduler_jobs
    UNION ALL SELECT 'DBMSJOB_USER', schema_user FROM dba_jobs
    -- recyclebin, FDA, MV, tabel eksternal di owner cakupan
    UNION ALL SELECT 'RECYCLE_ORIG', original_name FROM dba_recyclebin WHERE owner = '&owner'
    UNION ALL SELECT 'FDA', flashback_archive_name FROM dba_flashback_archive
    UNION ALL SELECT 'MVIEW', container_name FROM dba_mviews WHERE owner = '&owner'
    UNION ALL SELECT 'MVIEW_NAME', mview_name FROM dba_mviews WHERE owner = '&owner')
   WHERE nm IS NULL OR LENGTH(nm) > 128
      OR (kind IN ('DB', 'DB_UNIQUE', 'DB_CON', 'DB_CONID') AND REGEXP_LIKE(nm, '[^A-Za-z0-9_$#.]'))
      OR (kind NOT IN ('DB', 'DB_UNIQUE', 'DB_CON', 'DB_CONID') AND REGEXP_LIKE(nm, '[^A-Z0-9_$#]'))
  UNION ALL
  SELECT 'RECYCLE_OBJ', object_name FROM dba_recyclebin
   WHERE owner = '&owner'
     AND (LENGTH(object_name) > 128 OR REGEXP_LIKE(object_name, '[^A-Za-z0-9+/=$]')
          OR NOT REGEXP_LIKE(object_name, '^BIN\$[A-Za-z0-9+/=]+\$[0-9]+$'))) x
 ORDER BY x.kind;
COLUMN bad_names_ CLEAR
-- Identitas kontainer untuk header + penjaga DB (sesudah lolos saringan di atas; '-' = bukan multitenant).
COLUMN con_name_ NEW_VALUE con_name_ NOPRINT
COLUMN con_dbid_ NEW_VALUE con_dbid_ NOPRINT
SELECT NVL(UPPER(:con_name), '-') AS con_name_, NVL(:con_dbid, '-') AS con_dbid_ FROM dual;
COLUMN con_name_ CLEAR
COLUMN con_dbid_ CLEAR
BEGIN
  IF &bad_names > 0 THEN
    RAISE_APPLICATION_ERROR(-20013, 'retire: &bad_names nama katalog di luar ^[A-Z0-9_$#]+$ (baris X|NAMA-ANEH di NAMES.lst); '
                            || 'tidak ada laporan/perintah yang ditulis, tinjau manual bersama IT');
  END IF;
END;
/
