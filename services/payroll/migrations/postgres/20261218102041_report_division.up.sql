-- [T216] D-121 (1)(2): teks laporan BANK per divisi (cabang Bank Mandiri, rekening escrow perusahaan, dua penandatangan).
-- * Satu baris per (company, divisi), FK komposit ke pyr_division_ref. Semua teks NOT NULL dan tidak kosong (CHECK btrim):
--   export BANK (CLI + API) membaca baris divisi run itu dan gagal bila tidak ada, tanpa fallback ke env/divisi lain.
-- * Rekening escrow = rekening perusahaan, bukan PII karyawan: tidak dienkripsi (D-121 (1)).
-- * RLS scope divisi (pola 000016): payroll_app hanya baris company:divisi dalam scope (fn_in_scope); payroll_ro p_ro baca
--   semua; payroll_etl tanpa hak. grants.sql: payroll_app SELECT/INSERT/UPDATE (tanpa DELETE, tidak ada RPC hapus).
-- * Isi awal SOLO/JAKARTA lewat UI oleh HR/Finance (D-121 (5)), bukan seed.
-- * Idempoten (bisa dijalankan ulang).
CREATE TABLE IF NOT EXISTS payroll.pyr_report_division (
  prd_company_id     smallint     NOT NULL,
  prd_division       varchar(30)  NOT NULL,
  prd_bank_branch    varchar(100) NOT NULL CHECK (btrim(prd_bank_branch) <> ''),
  prd_escrow_account varchar(40)  NOT NULL CHECK (btrim(prd_escrow_account) <> ''),
  prd_signer1_name   varchar(100) NOT NULL CHECK (btrim(prd_signer1_name) <> ''),
  prd_signer1_title  varchar(100) NOT NULL CHECK (btrim(prd_signer1_title) <> ''),
  prd_signer2_name   varchar(100) NOT NULL CHECK (btrim(prd_signer2_name) <> ''),
  prd_signer2_title  varchar(100) NOT NULL CHECK (btrim(prd_signer2_title) <> ''),
  created_by         varchar(64)  NOT NULL,
  created_at         timestamptz  NOT NULL DEFAULT now(),
  updated_by         varchar(64),
  updated_at         timestamptz,
  CONSTRAINT pk_pyr_report_division PRIMARY KEY (prd_company_id, prd_division),
  CONSTRAINT fk_pyr_report_division_div FOREIGN KEY (prd_company_id, prd_division) REFERENCES payroll.pyr_division_ref
);

ALTER TABLE payroll.pyr_report_division ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_report_division;
DROP POLICY IF EXISTS p_ro ON payroll.pyr_report_division;
CREATE POLICY p_scope ON payroll.pyr_report_division TO payroll_app
  USING (payroll.fn_in_scope(prd_company_id, prd_division)) WITH CHECK (payroll.fn_in_scope(prd_company_id, prd_division));
CREATE POLICY p_ro ON payroll.pyr_report_division FOR SELECT TO payroll_ro USING (true);
