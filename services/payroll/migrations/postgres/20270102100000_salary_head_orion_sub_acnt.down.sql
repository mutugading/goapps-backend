-- [T262] Lepas snapshot sub-akun Orion per run; ekspor GL kembali membaca pe_orion_sub_acnt live.
ALTER TABLE payroll.pyr_salary_head DROP COLUMN IF EXISTS psh_orion_sub_acnt;
