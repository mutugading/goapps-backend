-- [T246] Grup biaya dibekukan per run (D-138): psh_cost_group = pe_cost_group saat run ditulis, sehingga ekspor ulang GL,
-- bank, dan reco periode CLOSED tidak berubah walaupun grup karyawan berubah sesudahnya (sync HRIS / daftar MB).
-- NULL = head dari sebelum migrasi ini, hasil ETL legacy, atau karyawan tanpa grup saat Commit: laporan jatuh ke pe_cost_group live.
-- Tidak ada backfill: baris di periode CLOSED dijaga fn_guard_closed.
ALTER TABLE payroll.pyr_salary_head ADD COLUMN IF NOT EXISTS psh_cost_group varchar(15);
