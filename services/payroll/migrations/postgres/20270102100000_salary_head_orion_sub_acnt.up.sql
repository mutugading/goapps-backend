-- [T262] Sub-akun Orion karyawan dibekukan per run (D-139): psh_orion_sub_acnt = pe_orion_sub_acnt saat run ditulis, sehingga
-- ekspor ulang GL periode CLOSED tidak berubah walaupun sub-akun di master karyawan berubah sesudahnya.
-- NULL = head dari sebelum migrasi ini atau hasil ETL legacy: ekspor GL jatuh ke pe_orion_sub_acnt live.
-- Tidak ada backfill: baris di periode CLOSED dijaga fn_guard_closed.
ALTER TABLE payroll.pyr_salary_head ADD COLUMN IF NOT EXISTS psh_orion_sub_acnt varchar(30);
