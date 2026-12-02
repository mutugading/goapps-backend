-- [T084] Cek prasyarat penghapusan data gaji legacy (08§7 syarat 4 dan langkah 1/5, D-88 (5)). HANYA SELECT: tidak ada
-- DDL/DCL/DML. Dijalankan DBA (atau akun dengan SELECT_CATALOG_ROLE + SELECT ANY TABLE untuk FINGERPRINT.lst) dari folder
-- keluaran KOSONG lewat retire.sh check; butuh SQL*Plus >= 12.2 (Instant Client 23). Cakupan objek: retire_00_scope.sql.
-- Keluaran:
--   retire_01_check.txt  laporan; tiap baris "<bagian>|<jenis>|..." supaya bisa di-grep
--     A tabel cakupan (sama dengan TABLES.lst arsip T082)       B grant objek per grantee + hak sistem *ANY*
--     C rujukan dari luar cakupan (retire_00_extdep.sql, sumber yang sama dengan retire_02_generate): DBA_DEPENDENCIES
--       (= ALL_DEPENDENCIES versi DBA, juga lewat synonym), FK masuk, teks DBA_SOURCE, job scheduler/DBMS_JOB; keep=Y = tabel
--       keep_re (dipertahankan)
--     D objek kode payroll (PRC/FNC/trigger), objek non-tabel bernama MGT_PAYROLL_/MGT_THR_, FK dari tabel DITAHAN (HELDFK),
--       tabel khusus (FDA, MV, IOT,
--       eksternal) yang tidak di-DROP otomatis
--     E synonym (publik = dihapus di retire_02; privat = hanya dilaporkan)
--     F flashback: Flashback Data Archive, flashback database, undo_retention, recyclebin
--     G daftar periksa Forms/RDF payroll (tidak ada di kamus data; dicek manual di server Forms/Reports)
--     Z ringkasan jumlah; status BERSIH/BELUM-BERSIH ditetapkan retire.sh = tidak ada baris C keep=N (syarat 4, ACCEPTANCE 3.5)
--   FINGERPRINT.lst      "<TABEL>|<baris>|<sidik isi>|<kelas DROP/HELD/SECONDARY>" (retire_00_tables.sql); baris dicocokkan
--                        dengan MANIFEST.json arsip; salinan yang diambil bersama arsip = baseline untuk generate (runbook)
--   DONE.LST             ditulis terakhir; tanpa DONE.LST = cek terputus
@@retire_00_scope.sql
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
WHENEVER OSERROR EXIT FAILURE ROLLBACK
SET TERMOUT OFF FEEDBACK OFF VERIFY OFF HEADING OFF PAGESIZE 0 LINESIZE 32767 TRIMSPOOL ON NUMWIDTH 20 LONG 4000
-- [T084b] NLS sesi tetap (retire_00_scope.sql nls_set): REGEXP biner, angka bertitik, sidik isi sama dengan generate.
ALTER SESSION SET &nls_set;

