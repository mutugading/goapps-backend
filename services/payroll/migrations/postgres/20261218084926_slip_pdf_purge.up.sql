-- [T212] D-116 (6), D-118: purge salinan PDF slip yang sudah kedaluwarsa (pyr_slip_pdf, T211).
-- payroll_app/payroll_etl tidak punya DELETE di tabelnya (append-only dari sisi role), jadi purge lewat fungsi SECURITY DEFINER
-- (pola fn_purge_emp_sync_run 20261218011154). Hanya baris psf_expires_at < p_before dalam satu company yang dihapus.
-- * p_apply = false: hanya menghitung (dry-run), tanpa audit. p_apply = true: hapus + SATU baris audit per purge (ETL_PURGE_SLIP_PDF;
--   isi: company, batas waktu, jumlah; tanpa NIK, tanpa isi PDF).
-- * p_before dibatasi <= now(): salinan yang belum kedaluwarsa tidak bisa terhapus lewat salah ketik. Salinan basi karena
--   fingerprint beda (D-118) tidak dikenali di sini: tetap ada sampai psf_expires_at lewat.
-- * EXECUTE hanya payroll_etl (job/CLI `sync prune-slip-pdf`), lihat deploy/grants.sql bagian 5.
CREATE OR REPLACE FUNCTION payroll.fn_purge_slip_pdf(p_company smallint, p_before timestamptz, p_apply boolean DEFAULT false)
RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE v_n int;
BEGIN
  IF p_company IS NULL OR NOT EXISTS (SELECT 1 FROM payroll.pyr_company WHERE pco_company_id = p_company) THEN
    RAISE EXCEPTION 'company tidak dikenal: %', coalesce(p_company::text, '<null>') USING ERRCODE = '22023';
  END IF;
  IF p_before IS NULL OR p_before > now() THEN
    RAISE EXCEPTION 'batas purge salinan slip harus <= sekarang (diminta %)', coalesce(p_before::text, '<null>') USING ERRCODE = '22023';
  END IF;
  IF p_apply IS NOT TRUE THEN
    SELECT count(*)::int INTO v_n FROM payroll.pyr_slip_pdf WHERE psf_company_id = p_company AND psf_expires_at < p_before;
    RETURN v_n;
  END IF;
  DELETE FROM payroll.pyr_slip_pdf WHERE psf_company_id = p_company AND psf_expires_at < p_before;
  GET DIAGNOSTICS v_n = ROW_COUNT;
  INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_after)
  VALUES ('etl', 'ETL_PURGE_SLIP_PDF', 'pyr_slip_pdf', p_company::text, p_company,
          jsonb_build_object('deleted', v_n, 'expired_before', p_before));
  RETURN v_n;
END $$;
