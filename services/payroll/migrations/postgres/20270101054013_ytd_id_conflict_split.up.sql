-- [T248a] D-134 (5): konflik identitas pajak tidak menggagalkan run; subjek konflik dipecah per penempatan. Satu sumber aturan
-- untuk run (ytdSQL), fn_ytd_out_of_scope, report A1 dan laporan PPh tahunan.
-- * fn_ytd_conflicts(company, ids, depth): SECURITY DEFINER, hanya JUMLAH per akar yang subjeknya konflik = dalam anggota
--   fn_ytd_members TANPA saringan scope ada dua hash NPWP 16 digit berbeda (pe_npwp_kind 16 atau NULL = belum di-backfill,
--   sisi ketat; sama dengan run.NPWP16HashE) atau dua hash KTP berbeda. Dihitung atas seluruh subjek (bukan hanya baris yang
--   terlihat RLS/scope pemanggil), jadi run, A1 dan laporan sepakat apa pun scope-nya. Akar wajib dalam scope pemanggil.
--   n_kind_null = anggota ber-hash NPWP dengan jenis belum diketahui (petunjuk `sync backfill-npwp-kind`). Tanpa hash/nominal.
-- * fn_ytd_subject(company, ids, depth, scoped): fn_ytd_members dengan pemecahan: akar yang subjeknya konflik hanya beranggota
--   dirinya sendiri (YTD sendiri, seperti tanpa pasangan) dan membawa c_* (jumlah anggota/NPWP16/KTP/kind NULL; 0 = tidak
--   konflik). SECURITY INVOKER seperti fn_ytd_members.
-- * fn_ytd_ids_out_of_scope: isi sama dengan 20261219065438, anggota dari fn_ytd_subject (akar konflik tidak punya penempatan
--   di luar scope yang dijumlah, jadi tidak ditolak karena penempatan yang memang tidak digabung).
-- * fn_ytd_members: isi sama dengan 20270101044646, kecuali (T248a (e), EXPLAIN ANALYZE ±3.000 karyawan sintetis, angka di
--   ARCHIVE): in_chain lewat LEFT JOIN ke rantai (bukan EXISTS berkorelasi yang men-scan CTE per anggota), dan `SET jit = off`
--   di ketiga fungsi: estimasi baris CTE rekursif (jutaan) memicu JIT ±0,9 s per panggilan, padahal eksekusinya belasan ms.
--   Predikat OR hash tetap memakai ix_pe_npwp_hash/ix_pe_ktp_hash (BitmapOr).
-- Grant di deploy/grants.sql (D-66 C(2)).
CREATE OR REPLACE FUNCTION payroll.fn_ytd_members(p_company smallint, p_ids bigint[], p_depth int, p_scoped boolean)
RETURNS TABLE (root_id bigint, m_id bigint, in_chain boolean)
LANGUAGE sql STABLE SET jit = off AS $$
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
  SELECT s.root, s.id, c.id IS NOT NULL
  FROM subj s LEFT JOIN (SELECT DISTINCT root, id FROM chain) c ON c.root = s.root AND c.id = s.id
$$;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_conflicts(p_company smallint, p_ids bigint[], p_depth int)
RETURNS TABLE (root_id bigint, n_members int, n_npwp16 int, n_ktp int, n_kind_null int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = payroll, pg_catalog SET jit = off AS $$
  SELECT m.root_id, count(*)::int,
    count(DISTINCT CASE WHEN COALESCE(e.pe_npwp_kind, 16) = 16 THEN e.pe_npwp_hash END)::int,
    count(DISTINCT e.pe_ktp_hash)::int,
    (count(*) FILTER (WHERE e.pe_npwp_hash IS NOT NULL AND e.pe_npwp_kind IS NULL))::int
  FROM payroll.fn_ytd_members(p_company, ARRAY(
    SELECT t.pe_id FROM payroll.pyr_employee t
    WHERE t.pe_id = ANY (p_ids) AND t.pe_company_id = p_company AND payroll.fn_in_scope(p_company, t.pe_division)), p_depth, false) m
  JOIN payroll.pyr_employee e ON e.pe_id = m.m_id
  GROUP BY m.root_id
  HAVING count(DISTINCT CASE WHEN COALESCE(e.pe_npwp_kind, 16) = 16 THEN e.pe_npwp_hash END) > 1
      OR count(DISTINCT e.pe_ktp_hash) > 1
$$;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_subject(p_company smallint, p_ids bigint[], p_depth int, p_scoped boolean)
RETURNS TABLE (root_id bigint, m_id bigint, in_chain boolean, c_members int, c_npwp16 int, c_ktp int, c_kind_null int)
LANGUAGE sql STABLE SET jit = off AS $$
  SELECT m.root_id, m.m_id, m.in_chain,
    COALESCE(c.n_members, 0), COALESCE(c.n_npwp16, 0), COALESCE(c.n_ktp, 0), COALESCE(c.n_kind_null, 0)
  FROM payroll.fn_ytd_members(p_company, p_ids, p_depth, p_scoped) m
  LEFT JOIN payroll.fn_ytd_conflicts(p_company, p_ids, p_depth) c ON c.root_id = m.root_id
  WHERE c.root_id IS NULL OR m.m_id = m.root_id
$$;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_ids_out_of_scope(
  p_company smallint, p_ids bigint[], p_from int, p_to int, p_depth int)
RETURNS TABLE (out_id bigint, out_placements int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
  WITH mem AS (
    SELECT m.root_id, e.pe_nik m_nik, e.pe_division m_div
    FROM payroll.fn_ytd_subject(p_company, ARRAY(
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