-- Saringan nama katalog (review F1): nama di luar ^[A-Z0-9_$#]+$ = baris X|NAMA-ANEH (hex) lalu berhenti sebelum menulis apa pun.
SPOOL NAMES.lst
@@retire_00_names.sql
SPOOL OFF

SPOOL retire_01_check.txt
SELECT '# retire_01_check db=' || SYS_CONTEXT('USERENV', 'DB_NAME') || ' dbid=' || (SELECT dbid FROM v$database)
       || ' unique=' || SYS_CONTEXT('USERENV', 'DB_UNIQUE_NAME') || ' con=&con_name_' || ' con_dbid=&con_dbid_' || ' user=' || USER
       || ' waktu=' || TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') || ' owner=&owner'
  FROM dual;

-- A. Tabel cakupan
SELECT 'A|TABLE|' || t.table_name || '|num_rows=' || NVL(TO_CHAR(t.num_rows), '?') || '|analyzed=' || NVL(TO_CHAR(t.last_analyzed), '-')
  FROM dba_tables t
 WHERE t.owner = '&owner' AND REGEXP_LIKE(t.table_name, '&tbl_re') AND t.temporary = 'N'
 ORDER BY t.table_name;
-- Tabel berawalan sama di schema lain: di luar cakupan arsip/DROP, tetapi bisa berisi data gaji (salinan). Tinjau manual.
SELECT 'A|OTHEROWNER|' || t.owner || '.' || t.table_name || '|num_rows=' || NVL(TO_CHAR(t.num_rows), '?')
  FROM dba_tables t
 WHERE t.owner <> '&owner' AND REGEXP_LIKE(t.table_name, '&tbl_re')
 ORDER BY t.owner, t.table_name;

-- B. Grant objek (tabel + kode payroll) per grantee; kolom-level; hak sistem yang menembus semua tabel
SELECT 'B|TABPRIV|' || p.grantee || '|' || p.privilege || '|' || p.table_name || '|grantor=' || p.grantor || '|grantable=' || p.grantable
  FROM dba_tab_privs p
 WHERE p.owner = '&owner' AND (REGEXP_LIKE(p.table_name, '&tbl_re') OR REGEXP_LIKE(p.table_name, '&code_re'))
 ORDER BY p.grantee, p.table_name, p.privilege;
SELECT 'B|COLPRIV|' || c.grantee || '|' || c.privilege || '|' || c.table_name || '.' || c.column_name || '|grantor=' || c.grantor
  FROM dba_col_privs c
 WHERE c.owner = '&owner' AND REGEXP_LIKE(c.table_name, '&tbl_re')
 ORDER BY c.grantee, c.table_name, c.column_name;
SELECT 'B|GRANTEE|' || p.grantee || '|' || CASE WHEN r.role IS NOT NULL THEN 'ROLE' WHEN p.grantee = 'PUBLIC' THEN 'PUBLIC' ELSE 'USER' END
       || '|objek=' || COUNT(DISTINCT p.table_name) || '|hak=' || COUNT(*)
  FROM dba_tab_privs p
  LEFT JOIN dba_roles r ON r.role = p.grantee
 WHERE p.owner = '&owner' AND (REGEXP_LIKE(p.table_name, '&tbl_re') OR REGEXP_LIKE(p.table_name, '&code_re'))
 GROUP BY p.grantee, r.role
 ORDER BY p.grantee;
SELECT 'B|SYSPRIV|' || s.grantee || '|' || s.privilege || '|admin=' || s.admin_option
  FROM dba_sys_privs s
 WHERE s.privilege IN ('SELECT ANY TABLE', 'READ ANY TABLE', 'INSERT ANY TABLE', 'UPDATE ANY TABLE', 'DELETE ANY TABLE',
                       'EXECUTE ANY PROCEDURE', 'FLASHBACK ANY TABLE', 'DROP ANY TABLE')
   AND s.grantee NOT IN ('SYS', 'SYSTEM')
 ORDER BY s.grantee, s.privilege;

-- C. Rujukan dari luar cakupan (syarat 4); kriteria persis sama dengan penahanan di retire_02_generate.sql.
@@retire_00_extdep.sql

-- D. Objek kode payroll + objek non-tabel bernama tabel payroll (view, sequence, index tidak ikut)
SELECT 'D|CODE|' || o.object_name || '|' || o.object_type || '|status=' || o.status || '|ddl=' || TO_CHAR(o.last_ddl_time)
  FROM dba_objects o
 WHERE o.owner = '&owner' AND REGEXP_LIKE(o.object_name, '&code_re') AND o.object_type <> 'PACKAGE BODY'
 ORDER BY o.object_type, o.object_name;
SELECT 'D|OTHER|' || o.object_name || '|' || o.object_type || '|status=' || o.status
  FROM dba_objects o
 WHERE o.owner = '&owner' AND REGEXP_LIKE(o.object_name, '&tbl_re')
   AND o.object_type NOT IN ('TABLE', 'INDEX', 'LOB', 'TABLE PARTITION', 'INDEX PARTITION', 'LOB PARTITION')
 ORDER BY o.object_type, o.object_name;
-- Tabel cakupan yang tidak di-DROP otomatis oleh retire_03_drop.sql (dicatat DITAHAN di sana).
SELECT 'D|SPECIAL|' || t.table_name || '|'
       || CASE WHEN f.table_name IS NOT NULL THEN 'FDA=' || f.flashback_archive_name
               WHEN m.mview_name IS NOT NULL THEN 'MVIEW_CONTAINER'
               WHEN x.table_name IS NOT NULL THEN 'EXTERNAL'
               WHEN t.iot_type IS NOT NULL THEN t.iot_type
               ELSE 'NESTED' END
  FROM dba_tables t
  LEFT JOIN dba_flashback_archive_tables f ON f.owner_name = t.owner AND f.table_name = t.table_name
  LEFT JOIN dba_mviews m ON m.owner = t.owner AND m.container_name = t.table_name
  LEFT JOIN dba_external_tables x ON x.owner = t.owner AND x.table_name = t.table_name
 WHERE t.owner = '&owner' AND REGEXP_LIKE(t.table_name, '&tbl_re')
   AND (f.table_name IS NOT NULL OR m.mview_name IS NOT NULL OR x.table_name IS NOT NULL OR t.iot_type IS NOT NULL
        OR t.nested = 'YES')
 ORDER BY t.table_name;
-- [T084b] FK dari tabel cakupan yang DITAHAN (keep_re/FDA/MV/eksternal) ke tabel cakupan lain: CASCADE CONSTRAINTS akan
-- menghapusnya, jadi retire_03_drop.sql berhenti (-20035). Diputuskan sebelum T087: tahan induknya juga atau alihkan FK.
SELECT 'D|HELDFK|' || c.table_name || '.' || c.constraint_name || '|->|' || p.table_name
  FROM dba_constraints c
  JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
 WHERE c.constraint_type = 'R' AND c.owner = '&owner' AND p.owner = '&owner'
   AND REGEXP_LIKE(c.table_name, '&tbl_re') AND REGEXP_LIKE(p.table_name, '&tbl_re') AND c.table_name <> p.table_name
   AND (REGEXP_LIKE(c.table_name, '&keep_re')
        OR EXISTS (SELECT 1 FROM dba_flashback_archive_tables f WHERE f.owner_name = c.owner AND f.table_name = c.table_name)
        OR EXISTS (SELECT 1 FROM dba_mviews m WHERE m.owner = c.owner AND m.container_name = c.table_name)
        OR EXISTS (SELECT 1 FROM dba_external_tables x WHERE x.owner = c.owner AND x.table_name = c.table_name))
 ORDER BY c.table_name, c.constraint_name;

-- E. Synonym yang menunjuk objek cakupan
SELECT 'E|' || CASE WHEN s.owner = 'PUBLIC' THEN 'PUBLICSYN' ELSE 'PRIVSYN' END || '|' || s.owner || '.' || s.synonym_name
       || '|->|' || s.table_name || '|db_link=' || NVL(s.db_link, '-')
  FROM dba_synonyms s
 WHERE s.table_owner = '&owner' AND (REGEXP_LIKE(s.table_name, '&tbl_re') OR REGEXP_LIKE(s.table_name, '&code_re'))
 ORDER BY s.owner, s.synonym_name;

-- F. Jalur pemulihan selain tabel (langkah 5): FDA, flashback database, undo, recyclebin
SELECT 'F|FDA|' || a.flashback_archive_name || '|retensi_hari=' || a.retention_in_days || '|status=' || NVL(a.status, '-')
  FROM dba_flashback_archive a
 ORDER BY a.flashback_archive_name;
SELECT 'F|FDATABLE|' || f.table_name || '|archive=' || f.flashback_archive_name
  FROM dba_flashback_archive_tables f
 WHERE f.owner_name = '&owner' AND REGEXP_LIKE(f.table_name, '&tbl_re')
 ORDER BY f.table_name;
SELECT 'F|DATABASE|flashback_on=' || d.flashback_on || '|log_mode=' || d.log_mode FROM v$database d;
SELECT 'F|PARAM|' || p.name || '=' || NVL(p.value, '-')
  FROM v$parameter p
 WHERE p.name IN ('undo_retention', 'db_flashback_retention_target', 'recyclebin', 'undo_management')
 ORDER BY p.name;
SELECT 'F|RECYCLEBIN|' || r.original_name || '|' || r.type || '|' || r.object_name || '|droptime=' || r.droptime
  FROM dba_recyclebin r
 WHERE r.owner = '&owner' AND REGEXP_LIKE(r.original_name, '&tbl_re')
 ORDER BY r.original_name;

-- G. Forms/Reports payroll (08§4, 02§2): dicek manual di server Forms/Reports dan menu aplikasi (langkah 2)
SELECT 'G|FORMS|' || column_value || '|cek: masih dipanggil menu/form lain? (manual)'
  FROM TABLE(sys.odcivarchar2list('PAYROLL001.fmb', 'SALATTREKAP.fmb', 'PAYPRINT.fmb', 'LOAN_RECOMENDATION.fmb',
                                  'LOAN_RECOMENDATION_ASMEN.fmb'));
SELECT 'G|REPORTS|' || column_value || '|cek: masih dipanggil menu/form lain? (manual)'
  FROM TABLE(sys.odcivarchar2list('PAYSLIP.rdf', 'SALARY001.rdf', 'SALARY003.rdf', 'SALARY004.rdf', 'SALARY005.rdf',
                                  'SALARY011.rdf', 'PPHSLIP01.rdf', 'LOAN_TRANS_REG*.rdf', 'LOAN_TRANSFER*.rdf',
                                  'LOAN_REP_PROJECTIONS*.rdf', 'THRSLIP.rep', 'BUKTIPOTONGSLIP.rep'));

-- Z. Ringkasan jumlah. Status BERSIH ditetapkan retire.sh dari baris C (keep=N = 0); grant dan synonym diurus retire_02.
SELECT 'Z|SUMMARY|tabel=' || (SELECT COUNT(*) FROM dba_tables t WHERE t.owner = '&owner' AND REGEXP_LIKE(t.table_name, '&tbl_re') AND t.temporary = 'N')
       || '|grant=' || (SELECT COUNT(*) FROM dba_tab_privs p WHERE p.owner = '&owner' AND (REGEXP_LIKE(p.table_name, '&tbl_re') OR REGEXP_LIKE(p.table_name, '&code_re')))
       || '|public_syn=' || (SELECT COUNT(*) FROM dba_synonyms s WHERE s.owner = 'PUBLIC' AND s.table_owner = '&owner' AND (REGEXP_LIKE(s.table_name, '&tbl_re') OR REGEXP_LIKE(s.table_name, '&code_re')))
       || '|fda_table=' || (SELECT COUNT(*) FROM dba_flashback_archive_tables f WHERE f.owner_name = '&owner' AND REGEXP_LIKE(f.table_name, '&tbl_re'))
       || '|keep_re=&keep_re'
  FROM dual;
SPOOL OFF

-- Jumlah baris + sidik isi per tabel (read-only) untuk dicocokkan dengan MANIFEST.json dan baseline arsip.
DEFINE fp_mode = 'LIST'
SPOOL FINGERPRINT.lst
@@retire_00_tables.sql
SPOOL OFF

SPOOL DONE.LST
SELECT 'DONE retire_01_check ' || TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') || ' db=' || SYS_CONTEXT('USERENV', 'DB_NAME')
       || ' dbid=' || (SELECT dbid FROM v$database) FROM dual;
SPOOL OFF
UNDEFINE owner tbl_re code_re txt_re keep_re nls_set fp_mode bad_names con_name_ con_dbid_
EXIT
