-- [T212] Kembali ke tanpa purge salinan slip (baris di pyr_slip_pdf tidak disentuh).
DROP FUNCTION IF EXISTS payroll.fn_purge_slip_pdf(smallint, timestamptz, boolean);
