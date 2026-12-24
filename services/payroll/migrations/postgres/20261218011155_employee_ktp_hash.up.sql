-- [T192] Kunci YTD cadangan dari KTP (D-108 (2)(a)): pasangan ganti NIK tanpa NPWP tetap bisa digabung lewat KTP 16 digit.
-- pe_ktp_hash = HMAC-SHA256 (kunci yang sama dengan pe_npwp_hash) atas 16 digit KTP yang lolos CleanKTP; KTP tidak valid = NULL.
-- NPWP 16 digit yang sama dengan KTP menghasilkan hash identik. Penulis: ETL, master (Create/Update), sync hris-emp, rotate-pii,
-- backfill (T193). pe_npwp_hash TIDAK diisi dari KTP supaya asal nilainya jelas. Hak tabel pyr_employee berlaku per tabel
-- (deploy/grants.sql), jadi kolom baru ikut tanpa grant tambahan.
ALTER TABLE payroll.pyr_employee ADD COLUMN pe_ktp_hash bytea;
COMMENT ON COLUMN payroll.pyr_employee.pe_ktp_hash IS 'HMAC-SHA256 KTP 16 digit valid (kunci YTD cadangan, D-108); NULL = KTP kosong/tidak valid';
CREATE INDEX ix_pe_ktp_hash ON payroll.pyr_employee (pe_company_id, pe_ktp_hash);
