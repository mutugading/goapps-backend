-- [T242] D-133 (2): daftar departemen grup biaya MB dikelola di GoApps (bukan FM_DEPARTMENT legacy).
-- CONTRACT diturunkan dari status kerja HRIS (pe_employment_status, D-133 (1)); MB dari tabel ini; sisanya MGT.
-- Satu baris per (company, divisi, kode departemen). Seed awal sekali: SOLO 'MB' (dump 2026-12-22, 20 karyawan aktif).
CREATE TABLE IF NOT EXISTS payroll.pyr_dept_cost_group (
  pdcg_company_id smallint    NOT NULL REFERENCES payroll.pyr_company,
  pdcg_division   varchar(30) NOT NULL,
  pdcg_dept_code  varchar(50) NOT NULL,
  pdcg_cost_group varchar(15) NOT NULL DEFAULT 'MB' CHECK (pdcg_cost_group = 'MB'),
  created_by      varchar(64) NOT NULL DEFAULT session_user,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (pdcg_company_id, pdcg_division, pdcg_dept_code),
  FOREIGN KEY (pdcg_company_id, pdcg_division) REFERENCES payroll.pyr_division_ref
);

-- RLS (I20) mengikuti pola scope: app lewat p_scope, ro baca semua (000049), etl/sync membaca (SELECT) untuk menurunkan grup.
ALTER TABLE payroll.pyr_dept_cost_group ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_dept_cost_group;
CREATE POLICY p_scope ON payroll.pyr_dept_cost_group TO payroll_app
  USING (payroll.fn_in_scope(pdcg_company_id, pdcg_division)) WITH CHECK (payroll.fn_in_scope(pdcg_company_id, pdcg_division));
DROP POLICY IF EXISTS p_ro ON payroll.pyr_dept_cost_group;
CREATE POLICY p_ro ON payroll.pyr_dept_cost_group FOR SELECT TO payroll_ro USING (true);
DROP POLICY IF EXISTS p_etl_sel ON payroll.pyr_dept_cost_group;
CREATE POLICY p_etl_sel ON payroll.pyr_dept_cost_group FOR SELECT TO payroll_etl USING (true);

-- Seed sekali (idempoten; hanya bila company MGT dan divisi SOLO ada: lingkungan tanpa company ini tidak diisi).
INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code, created_by)
SELECT c.pco_company_id, 'SOLO', 'MB', 'seed-D133'
FROM payroll.pyr_company c
WHERE c.pco_code = 'MGT'
  AND EXISTS (SELECT 1 FROM payroll.pyr_division_ref d WHERE d.pdr_company_id = c.pco_company_id AND d.pdr_code = 'SOLO')
ON CONFLICT DO NOTHING;
