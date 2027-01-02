DROP INDEX IF EXISTS payroll.ix_pe_ktp_hash;
ALTER TABLE payroll.pyr_employee DROP COLUMN IF EXISTS pe_ktp_hash;
