-- [T209] D-116 (5): edit layout ekspor GL lewat fungsi SECURITY DEFINER. pyr_gl_export_layout tetap tanpa
-- INSERT/UPDATE/DELETE untuk payroll_app (deploy/grants.sql); satu-satunya jalur tulis aplikasi adalah fungsi ini.
-- * Validasi di DB (lapis kedua setelah proto/aplikasi): tepat 13 kunci tetap masing-masing sekali, jumlah header
--   sama dengan jumlah kunci, tiap header 1-60 karakter setelah btrim (kolom pgl_header sendiri varchar(100)).
-- * Ganti seluruh baris journal_type dalam satu transaksi (fungsi = satu statement-transaction pemanggil): DELETE lalu
--   INSERT; PK/UNIQUE DEFERRABLE tidak dipakai karena baris lama dihapus dulu.
-- * Pelanggaran validasi: RAISE ... ERRCODE 22023 (invalid_parameter_value); aplikasi memetakan ke INVALID_ARGUMENT.
-- * EXECUTE hanya payroll_app (deploy/grants.sql bagian 5); PUBLIC/payroll_etl/payroll_ro dicabut.
CREATE OR REPLACE FUNCTION payroll.fn_update_gl_export_layout(p_journal_type text, p_field_keys text[], p_headers text[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE
  v_keys constant text[] := ARRAY['no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate','lc'];
  v_n int;
  v_i int;
BEGIN
  IF p_journal_type IS NULL OR p_journal_type NOT IN ('GAJI', 'THR', 'BONUS') THEN
    RAISE EXCEPTION 'journal_type tidak dikenal: %', coalesce(p_journal_type, '<null>') USING ERRCODE = '22023';
  END IF;
  v_n := coalesce(array_length(p_field_keys, 1), 0);
  IF v_n <> 13 OR coalesce(array_length(p_headers, 1), 0) <> 13 THEN
    RAISE EXCEPTION 'layout harus 13 kolom (kunci %, header %)', v_n, coalesce(array_length(p_headers, 1), 0) USING ERRCODE = '22023';
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(p_field_keys) k WHERE k IS NULL OR k <> ALL (v_keys))
     OR (SELECT count(DISTINCT k) FROM unnest(p_field_keys) k) <> 13 THEN
    RAISE EXCEPTION 'layout harus memuat 13 field_key tetap masing-masing tepat sekali' USING ERRCODE = '22023';
  END IF;
  FOR v_i IN 1..13 LOOP
    IF p_headers[v_i] IS NULL OR char_length(btrim(p_headers[v_i])) NOT BETWEEN 1 AND 60 THEN
      RAISE EXCEPTION 'header kolom % harus 1-60 karakter', v_i USING ERRCODE = '22023';
    END IF;
  END LOOP;
  -- Serialise concurrent edits of the same journal type.
  PERFORM pg_advisory_xact_lock(hashtext('payroll.gl_export_layout'), hashtext(p_journal_type));
  DELETE FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = p_journal_type;
  INSERT INTO payroll.pyr_gl_export_layout (pgl_journal_type, pgl_position, pgl_field_key, pgl_header)
  SELECT p_journal_type, i, p_field_keys[i], btrim(p_headers[i]) FROM generate_series(1, 13) i;
END $$;
