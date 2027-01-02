-- [T191] Retensi riwayat run `sync hris-emp` (D-112 (1), temuan review T187).
-- payroll_etl/payroll_app tidak punya DELETE di pyr_emp_sync_run/_item (riwayat append-only, 000065), jadi purge
-- lewat fungsi SECURITY DEFINER (pola fn_purge_idempotency, 000021). Hanya run lebih tua dari p_keep yang dihapus
-- (item ikut lewat ON DELETE CASCADE); run baru tidak tersentuh. p_keep dibatasi minimal 30 hari supaya salah ketik
-- tidak menghapus riwayat yang masih dipakai layar baca. EXECUTE hanya untuk payroll_etl (job/CLI), lihat deploy/grants.sql.
CREATE OR REPLACE FUNCTION payroll.fn_purge_emp_sync_run(p_keep interval DEFAULT interval '24 months') RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE v_n bigint;
BEGIN
  IF p_keep IS NULL OR p_keep < interval '30 days' THEN
    RAISE EXCEPTION 'retensi riwayat sync minimal 30 hari (diminta %)', p_keep USING ERRCODE = '22023';
  END IF;
  DELETE FROM payroll.pyr_emp_sync_run WHERE pesr_run_at < now() - p_keep;
  GET DIAGNOSTICS v_n = ROW_COUNT;
  RETURN v_n;
END $$;
