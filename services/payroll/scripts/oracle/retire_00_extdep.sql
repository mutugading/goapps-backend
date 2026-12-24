-- [T084] Rujukan ke objek cakupan dari LUAR cakupan (08§7 syarat 4). Satu SELECT, dipanggil @@ di dalam SPOOL oleh
-- retire_01_check.sql (bagian C) dan retire_02_generate.sql (EXTDEP.lst). Satu baris per (jenis, perujuk, objek):
--   C|<DEP|DEPSYN|FK|SOURCE|SCHEDJOB|DBMSJOB>|<perujuk>|<tipe>|->|<objek cakupan>|keep=<Y|N>
-- keep=Y = objek cocok keep_re (dipertahankan, tidak menggagalkan BERSIH). Perujuk "di dalam cakupan" = objek milik owner yang
-- namanya cocok tbl_re/code_re dan BUKAN keep_re (tabel yang dipertahankan tetap dihitung sebagai perujuk luar).
-- retire.sh menetapkan status BERSIH = tidak ada baris keep=N; retire_02_generate menolak berkas keluaran bila ada. Synonym tidak dihitung sebagai perujuk (dilaporkan di bagian E), tetapi objek yang memakai
-- synonym ke objek cakupan dihitung (DEPSYN). SOURCE/JOB = teks yang menyebut nama objek cakupan utuh (SQL dinamis).
-- [T084b] '$' di nama objek di-escape sebelum disambung ke pola REGEXP (lainnya sudah disaring retire_00_names.sql ke
-- [A-Z0-9_$#], dan '#' bukan meta); NLS_SORT=BINARY di sesi (nls_set) membuat rentang A-Z biner.
SELECT 'C|' || r.kind || '|' || r.ref_by || '|' || r.ref_type || '|->|' || r.obj
       || '|keep=' || CASE WHEN REGEXP_LIKE(r.obj, '&keep_re') THEN 'Y' ELSE 'N' END
  FROM (SELECT 'DEP' AS kind, d.owner || '.' || d.name AS ref_by, d.type AS ref_type, d.referenced_name AS obj
          FROM dba_dependencies d
         WHERE d.referenced_owner = '&owner'
           AND (REGEXP_LIKE(d.referenced_name, '&tbl_re') OR REGEXP_LIKE(d.referenced_name, '&code_re'))
           AND d.type <> 'SYNONYM'
           AND NOT (d.owner = '&owner' AND (REGEXP_LIKE(d.name, '&tbl_re') OR REGEXP_LIKE(d.name, '&code_re'))
                    AND NOT REGEXP_LIKE(d.name, '&keep_re'))
        UNION
        SELECT 'DEPSYN', d.owner || '.' || d.name, d.type, s.table_name
          FROM dba_dependencies d
          JOIN dba_synonyms s ON s.owner = d.referenced_owner AND s.synonym_name = d.referenced_name
         WHERE s.table_owner = '&owner' AND s.db_link IS NULL
           AND (REGEXP_LIKE(s.table_name, '&tbl_re') OR REGEXP_LIKE(s.table_name, '&code_re'))
           AND d.type <> 'SYNONYM'
           AND NOT (d.owner = '&owner' AND (REGEXP_LIKE(d.name, '&tbl_re') OR REGEXP_LIKE(d.name, '&code_re'))
                    AND NOT REGEXP_LIKE(d.name, '&keep_re'))
        UNION
        SELECT 'FK', c.owner || '.' || c.table_name || '.' || c.constraint_name, 'CONSTRAINT', p.table_name
          FROM dba_constraints c
          JOIN dba_constraints p ON p.owner = c.r_owner AND p.constraint_name = c.r_constraint_name
         WHERE c.constraint_type = 'R' AND p.owner = '&owner' AND REGEXP_LIKE(p.table_name, '&tbl_re')
           AND NOT (c.owner = '&owner' AND REGEXP_LIKE(c.table_name, '&tbl_re') AND NOT REGEXP_LIKE(c.table_name, '&keep_re'))
        UNION
        SELECT 'SOURCE', s.owner || '.' || s.name, s.type, o.object_name
          FROM (SELECT DISTINCT owner, name, type, UPPER(text) AS txt
                  FROM dba_source
                 WHERE REGEXP_LIKE(UPPER(text), '&txt_re') AND owner NOT IN ('SYS', 'SYSTEM')) s
          JOIN (SELECT DISTINCT object_name FROM dba_objects
                 WHERE owner = '&owner' AND (REGEXP_LIKE(object_name, '&tbl_re') OR REGEXP_LIKE(object_name, '&code_re'))) o
            ON REGEXP_LIKE(s.txt, '(^|[^A-Z0-9_$#])' || REPLACE(o.object_name, '$', '\$') || '($|[^A-Z0-9_$#])')
         WHERE NOT (s.owner = '&owner' AND (REGEXP_LIKE(s.name, '&tbl_re') OR REGEXP_LIKE(s.name, '&code_re'))
                    AND NOT REGEXP_LIKE(s.name, '&keep_re'))
        UNION
        SELECT 'SCHEDJOB', j.owner || '.' || j.job_name, 'JOB enabled=' || j.enabled, o.object_name
          FROM dba_scheduler_jobs j
          JOIN (SELECT DISTINCT object_name FROM dba_objects
                 WHERE owner = '&owner' AND (REGEXP_LIKE(object_name, '&tbl_re') OR REGEXP_LIKE(object_name, '&code_re'))) o
            ON REGEXP_LIKE(UPPER(j.job_action), '(^|[^A-Z0-9_$#])' || REPLACE(o.object_name, '$', '\$') || '($|[^A-Z0-9_$#])')
        UNION
        SELECT 'DBMSJOB', j.schema_user || '.JOB' || j.job, 'JOB broken=' || j.broken, o.object_name
          FROM dba_jobs j
          JOIN (SELECT DISTINCT object_name FROM dba_objects
                 WHERE owner = '&owner' AND (REGEXP_LIKE(object_name, '&tbl_re') OR REGEXP_LIKE(object_name, '&code_re'))) o
            ON REGEXP_LIKE(UPPER(j.what), '(^|[^A-Z0-9_$#])' || REPLACE(o.object_name, '$', '\$') || '($|[^A-Z0-9_$#])')) r
 ORDER BY r.obj, r.kind, r.ref_by;
