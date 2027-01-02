-- [T205] D-116 (1)(2), D-113 (2): kalender libur per company. pyr_holiday keluar dari daftar tabel global (I20).
-- * phd_company_id NOT NULL + FK pyr_company. Baris lama (ETL MGT_PAYROLL_HOLIDAY) diisi company satu-satunya di
--   pyr_company; migrasi gagal bila ada baris tanpa company dan jumlah company bukan 1 (tidak menebak company).
-- * Unik (company, tanggal): satu kalender untuk semua divisi dalam company. Baris legacy kembar tanggal sama
--   dibuang, yang dipertahankan phd_id terkecil (jumlah dicatat di NOTICE).
-- * RLS company (pola 000016/000017/000049): payroll_app per scope company (fn_in_scope(company, NULL)), DML
--   penuh lewat grants.sql (tulis lewat RPC kalender, T207); payroll_ro p_ro baca semua; payroll_etl SELECT/
--   INSERT/UPDATE (grants.sql bagian 4, tanpa DELETE).
-- * D-116 (2) reprodusibilitas: trigger fn_guard_holiday menolak (P0001) tambah/ubah/hapus libur pada tanggal yang
--   jatuh di periode APPROVED/CLOSED company itu (divisi mana pun), untuk semua role termasuk ETL (pola fn_guard_closed).
-- * Idempoten (bisa dijalankan ulang).
-- Urutan rilis: hentikan ETL `sync inputs`, migrate up + deploy/grants.sql, lalu deploy biner baru (LoadHoliday
-- lama tanpa company gagal NOT NULL; biner baru butuh kolom ini).
ALTER TABLE payroll.pyr_holiday ADD COLUMN IF NOT EXISTS phd_company_id smallint;

DO $$
DECLARE
  n_rows bigint;
  n_co   bigint;
  v_co   smallint;
  n_dup  bigint;
BEGIN
  SELECT count(*) INTO n_rows FROM payroll.pyr_holiday WHERE phd_company_id IS NULL;
  IF n_rows = 0 THEN
    RETURN;
  END IF;
  SELECT count(*), min(pco_company_id) INTO n_co, v_co FROM payroll.pyr_company;
  IF n_co <> 1 THEN
    RAISE EXCEPTION 'pyr_holiday: % baris tanpa company dan pyr_company berisi % company; isi phd_company_id manual (D-116 (1))',
      n_rows, n_co;
  END IF;
  UPDATE payroll.pyr_holiday SET phd_company_id = v_co WHERE phd_company_id IS NULL;
  DELETE FROM payroll.pyr_holiday h
  WHERE EXISTS (SELECT 1 FROM payroll.pyr_holiday k
                WHERE k.phd_company_id = h.phd_company_id AND k.phd_date = h.phd_date AND k.phd_id < h.phd_id);
  GET DIAGNOSTICS n_dup = ROW_COUNT;
  RAISE NOTICE 'pyr_holiday: % baris diisi company %, % baris kembar tanggal dibuang (phd_id terkecil dipertahankan)',
    n_rows, v_co, n_dup;
END $$;

ALTER TABLE payroll.pyr_holiday ALTER COLUMN phd_company_id SET NOT NULL;
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'payroll.pyr_holiday'::regclass AND conname = 'fk_pyr_holiday_company') THEN
    ALTER TABLE payroll.pyr_holiday ADD CONSTRAINT fk_pyr_holiday_company FOREIGN KEY (phd_company_id) REFERENCES payroll.pyr_company;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'payroll.pyr_holiday'::regclass AND conname = 'uq_pyr_holiday_company_date') THEN
    ALTER TABLE payroll.pyr_holiday ADD CONSTRAINT uq_pyr_holiday_company_date UNIQUE (phd_company_id, phd_date);
  END IF;
END $$;

ALTER TABLE payroll.pyr_holiday ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_ro ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_sel ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_ins ON payroll.pyr_holiday;
DROP POLICY IF EXISTS p_etl_upd ON payroll.pyr_holiday;
CREATE POLICY p_scope ON payroll.pyr_holiday TO payroll_app
  USING (payroll.fn_in_scope(phd_company_id, NULL)) WITH CHECK (payroll.fn_in_scope(phd_company_id, NULL));
CREATE POLICY p_ro ON payroll.pyr_holiday FOR SELECT TO payroll_ro USING (true);
CREATE POLICY p_etl_sel ON payroll.pyr_holiday FOR SELECT TO payroll_etl USING (true);
CREATE POLICY p_etl_ins ON payroll.pyr_holiday FOR INSERT TO payroll_etl WITH CHECK (true);
CREATE POLICY p_etl_upd ON payroll.pyr_holiday FOR UPDATE TO payroll_etl USING (true) WITH CHECK (true);

-- Guard periode terkunci (D-116 (2)). SECURITY DEFINER: payroll_etl hanya punya hak kolom di pyr_period dan app
-- dibatasi RLS scope divisi; tanggal libur company harus dicek terhadap semua divisi. EXECUTE dicabut di grants.sql.
CREATE OR REPLACE FUNCTION payroll.fn_guard_holiday() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE v_co smallint; v_date date; v_yymm int; v_div text; v_sts payroll.period_status;
BEGIN
  IF TG_OP = 'UPDATE' AND to_jsonb(NEW) = to_jsonb(OLD) THEN
    RETURN NEW;
  END IF;
  FOR v_co, v_date IN SELECT * FROM (VALUES (OLD.phd_company_id, OLD.phd_date), (NEW.phd_company_id, NEW.phd_date)) x(c, d)
                      WHERE c IS NOT NULL LOOP
    SELECT pp_yymm, pp_division, pp_status INTO v_yymm, v_div, v_sts FROM payroll.pyr_period
    WHERE pp_company_id = v_co AND pp_status IN ('APPROVED', 'CLOSED') AND v_date BETWEEN pp_date_from AND pp_date_to
    ORDER BY pp_yymm, pp_division LIMIT 1;
    IF FOUND THEN
      RAISE EXCEPTION 'Libur % company % jatuh di periode % % yang sudah %, tidak boleh diubah', v_date, v_co, v_yymm, v_div, v_sts
        USING ERRCODE = 'P0001';
    END IF;
  END LOOP;
  RETURN COALESCE(NEW, OLD);
END $$;
DROP TRIGGER IF EXISTS trg_guard_holiday ON payroll.pyr_holiday;
CREATE TRIGGER trg_guard_holiday BEFORE INSERT OR UPDATE OR DELETE ON payroll.pyr_holiday
  FOR EACH ROW EXECUTE FUNCTION payroll.fn_guard_holiday();
