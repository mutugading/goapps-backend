-- [T209] Kembali ke tabel layout yang hanya bisa diubah DBA (isi layout tidak diubah).
DROP FUNCTION IF EXISTS payroll.fn_update_gl_export_layout(text, text[], text[]);
