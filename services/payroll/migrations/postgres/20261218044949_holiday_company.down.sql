-- [T205] Kembali ke pyr_holiday global tanpa RLS dan tanpa guard periode. Baris kembar yang dibuang up tidak kembali;
-- libur company lain tetap ada sebagai baris global (tanggal bisa ganda lintas company).
DROP TRIGGER IF EXISTS trg_guard_holiday ON payroll.pyr_holiday;
DROP FUNCTION IF EXISTS payroll.fn_guard_holiday();
DROP POLICY IF EXISTS p_scope ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_ro ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_sel ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_ins ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_upd ON payroll.pyr_holiday;
ALTER TABLE payroll.pyr_holiday DISABLE ROW LEVEL SECURITY;
ALTER TABLE payroll.pyr_holiday
  DROP CONSTRAINT IF EXISTS uq_pyr_holiday_company_date,
  DROP CONSTRAINT IF EXISTS fk_pyr_holiday_company,
  DROP COLUMN IF EXISTS phd_company_id;
