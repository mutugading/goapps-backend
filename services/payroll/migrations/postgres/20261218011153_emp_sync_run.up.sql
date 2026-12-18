-- [T187] Riwayat run `sync hris-emp` (D-112 (1), D-109 (8)): satu baris per run (dry-run maupun -apply) + item laporan.
-- Nilai PII (KTP/NPWP/rekening/email/tgl lahir) sudah di-mask oleh empsync (D-17); tabel ini tidak pernah memuat nilai polos.
-- Nomor 000065: 000063/000064 sudah dipakai T164/T165 di feat/payroll-fase0-1.
-- Pola 000025/000049: payroll_etl hanya SELECT+INSERT (riwayat append-only, juga di policy), payroll_app baca per scope
-- company:division (hak tulis dicabut di deploy/grants.sql), payroll_ro baca semua (p_ro).
-- Baris tanpa divisi (run tanpa -division; item laporan tanpa divisi, mis. SYS_ID/NIK kosong) hanya terlihat oleh user
-- yang punya scope di SEMUA divisi company itu, supaya user SOLO tidak membaca hitungan/NIK divisi lain (review T187).
-- Kolom teks sengaja lebar (text): NIK/divisi mentah dari HRIS bisa lebih panjang dari kolom master, dan itulah yang
-- dilaporkan (TOO_LONG, INVALID_HRIS); INSERT riwayat tidak boleh gagal karena data jelek.
CREATE TABLE IF NOT EXISTS payroll.pyr_emp_sync_run (
  pesr_id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  pesr_company_id   smallint    NOT NULL REFERENCES payroll.pyr_company,
  pesr_division     text,                              -- NULL = semua divisi company
  pesr_hris_company text        NOT NULL,
  pesr_run_at       timestamptz NOT NULL DEFAULT now(),
  pesr_apply        boolean     NOT NULL,
  pesr_applied      boolean     NOT NULL,
  pesr_hris_rows    integer     NOT NULL,
  pesr_payroll_rows integer     NOT NULL,
  pesr_over_limit   boolean     NOT NULL,
  pesr_counts       jsonb       NOT NULL DEFAULT '{}'::jsonb,
  pesr_actor        varchar(64) NOT NULL,
  UNIQUE (pesr_id, pesr_company_id)                    -- target FK komposit item
);
CREATE INDEX IF NOT EXISTS ix_pesr_company_run ON payroll.pyr_emp_sync_run (pesr_company_id, pesr_run_at DESC);

CREATE TABLE IF NOT EXISTS payroll.pyr_emp_sync_item (
  pesi_id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  pesi_run_id     bigint      NOT NULL,
  pesi_company_id smallint    NOT NULL,
  pesi_division   text,
  pesi_category   text        NOT NULL,                -- UPDATE | CREATE | kategori laporan (empsync.Cat*)
  pesi_nik        text        NOT NULL DEFAULT '',
  pesi_field      text        NOT NULL DEFAULT '',
  pesi_old        text        NOT NULL DEFAULT '',     -- ter-mask untuk field PII ('***' atau '')
  pesi_new        text        NOT NULL DEFAULT '',
  pesi_note       text        NOT NULL DEFAULT '',
  -- company item = company run-nya: kolom ini penentu scope RLS item
  FOREIGN KEY (pesi_run_id, pesi_company_id) REFERENCES payroll.pyr_emp_sync_run (pesr_id, pesr_company_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS ix_pesi_run ON payroll.pyr_emp_sync_item (pesi_run_id, pesi_category);

ALTER TABLE payroll.pyr_emp_sync_run  ENABLE ROW LEVEL SECURITY;
ALTER TABLE payroll.pyr_emp_sync_item ENABLE ROW LEVEL SECURITY;

DO $$
DECLARE t record;
BEGIN
  FOR t IN SELECT * FROM (VALUES
    ('pyr_emp_sync_run',  'pesr_company_id', 'pesr_division'),
    ('pyr_emp_sync_item', 'pesi_company_id', 'pesi_division')
  ) AS v(tbl, co, dv) LOOP
    EXECUTE format('DROP POLICY IF EXISTS p_etl_sel ON payroll.%I', t.tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_etl_ins ON payroll.%I', t.tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_scope ON payroll.%I', t.tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_ro ON payroll.%I', t.tbl);
    EXECUTE format('CREATE POLICY p_etl_sel ON payroll.%I FOR SELECT TO payroll_etl USING (true)', t.tbl);
    EXECUTE format('CREATE POLICY p_etl_ins ON payroll.%I FOR INSERT TO payroll_etl WITH CHECK (true)', t.tbl);
    EXECUTE format($p$CREATE POLICY p_scope ON payroll.%1$I FOR SELECT TO payroll_app USING (
      CASE WHEN %3$I IS NOT NULL THEN payroll.fn_in_scope(%2$I, %3$I)
           ELSE NOT EXISTS (SELECT 1 FROM payroll.pyr_division_ref d
                            WHERE d.pdr_company_id = %2$I AND NOT payroll.fn_in_scope(d.pdr_company_id, d.pdr_code)) END)$p$,
      t.tbl, t.co, t.dv);
    EXECUTE format('CREATE POLICY p_ro ON payroll.%I FOR SELECT TO payroll_ro USING (true)', t.tbl);
  END LOOP;
END $$;
