-- [T084] Cakupan bersama skrip retirement legacy (08§7, D-88 (5)). Dipanggil @@ oleh retire_01_check.sql dan
-- retire_02_generate.sql supaya keduanya memakai definisi objek payroll yang sama. Hanya DEFINE, tidak ada SQL.
--   owner    schema pemilik data gaji legacy
--   tbl_re   tabel data gaji: MGT_PAYROLL_* dan MGT_THR_* (sama dengan archive_spool.sql T082, termasuk junk 08§3)
--   code_re  kode PL/SQL payroll dari 08§4 (PRC/FNC payroll, THR/bonus, slip PPh, trigger tabel payroll).
--            FNC_OT_PIVOT_MGT, FUNC_CALC_DATE_OT_MGT, OBJ_SAL_COMPNT_CALC sengaja di luar cakupan (usang, bisa dipakai modul
--            absensi); bila masih dirujuk, mereka muncul di retire_01_check bagian C sebagai dependensi.
--   txt_re   penyaring awal teks DBA_SOURCE / job (gabungan awalan tbl_re + code_re)
--   keep_re  tabel cakupan yang DIPERTAHANKAN (master tanpa nominal yang masih dirujuk, 08§7 langkah 4). Default '^$' = tidak
--            ada. Diubah HANYA dengan keputusan tertulis di sign-off kedua 3.8 (runbook-retirement.md); tabel ini tetap
--            diarsip, tidak di-REVOKE, tidak di-DROP, dan rujukan ke sana tidak menggagalkan status BERSIH.
-- Kriteria bersama (satu sumber, dipanggil @@ oleh check dan generate): retire_00_extdep.sql (rujukan dari luar cakupan) dan
-- retire_00_tables.sql (himpunan tabel yang boleh di-DROP, jumlah baris + sidik isi, baris DROP/DITAHAN).
DEFINE owner   = 'MGTDAT'
DEFINE tbl_re  = '^MGT_(PAYROLL|THR)_'
DEFINE code_re = '^(PRC_SALARY_|PRC_RUN_PAYROLL_|PRC_EMP_PAY_|FNC_MGT_PAYROLL_|FNC_MGT_THR_|FNC_MGT_BONUS_|FNC_PPH_SLIP_|TRG_MGT_PAYROLL_|TRG_MGT_THR_)'
DEFINE txt_re  = 'MGT_(PAYROLL|THR)_|PRC_SALARY_|PRC_RUN_PAYROLL_|PRC_EMP_PAY_|FNC_MGT_(PAYROLL|THR|BONUS)_|FNC_PPH_SLIP_|TRG_MGT_(PAYROLL|THR)_'
DEFINE keep_re = '^$'
-- [T084b] NLS sesi tetap (review T084 temuan 5, 9): check, generate, dan berkas keluaran (lewat EXECUTE IMMEDIATE di blok
-- prasyarat) memakai nilai yang sama, jadi REGEXP/perbandingan biner (bukan linguistik/case-insensitive), angka TM9 dengan titik
-- desimal, kalender Gregorian, dan TIMESTAMP WITH LOCAL TIME ZONE tetap -> sidik isi tidak bergantung NLS klien DBA.
DEFINE nls_set = "NLS_SORT = BINARY NLS_COMP = BINARY NLS_NUMERIC_CHARACTERS = '.,' NLS_CALENDAR = 'GREGORIAN' NLS_DATE_FORMAT = 'YYYY-MM-DD HH24:MI:SS' TIME_ZONE = '+00:00'"
SET SQLBLANKLINES OFF
