-- [T084] Himpunan tabel cakupan + jumlah baris + sidik isi (satu sumber untuk retire_01_check dan retire_02_generate).
-- HANYA membaca: blok PL/SQL ini menjalankan SELECT dinamis (COUNT + ORA_HASH) dan menulis TEKS lewat DBMS_OUTPUT; tidak ada
-- DDL/DCL/DML yang dieksekusi. Dipanggil @@ di dalam SPOOL; substitusi fp_mode memilih:
--   LIST  satu baris per tabel: <TABEL>|<baris>|<sidik>|<kelas>    (FINGERPRINT.lst)
--   GEN   TEKS untuk retire_03_drop.sql: blok cek isi per tabel DROP (berhenti bila berubah), lalu perintah per tabel
-- Kelas: DROP = di-DROP di T087; HELD:<alasan> = tidak di-DROP otomatis (KEEP = keep_re, FDA = Flashback Data Archive,
-- MVIEW = kontainer MV, EXTERNAL = tabel eksternal); SECONDARY:<tipe> = segmen IOT overflow/mapping atau nested table (ikut
-- tabel induknya). Baris + sidik dihitung untuk semua kecuali SECONDARY ('-') = SUM per baris ORA_HASH(gabungan ORA_HASH
-- tiap kolom): tak bergantung urutan baris, tidak memuat isi data. CLOB/NCLOB disidik dari panjang + 1000 karakter pertama,
-- BLOB dari panjang; tipe lain = gagal (sama dengan archive_spool.sql T082).
-- [T084b] (review T084 temuan 5) TO_CHAR angka/tanggal memuat parameter NLS eksplisit, jadi sidik saat check, generate, dan
-- saat retire_03_drop.sql dijalankan DBA (sesi apa pun) sama walau NLS_NUMERIC_CHARACTERS/NLS_CALENDAR klien berbeda.
-- (temuan 11) GEN juga menulis cek FK: CASCADE CONSTRAINTS hanya boleh menghapus FK yang anak DAN induknya kelas DROP;
-- FK dari tabel HELD (KEEP/FDA/MVIEW/EXTERNAL) atau schema lain ke tabel DROP = -20035 sebelum DROP pertama.
SET SERVEROUTPUT ON SIZE UNLIMITED FORMAT WRAPPED
DECLARE
  TYPE t_names IS TABLE OF VARCHAR2(128);
  mode_ CONSTANT VARCHAR2(8) := '&fp_mode';
  drops t_names := t_names();
  q     VARCHAR2(32767);
  n     NUMBER;
  h     NUMBER;
  FUNCTION fp_query(p_table VARCHAR2) RETURN VARCHAR2 IS
    r VARCHAR2(32767);
    x VARCHAR2(400);
  BEGIN
    FOR c IN (SELECT column_name, data_type FROM dba_tab_columns
               WHERE owner = '&owner' AND table_name = p_table ORDER BY column_id) LOOP
      x := '"' || c.column_name || '"';
      IF c.data_type IN ('VARCHAR2', 'CHAR', 'NVARCHAR2', 'NCHAR') THEN
        NULL;
      ELSIF c.data_type IN ('NUMBER', 'FLOAT', 'BINARY_FLOAT', 'BINARY_DOUBLE') THEN
        x := 'TO_CHAR(' || x || q'~, 'TM9', 'NLS_NUMERIC_CHARACTERS=''.,''')~';
      ELSIF c.data_type = 'DATE' THEN
        x := 'TO_CHAR(' || x || q'~, 'SYYYYMMDDHH24MISS', 'NLS_CALENDAR=GREGORIAN')~';
      ELSIF c.data_type LIKE 'TIMESTAMP%' THEN
        x := 'TO_CHAR(' || x || q'~, 'SYYYYMMDDHH24MISSFF9', 'NLS_CALENDAR=GREGORIAN')~';
      ELSIF c.data_type = 'RAW' THEN
        x := 'RAWTOHEX(' || x || ')';
      ELSIF c.data_type IN ('CLOB', 'NCLOB') THEN
        x := 'TO_CHAR(DBMS_LOB.GETLENGTH(' || x || q'~), 'TM9', 'NLS_NUMERIC_CHARACTERS=''.,''') || CHR(58) || TO_CHAR(DBMS_LOB.SUBSTR(~'
           || x || ', 1000, 1))';
      ELSIF c.data_type = 'BLOB' THEN
        x := 'TO_CHAR(DBMS_LOB.GETLENGTH(' || x || q'~), 'TM9', 'NLS_NUMERIC_CHARACTERS=''.,''')~';
      ELSE
        RAISE_APPLICATION_ERROR(-20041, 'retire: tipe kolom tidak didukung ' || p_table || '.' || c.column_name || ' ' || c.data_type);
      END IF;
      -- Satu kolom per baris: teks keluaran tetap di bawah batas panjang baris SQL*Plus walau kolomnya banyak.
      r := r || CASE WHEN r IS NOT NULL THEN CHR(10) || ' || CHR(124) || ' END || 'ORA_HASH(' || x || ')';
    END LOOP;
    RETURN 'SELECT COUNT(*), NVL(SUM(ORA_HASH(' || r || ')), 0) FROM "&owner"."' || p_table || '"';
  END;
BEGIN
  IF mode_ NOT IN ('LIST', 'GEN') THEN
    RAISE_APPLICATION_ERROR(-20040, 'retire: fp_mode harus LIST atau GEN');
  END IF;
  FOR t IN (SELECT tb.table_name,
                   CASE WHEN tb.iot_type IN ('IOT_OVERFLOW', 'IOT_MAPPING') THEN 'SECONDARY:' || tb.iot_type
                        WHEN tb.nested = 'YES' THEN 'SECONDARY:NESTED'
                        WHEN REGEXP_LIKE(tb.table_name, '&keep_re') THEN 'HELD:KEEP'
                        WHEN EXISTS (SELECT 1 FROM dba_flashback_archive_tables f
                                      WHERE f.owner_name = tb.owner AND f.table_name = tb.table_name) THEN 'HELD:FDA'
                        WHEN EXISTS (SELECT 1 FROM dba_mviews m
                                      WHERE m.owner = tb.owner AND m.container_name = tb.table_name) THEN 'HELD:MVIEW'
                        WHEN EXISTS (SELECT 1 FROM dba_external_tables x
                                      WHERE x.owner = tb.owner AND x.table_name = tb.table_name) THEN 'HELD:EXTERNAL'
                        ELSE 'DROP' END AS cls
              FROM dba_tables tb
             WHERE tb.owner = '&owner' AND REGEXP_LIKE(tb.table_name, '&tbl_re') AND tb.temporary = 'N'
             ORDER BY tb.table_name) LOOP
    n := NULL;
    h := NULL;
    q := NULL;
    IF t.cls NOT LIKE 'SECONDARY%' THEN
      q := fp_query(t.table_name);
      EXECUTE IMMEDIATE q INTO n, h;
    END IF;
    IF mode_ = 'LIST' THEN
      DBMS_OUTPUT.PUT_LINE(t.table_name || '|' || NVL(TO_CHAR(n), '-') || '|' || NVL(TO_CHAR(h), '-') || '|' || t.cls);
    ELSIF t.cls = 'DROP' THEN
      drops.EXTEND;
      drops(drops.COUNT) := t.table_name;
      -- Isi saat eksekusi harus = isi saat generate (yang oleh retire.sh dicocokkan dengan baseline arsip).
      DBMS_OUTPUT.PUT_LINE('-- FP|' || t.table_name || '|' || n || '|' || h);
      DBMS_OUTPUT.PUT_LINE('DECLARE n NUMBER; h NUMBER; BEGIN EXECUTE IMMEDIATE ''' || REPLACE(q, '''', '''''')
                           || ''' INTO n, h; IF n <> ' || n || ' OR h <> ' || h
                           || ' THEN RAISE_APPLICATION_ERROR(-20036, ''isi ' || t.table_name
                           || ' berubah sejak generate: arsip ulang (T085), generate ulang, jangan lanjut''); END IF; END;');
      DBMS_OUTPUT.PUT_LINE('/');
    ELSE
      DBMS_OUTPUT.PUT_LINE('-- DITAHAN ' || t.cls || ': ' || t.table_name
                           || ' tidak di-DROP; keputusan Finance + IT dicatat di sign-off kedua (runbook-retirement.md).');
    END IF;
  END LOOP;
  IF mode_ = 'GEN' THEN
    -- FK yang akan ikut terhapus oleh CASCADE CONSTRAINTS harus seluruhnya antar-tabel DROP (anak dan induk). Daftar nama di
    -- teks = tabel DROP saat generate (sudah lolos retire_00_names.sql), satu per baris.
    DBMS_OUTPUT.PUT_LINE('-- FK ke tabel DROP dari tabel yang tidak di-DROP (HELD/schema lain) = berhenti (CASCADE tidak boleh menghapusnya).');
    DBMS_OUTPUT.PUT_LINE('DECLARE n NUMBER; BEGIN');
    DBMS_OUTPUT.PUT_LINE('  SELECT COUNT(*) INTO n FROM dba_constraints c');
    DBMS_OUTPUT.PUT_LINE('    JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name');
    DBMS_OUTPUT.PUT_LINE('   WHERE c.constraint_type = ''R'' AND p.owner = ''&owner'' AND p.table_name IN (SELECT column_value FROM TABLE(sys.odcivarchar2list(');
    FOR i IN 1 .. drops.COUNT LOOP
      DBMS_OUTPUT.PUT_LINE('     ''' || drops(i) || '''' || CASE WHEN i < drops.COUNT THEN ',' END);
    END LOOP;
    DBMS_OUTPUT.PUT_LINE('     )))');
    DBMS_OUTPUT.PUT_LINE('     AND NOT (c.owner = ''&owner'' AND c.table_name IN (SELECT column_value FROM TABLE(sys.odcivarchar2list(');
    FOR i IN 1 .. drops.COUNT LOOP
      DBMS_OUTPUT.PUT_LINE('     ''' || drops(i) || '''' || CASE WHEN i < drops.COUNT THEN ',' END);
    END LOOP;
    DBMS_OUTPUT.PUT_LINE('     ))));');
    DBMS_OUTPUT.PUT_LINE('  IF n > 0 THEN RAISE_APPLICATION_ERROR(-20035, n || '' FK dari tabel DITAHAN/luar cakupan merujuk tabel DROP: '
                         || 'tahan induknya juga atau alihkan FK dulu''); END IF;');
    DBMS_OUTPUT.PUT_LINE('END;');
    DBMS_OUTPUT.PUT_LINE('/');
    DBMS_OUTPUT.PUT_LINE('-- Semua cek isi lulus. DROP tabel (struktur + data, tidak masuk recyclebin):');
    FOR i IN 1 .. drops.COUNT LOOP
      DBMS_OUTPUT.PUT_LINE('-- tabel ' || i || '/' || drops.COUNT);
      DBMS_OUTPUT.PUT_LINE('DROP TABLE "&owner"."' || drops(i) || '" CASCADE CONSTRAINTS PURGE;');
    END LOOP;
  END IF;
END;
/
SET SERVEROUTPUT OFF
