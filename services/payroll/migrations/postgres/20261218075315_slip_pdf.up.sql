-- [T211] D-116 (6), 16§2.7: salinan PDF slip ber-password (retain_pdf, default off lewat PAYROLL_SLIP_RETAIN_PDF).
-- * Satu baris per (company, run, nik): PDF persis seperti yang diunduh/dikirim (sudah ber-password DOB), dienkripsi lagi
--   dengan kunci PII (pgp_sym_encrypt_bytea, kunci lewat setting transaksi app.pii_key). psf_sha256 = sha256 PDF itu
--   (sebelum enkripsi kunci PII), dicek saat dipakai ulang. Kedaluwarsa (psf_expires_at = +90 hari) = render ulang;
--   purge lewat fungsi SECURITY DEFINER + CLI (T212).
-- * D-118: psf_fingerprint = sha256 input slip yang bisa berubah sesudah run (tanggal lahir/kebijakan password, pe_version,
--   nama company, waktu approve, logo/teks slip). Salinan dipakai hanya bila fingerprint sama; beda = render ulang.
-- * RLS (pola 20261218044949): payroll_app per scope company (fn_in_scope(company, NULL)) DAN run-nya terlihat oleh user
--   (RLS pyr_run = scope divisi), jadi user SOLO tidak membaca salinan JAKARTA. payroll_ro p_ro baca semua (ciphertext,
--   tanpa kunci). payroll_etl tanpa hak. grants.sql: payroll_app SELECT/INSERT saja (tanpa UPDATE/DELETE langsung).
-- * Baris ikut terhapus bila run dihapus (ON DELETE CASCADE, seperti pyr_salary_head).
-- * Idempoten (bisa dijalankan ulang).
CREATE TABLE IF NOT EXISTS payroll.pyr_slip_pdf (
  psf_company_id smallint    NOT NULL REFERENCES payroll.pyr_company,
  psf_run_id     bigint      NOT NULL REFERENCES payroll.pyr_run ON DELETE CASCADE,
  psf_nik        varchar(15) NOT NULL,
  psf_pdf        bytea       NOT NULL, -- pgp_sym_encrypt_bytea(PDF ber-password, kunci PII)
  psf_sha256     bytea       NOT NULL CHECK (octet_length(psf_sha256) = 32),
  psf_fingerprint bytea      NOT NULL CHECK (octet_length(psf_fingerprint) = 32), -- sha256 input slip (D-118)
  psf_created_at timestamptz NOT NULL DEFAULT now(),
  psf_expires_at timestamptz NOT NULL,
  CONSTRAINT pk_pyr_slip_pdf PRIMARY KEY (psf_company_id, psf_run_id, psf_nik)
);
CREATE INDEX IF NOT EXISTS ix_pyr_slip_pdf_expires ON payroll.pyr_slip_pdf (psf_expires_at);

ALTER TABLE payroll.pyr_slip_pdf ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_slip_pdf;
DROP POLICY IF EXISTS p_ro ON payroll.pyr_slip_pdf;
CREATE POLICY p_scope ON payroll.pyr_slip_pdf TO payroll_app
  USING (payroll.fn_in_scope(psf_company_id, NULL)
         AND EXISTS (SELECT 1 FROM payroll.pyr_run r WHERE r.pr_id = psf_run_id AND r.pr_company_id = psf_company_id))
  WITH CHECK (payroll.fn_in_scope(psf_company_id, NULL)
         AND EXISTS (SELECT 1 FROM payroll.pyr_run r WHERE r.pr_id = psf_run_id AND r.pr_company_id = psf_company_id));
CREATE POLICY p_ro ON payroll.pyr_slip_pdf FOR SELECT TO payroll_ro USING (true);
