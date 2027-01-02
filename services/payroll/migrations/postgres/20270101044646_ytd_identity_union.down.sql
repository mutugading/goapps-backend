-- [T248] Kembalikan fn_ytd_members ke isi 20261219065438 (kunci efektif COALESCE(pe_npwp_hash, pe_ktp_hash), D-108 (2)(b)) dan
-- hapus pe_npwp_kind. Down hanya bersama rollback kode (penulis hash T248 mengisi kolom ini).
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

ALTER TABLE payroll.pyr_employee DROP CONSTRAINT IF EXISTS ck_pe_npwp_kind;
ALTER TABLE payroll.pyr_employee DROP COLUMN IF EXISTS pe_npwp_kind;
