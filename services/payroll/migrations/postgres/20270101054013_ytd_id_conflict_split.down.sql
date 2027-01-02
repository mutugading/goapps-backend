-- [T248a] Kembalikan fn_ytd_ids_out_of_scope ke isi 20261219065438 (anggota fn_ytd_members, tanpa pemecahan konflik) dan
-- fn_ytd_members ke isi 20270101044646, hapus fn_ytd_subject/fn_ytd_conflicts. Down hanya bersama rollback kode (run/A1/laporan T248a memanggil fn_ytd_subject).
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

DROP FUNCTION IF EXISTS payroll.fn_ytd_subject(smallint, bigint[], int, boolean);
DROP FUNCTION IF EXISTS payroll.fn_ytd_conflicts(smallint, bigint[], int);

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
  ), subj AS (
    SELECT c.root, c.id FROM chain c
    UNION
    SELECT s.root, e.pe_id
    FROM subj s JOIN payroll.pyr_employee x ON x.pe_id = s.id
    JOIN payroll.pyr_employee e ON e.pe_company_id = p_company AND e.pe_id <> x.pe_id
     AND (e.pe_id = x.pe_prev_employee_id
       OR e.pe_npwp_hash IN (x.pe_npwp_hash, x.pe_ktp_hash)
       OR e.pe_ktp_hash IN (x.pe_npwp_hash, x.pe_ktp_hash))
     AND (NOT p_scoped OR payroll.fn_in_scope(e.pe_company_id, e.pe_division))
  )
  SELECT s.root, s.id, EXISTS (SELECT 1 FROM chain c WHERE c.root = s.root AND c.id = s.id) FROM subj s
$$;
