-- [T246] Lepas snapshot grup biaya per run; laporan kembali membaca pe_cost_group live.
ALTER TABLE payroll.pyr_salary_head DROP COLUMN IF EXISTS psh_cost_group;
