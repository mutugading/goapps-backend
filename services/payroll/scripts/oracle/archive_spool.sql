-- [T082] Spool ARSIP seluruh tabel payroll legacy (08§7 syarat 3, D-88 (6b)). Hanya SELECT: tidak ada tabel atau objek
-- yang diubah. Dijalankan IT sebagai MGTDAT (atau DBA) dari folder tujuan KOSONG; butuh SQL*Plus >= 12.2 (Instant Client 23).
--
-- Daftar tabel diambil dari DBA_TABLES saat dijalankan (bukan daftar tetap): OWNER = MGTDAT dan nama MGT_PAYROLL_% atau
-- MGT_THR_%, sehingga tabel backup/junk 08§3 (COMPNT_EMP_2022.._NW, EMP_TEMP, THR_DETAIL_DUMMY, dst.) ikut tanpa disebut.
-- Keluaran di folder kerja:
--   TABLES.lst   satu nama tabel per baris (urut abjad), ditulis PERTAMA
--   <TABEL>.psv  pemisah '|', baris 1 = nama kolom (sama dengan tabelnya); tabel kosong = hanya baris judul
--   DONE.LST     ditulis TERAKHIR; tanpa DONE.LST = spool gagal/terputus (archive manifest menolak foldernya)
--   gen_archive.sql  skrip hasil generate (aman dihapus; tidak masuk arsip karena bukan .psv)
-- Error ORA/OS menghentikan skrip (WHENEVER ... EXIT) sebelum DONE.LST. Kolom tipe yang tidak bisa dibawa utuh ke PSV
-- (BLOB, LONG, BFILE, XMLTYPE, dst.) MENGGAGALKAN spool, bukan dilewati diam-diam.
-- Teks: CR/LF -> spasi dan '|' -> U+00A6, sama dengan scripts/oracle-spool/spool_one.sql.
-- Verifikasi sesudahnya: `archive manifest -dir <folder>` (baris, byte, sha256; menolak folder tak lengkap).
--
-- Pemakaian: sqlplus -S /nolog, connect (kredensial lewat stdin, bukan argv), lalu  @archive_spool.sql
DEFINE owner = 'MGTDAT'
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
WHENEVER OSERROR EXIT FAILURE ROLLBACK
SET TERMOUT OFF FEEDBACK OFF VERIFY OFF HEADING OFF PAGESIZE 0 LINESIZE 32767 LONG 1000000 TRIMSPOOL ON NUMWIDTH 40
ALTER SESSION SET NLS_NUMERIC_CHARACTERS = '.,';
ALTER SESSION SET NLS_DATE_FORMAT = 'YYYY-MM-DD HH24:MI:SS';
ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF6';
ALTER SESSION SET NLS_TIMESTAMP_TZ_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM';

-- Cegah arsip yang diam-diam kehilangan data: tipe kolom di luar daftar yang diangkut ke PSV = hentikan.
DECLARE
  n  PLS_INTEGER;
  ex VARCHAR2(400);
BEGIN
  SELECT COUNT(*), MIN(c.table_name || '.' || c.column_name || ' ' || c.data_type)
    INTO n, ex
    FROM dba_tab_columns c
    JOIN dba_tables t ON t.owner = c.owner AND t.table_name = c.table_name
   WHERE t.owner = '&owner'
     AND (t.table_name LIKE 'MGT\_PAYROLL\_%' ESCAPE '\' OR t.table_name LIKE 'MGT\_THR\_%' ESCAPE '\')
     AND t.temporary = 'N'
     AND c.data_type NOT IN ('VARCHAR2','CHAR','NVARCHAR2','NCHAR','CLOB','NCLOB','NUMBER','FLOAT','BINARY_FLOAT',
                             'BINARY_DOUBLE','DATE','RAW')
     AND c.data_type NOT LIKE 'TIMESTAMP%';
  IF n > 0 THEN
    RAISE_APPLICATION_ERROR(-20001, 'archive_spool: ' || n || ' kolom bertipe tidak didukung, contoh ' || ex);
  END IF;
  SELECT COUNT(*) INTO n
    FROM dba_tables
   WHERE owner = '&owner'
     AND (table_name LIKE 'MGT\_PAYROLL\_%' ESCAPE '\' OR table_name LIKE 'MGT\_THR\_%' ESCAPE '\')
     AND temporary = 'N';
  IF n = 0 THEN
    RAISE_APPLICATION_ERROR(-20002, 'archive_spool: DBA_TABLES tidak mengembalikan tabel (hak SELECT pada DBA_TABLES?)');
  END IF;
END;
/

SPOOL TABLES.lst
SELECT table_name
  FROM dba_tables
 WHERE owner = '&owner'
   AND (table_name LIKE 'MGT\_PAYROLL\_%' ESCAPE '\' OR table_name LIKE 'MGT\_THR\_%' ESCAPE '\')
   AND temporary = 'N'
 ORDER BY table_name;
SPOOL OFF

-- Generate satu blok SPOOL + SELECT per tabel dari DBA_TAB_COLUMNS (urutan kolom = COLUMN_ID).
SPOOL gen_archive.sql
SELECT 'SPOOL ' || t.table_name || '.psv' || CHR(10)
    || 'SELECT ' || (
         SELECT LISTAGG(CASE
                  WHEN c.data_type IN ('VARCHAR2','CHAR','NVARCHAR2','NCHAR','CLOB','NCLOB') THEN
                    'REPLACE(REPLACE(REPLACE(' || c.column_name || ',CHR(13),'' ''),CHR(10),'' ''),''|'',UNISTR(''\00A6'')) AS ' || c.column_name
                  WHEN c.data_type = 'RAW' THEN 'RAWTOHEX(' || c.column_name || ') AS ' || c.column_name
                  ELSE c.column_name END, ', ') WITHIN GROUP (ORDER BY c.column_id)
           FROM dba_tab_columns c
          WHERE c.owner = t.owner AND c.table_name = t.table_name)
    || ' FROM &owner..' || t.table_name || ';' || CHR(10)
    || 'SPOOL OFF'
  FROM dba_tables t
 WHERE t.owner = '&owner'
   AND (t.table_name LIKE 'MGT\_PAYROLL\_%' ESCAPE '\' OR t.table_name LIKE 'MGT\_THR\_%' ESCAPE '\')
   AND t.temporary = 'N'
 ORDER BY t.table_name;
SPOOL OFF

SET MARKUP CSV ON DELIMITER '|' QUOTE OFF
SET HEADING ON
@gen_archive.sql
SET MARKUP CSV OFF
SET HEADING OFF

SPOOL DONE.LST
SELECT 'DONE ' || COUNT(*) || ' tabel ' || TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS')
  FROM dba_tables
 WHERE owner = '&owner'
   AND (table_name LIKE 'MGT\_PAYROLL\_%' ESCAPE '\' OR table_name LIKE 'MGT\_THR\_%' ESCAPE '\')
   AND temporary = 'N';
SPOOL OFF
UNDEFINE owner
EXIT
