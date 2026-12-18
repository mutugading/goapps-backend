-- [T133] D-101: guard kurs BOOK. pyr_fx_rate bersifat global, tetapi pyr_gl_export/pyr_run di bawah RLS (scope company/division):
-- pemanggil berscope JAKARTA tidak melihat FINAL milik SOLO. Fungsi SECURITY DEFINER (pemilik = migrator, tanpa FORCE RLS,
-- pola 000024/000035) hanya mengembalikan boolean: adakah ekspor GL FINAL (journal type mana pun) untuk bulan yymm. Tidak ada baris bocor.
CREATE OR REPLACE FUNCTION payroll.fn_gl_final_exists(p_yymm int) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
  SELECT EXISTS (SELECT 1 FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
                  WHERE x.pge_status = 'FINAL' AND r.pr_yymm = p_yymm)
$$;
