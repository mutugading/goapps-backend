-- [T228] D-125 (2): kunci YTD satu sumber. Rantai pe_prev_employee_id + kunci efektif COALESCE(pe_npwp_hash, pe_ktp_hash)
-- (D-108 (2)(b)) pindah ke satu fungsi bersama yang dipakai run (ytdSQL di loader_tax.go), fn_ytd_out_of_scope, dan
-- report A1 (D-124 (2)). Logika tidak berubah: hasil run dan fn_ytd_out_of_scope wajib identik (test YTD/PPh tetap hijau).
--
-- * fn_ytd_members(company, ids, depth, scoped): anggota subjek pajak per pe_id akar = rantai pe_prev_employee_id (maks depth,
--   pelindung siklus) + setiap penempatan company yang memakai salah satu kunci efektif rantai itu (NPWP sama, atau tanpa NPWP
--   dengan KTP sama). in_chain = anggota rantai (dipakai YTD_NPWP_CONFLICT, YTD_NO_NPWP). scoped = setiap baris anggota juga
--   disaring fn_in_scope (perilaku ytdSQL; payroll_ro membaca lintas divisi lewat p_ro, jadi saringan eksplisit). SECURITY
--   INVOKER: dipanggil payroll_app tetap kena RLS; dipanggil dari fungsi SECURITY DEFINER berjalan sebagai pemilik.
-- * fn_ytd_ids_out_of_scope(company, ids, from, to, depth): SECURITY DEFINER, hanya JUMLAH penempatan di luar scope per akar
--   yang punya DETAIL run ACTIVE atau addition P7 pada rentang (tanpa nominal); akar wajib dalam scope pemanggil (selain itu
--   tidak muncul). Sama dengan isi fn_ytd_out_of_scope sejak 20261218011156, tetapi per pe_id (report A1 memuat juga
--   karyawan nonaktif).
-- * fn_ytd_out_of_scope: signature dan hasil tetap (grant tidak berubah), isinya memanggil fn_ytd_ids_out_of_scope.
-- Grant ada di deploy/grants.sql (D-66 C(2)).
CREATE OR REPLACE FUNCTION payroll.fn_ytd_members(p_company smallint, p_ids bigint[], p_depth int, p_scoped boolean)
RETURNS TABLE (root_id bigint, m_id bigint, in_chain boolean)
LANGUAGE sql STABLE AS $$
  WITH RECURSIVE chain AS (
    SELECT e.pe_id root, e.pe_id id, e.pe_prev_employee_id prev, 1 depth
    FROM payroll.pyr_employee e WHERE e.pe_id = ANY (p_ids) AND e.pe_company_id = p_company
    UNION ALL
    SELECT c.root, e.pe_id, e.pe_prev_employee_id, c.depth + 1
    FROM chain c JOIN payroll.pyr_employee e ON e.pe_id = c.prev AND e.pe_company_id = p_company
     AND (NOT p_scoped OR payroll.fn_in_scope(e.pe_company_id, e.pe_division))
    WHERE c.depth < p_depth
  ), hashes AS (
    SELECT DISTINCT c.root, COALESCE(e.pe_npwp_hash, e.pe_ktp_hash) h FROM chain c JOIN payroll.pyr_employee e ON e.pe_id = c.id
    WHERE COALESCE(e.pe_npwp_hash, e.pe_ktp_hash) IS NOT NULL
  ), mem AS (
    SELECT c.root, c.id, true in_chain FROM chain c
    UNION ALL
    SELECT x.root, e.pe_id, false
    FROM hashes x JOIN payroll.pyr_employee e ON e.pe_company_id = p_company
     AND (e.pe_npwp_hash = x.h OR (e.pe_npwp_hash IS NULL AND e.pe_ktp_hash = x.h))
     AND (NOT p_scoped OR payroll.fn_in_scope(e.pe_company_id, e.pe_division))
  )
  SELECT m.root, m.id, bool_or(m.in_chain) FROM mem m GROUP BY m.root, m.id
$$;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_ids_out_of_scope(
  p_company smallint, p_ids bigint[], p_from int, p_to int, p_depth int)
RETURNS TABLE (out_id bigint, out_placements int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
  WITH mem AS (
    SELECT m.root_id, e.pe_nik m_nik, e.pe_division m_div
    FROM payroll.fn_ytd_members(p_company, ARRAY(
      SELECT t.pe_id FROM payroll.pyr_employee t
      WHERE t.pe_id = ANY (p_ids) AND t.pe_company_id = p_company AND payroll.fn_in_scope(p_company, t.pe_division)), p_depth, false) m
    JOIN payroll.pyr_employee e ON e.pe_id = m.m_id
  )
  SELECT m.root_id, count(DISTINCT (m.m_nik, m.m_div))::int
  FROM mem m
  WHERE NOT payroll.fn_in_scope(p_company, m.m_div)
    AND (EXISTS (
      SELECT 1 FROM payroll.pyr_run r
      JOIN payroll.pyr_salary_detail d ON d.psd_run_id = r.pr_id AND d.psd_nik = m.m_nik
      WHERE r.pr_company_id = p_company AND r.pr_division = m.m_div AND r.pr_status = 'ACTIVE'
        AND r.pr_parent_run_id IS NULL AND r.pr_yymm BETWEEN p_from AND p_to)
    OR EXISTS (
      SELECT 1 FROM payroll.pyr_addition a
      WHERE a.pa_company_id = p_company AND a.pa_division = m.m_div AND a.pa_nik = m.m_nik
        AND a.pa_type = 'Potongan' AND a.pa_id = 7 AND a.pa_yymm BETWEEN p_from AND p_to))
  GROUP BY m.root_id
$$;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_out_of_scope(
  p_company smallint, p_division varchar, p_from int, p_to int, p_niks text[], p_depth int)
RETURNS TABLE (out_nik text, out_placements int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
  SELECT e.pe_nik::text, o.out_placements
  FROM payroll.fn_ytd_ids_out_of_scope(p_company, ARRAY(
    SELECT t.pe_id FROM payroll.pyr_employee t
    WHERE payroll.fn_in_scope(p_company, p_division)
      AND t.pe_company_id = p_company AND t.pe_division = p_division AND t.pe_sts_payroll = 2
      AND (p_niks = '{}' OR t.pe_nik = ANY (p_niks))), p_from, p_to, p_depth) o
  JOIN payroll.pyr_employee e ON e.pe_id = o.out_id
$$;
