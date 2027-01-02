-- [T216] Hapus tabel teks laporan BANK per divisi. Isinya hilang; export BANK versi sebelum T216 membaca env lagi.
DROP TABLE IF EXISTS payroll.pyr_report_division;
