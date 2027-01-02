-- =============================================================================
-- Payroll — grant objek (DBA, D-66 C(2), T028n2). Dijalankan OWNER (payroll_migrator, otomatis ROLE
-- payroll_owner) SESUDAH SETIAP `migrate up`. Migrasi tidak memuat GRANT/REVOKE (ADR 0001, lint R4).
--
-- Deklaratif & idempoten: hak tabel/sequence role payroll_app/_etl/_ro di schema payroll + payroll_stg
-- di-reset lalu diberikan ulang ke keadaan akhir (setara hasil migrasi s.d. 000053, bukan urutan sejarahnya).
-- Satu transaksi: aplikasi yang sedang jalan tidak pernah melihat keadaan tanpa grant.
--
-- Hak tingkat cluster/DB/schema (CONNECT, TEMP, USAGE schema, default privileges) ada di bootstrap.sql.
--
-- MENAMBAH TABEL BARU: payroll_ro & payroll_app otomatis dapat SELECT / DML penuh (bagian 2–3); kalau
-- app harus lebih sempit, tambahkan ke daftar pengecualian di bagian 3. payroll_etl TIDAK otomatis dapat
-- apa pun di schema payroll (bagian 4, daftar eksplisit). Fungsi baru: bagian 5. Panduan: docs/database.md.
--
-- Pakai: psql "postgres://payroll_migrator:...@host:5432/payroll_db" -v ON_ERROR_STOP=1 -f deploy/grants.sql
-- Tes testcontainers menjalankan berkas ini lewat database/sql (tanpa meta-command psql).
-- =============================================================================
BEGIN;

-- 0. GUARD: GRANT/REVOKE by a non-owner only WARNs ("no privileges were granted") and psql still exits 0. Without
-- the `SET role = 'payroll_owner'` setting of payroll_migrator (bootstrap.sql) the deploy Job would turn green
-- with no grants at all, so fail loudly instead (T028n5).
DO $$
BEGIN
  IF current_user <> 'payroll_owner' THEN
    RAISE EXCEPTION 'grants.sql must run as payroll_owner (current_user=%): check the role setting of payroll_migrator', current_user;
  END IF;
END $$;

-- 1. RESET: cabut semua hak objek ketiga role (REVOKE di tingkat tabel ikut mencabut grant per kolom).
REVOKE ALL ON ALL TABLES    IN SCHEMA payroll, payroll_stg FROM payroll_app, payroll_etl, payroll_ro;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA payroll, payroll_stg FROM payroll_app, payroll_etl, payroll_ro;

-- 2. payroll_ro (grup NOLOGIN; login payroll_recon): baca semua, lintas divisi lewat policy p_ro (000049, T033g2).
GRANT SELECT ON ALL TABLES IN SCHEMA payroll, payroll_stg TO payroll_ro;

-- 3. payroll_app: DML penuh di payroll (04§11), staging hanya baca, lalu dipersempit.
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA payroll TO payroll_app;
GRANT SELECT ON ALL TABLES IN SCHEMA payroll_stg TO payroll_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA payroll TO payroll_app;
-- audit append-only (04§11)
REVOKE UPDATE, DELETE ON payroll.pyr_audit_log FROM payroll_app;
-- rule dikelola migrator/role admin dengan approval (04§11); log ETL & scope user hanya dibaca (000016, 000025)
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_rule_set, payroll.pyr_rule_constant, payroll.pyr_rule_component,
  payroll.pyr_migration_log, payroll.pyr_user_scope FROM payroll_app;
-- dokumen/email: template, policy, akun hanya SELECT (D-62); item distribusi tanpa DELETE (jejak audit) (000041)
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_doc_template, payroll.pyr_slip_password_policy,
  payroll.pyr_mail_account, payroll.pyr_mail_template FROM payroll_app;
REVOKE DELETE ON payroll.pyr_distribution_item FROM payroll_app;
-- rumus & aturan subsidi (K8, 4-eyes): app belum menulisnya; aktivasi lewat fn_activate_formula/_subsidy SECURITY DEFINER
-- bersama UI formula Fase 2 (D-77 (3), T033g2). Sampai itu, tulis hanya lewat ETL (subsidy_rule baris 'etl') / owner.
-- Tabel anak rumus (hasil parser dependensi, test case aktivasi) ikut dikunci (T033g5): policy p_parent hanya EXISTS versi,
-- jadi tanpa REVOKE app bisa menulis dependensi/test case ke versi rumus yang dilihatnya.
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_formula_version, payroll.pyr_formula_dependency, payroll.pyr_formula_test_case,
  payroll.pyr_subsidy_rule, payroll.pyr_subsidy_override FROM payroll_app;
-- daftar departemen MB (D-133 (2), T245): app tidak menulis pyr_dept_cost_group langsung; perubahan lewat pengajuan ADD/REMOVE
-- (INSERT PENDING, policy p_ins) dan payroll.fn_dept_cost_group_decide (4-eyes + penerapan + audit di DB), pola pyr_gl_setup (T243).
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_dept_cost_group FROM payroll_app;
REVOKE UPDATE, DELETE ON payroll.pyr_dept_cost_group_change FROM payroll_app;
-- akun jurnal (D-133 (3), T243): app tidak menulis pyr_gl_setup langsung; perubahan lewat pengajuan (INSERT PENDING, policy p_ins)
-- dan payroll.fn_gl_setup_decide (4-eyes + penerapan + audit di DB). Pengajuan yang sudah dibuat tidak bisa diubah/dihapus app.
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_gl_setup FROM payroll_app;
REVOKE UPDATE, DELETE ON payroll.pyr_gl_setup_change FROM payroll_app;
-- riwayat status pajak hanya ditulis trigger SECURITY DEFINER di pyr_employee (000053, T033n) dan
-- fn_correct_employee_tax (koreksi mundur, 000054, T033n2)
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_employee_tax_hist FROM payroll_app;
-- riwayat run sync hris-emp: ditulis ETL (20261218011153, T187), app hanya membaca
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_emp_sync_run, payroll.pyr_emp_sync_item FROM payroll_app;
-- layout kolom ekspor GL: app hanya membaca; edit oleh DBA lewat SQL (20261218011152, D-98 (6))
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_gl_export_layout FROM payroll_app;
-- salinan PDF slip (retain_pdf, 20261218075315, T211 D-116 (6)): app hanya SELECT/INSERT; purge kedaluwarsa lewat fungsi
-- SECURITY DEFINER (T212), bukan UPDATE/DELETE langsung. payroll_etl tanpa hak.
REVOKE UPDATE, DELETE ON payroll.pyr_slip_pdf FROM payroll_app;
-- teks laporan BANK per divisi (20261218102041, T216 D-121): app upsert lewat RPC, tanpa DELETE (tidak ada RPC hapus)
REVOKE DELETE ON payroll.pyr_report_division FROM payroll_app;
-- peta baris 1721-A1 + flag sign-off Tax (20261219065439, T228 D-125 (3)): app hanya membaca; isi/sign-off oleh DBA lewat SQL
REVOKE INSERT, UPDATE, DELETE ON payroll.pyr_a1_line_map FROM payroll_app;
-- view THR hanya baca (000039)
REVOKE INSERT, UPDATE, DELETE ON payroll.v_pyr_thr_main, payroll.v_pyr_thr_detail FROM payroll_app;

-- golang-migrate version table (schema_migrations_payroll in staging/production, schema_migrations in dev) lands in
-- schema payroll and was swept up by the GRANT ON ALL TABLES above: app keeps SELECT only (T028n5). Absent in
-- testcontainers (migrations run as plain SQL), hence the guard.
DO $$
DECLARE t regclass;
BEGIN
  FOREACH t IN ARRAY ARRAY[to_regclass('payroll.schema_migrations_payroll'), to_regclass('payroll.schema_migrations')]
  LOOP
    IF t IS NOT NULL THEN
      EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON %s FROM payroll_app', t);
    END IF;
  END LOOP;
END $$;

-- 4. payroll_etl (D-22): staging penuh; di payroll hanya yang ditulis/dibaca ETL. Tidak bisa membaca gaji (I10).
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA payroll_stg TO payroll_etl;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA payroll, payroll_stg TO payroll_etl;
-- master & referensi (000025)
GRANT SELECT ON payroll.pyr_company, payroll.pyr_division_ref, payroll.pyr_currency TO payroll_etl;
GRANT SELECT, INSERT, UPDATE ON payroll.pyr_component, payroll.pyr_component_legacy_map,
  payroll.pyr_component_template, payroll.pyr_level_rule TO payroll_etl;
-- level template yang dikelola aplikasi: ETL hanya membaca, lalu melewati level itu (000050, T033h2)
GRANT SELECT ON payroll.pyr_component_template_owner TO payroll_etl;
GRANT SELECT, INSERT ON payroll.pyr_migration_log TO payroll_etl;
-- riwayat run sync hris-emp, append-only (20261218011153, T187)
GRANT SELECT, INSERT ON payroll.pyr_emp_sync_run, payroll.pyr_emp_sync_item TO payroll_etl;
-- daftar departemen grup biaya MB, dikelola di GoApps; sync karyawan hanya membaca (20261217100000, D-133 (2))
GRANT SELECT ON payroll.pyr_dept_cost_group TO payroll_etl;
-- perubahan akun jurnal beraudit (20261217100100, T243): seed gl-seed hanya membaca untuk menolak menimpa master yang sudah dikelola
GRANT SELECT ON payroll.pyr_gl_setup_change TO payroll_etl;
-- karyawan (000026)
GRANT SELECT, INSERT, UPDATE ON payroll.pyr_employee, payroll.pyr_employee_nik_hist,
  payroll.pyr_employee_component TO payroll_etl;
-- attachment ETL yang hilang dari spool COMPNT_EMP dihapus; policy p_etl_del hanya baris milik ETL (000055, T067a)
GRANT DELETE ON payroll.pyr_employee_component TO payroll_etl;
-- rule & input (000028, 000034, 000042, 000043). pyr_holiday per company sejak 20261218044949 (D-116 (1)): ETL tetap
-- SIU (policy p_etl_sel/ins/upd, tanpa DELETE); payroll_app DML penuh dari bagian 3 (RLS p_scope company, RPC kalender T207).
-- static_value/rule_set/rule_constant: RLS p_etl_ins/upd hanya rule set
-- legacy id 1 (000049, 000064; D-105), tanpa DELETE. pyr_rule_set: ETL hanya INSERT ... ON CONFLICT DO NOTHING
-- (etl/input.go), jadi tanpa UPDATE (D-105 (4), T178): login ETL tidak bisa mengubah status/nama rule set v1.
GRANT SELECT, INSERT ON payroll.pyr_rule_set TO payroll_etl;
REVOKE UPDATE ON payroll.pyr_rule_set FROM payroll_etl;
GRANT SELECT, INSERT, UPDATE ON payroll.pyr_static_value, payroll.pyr_rule_constant,
  payroll.pyr_attd_days, payroll.pyr_subsidi_pph, payroll.pyr_tax_adj, payroll.pyr_holiday, payroll.pyr_addition,
  payroll.pyr_abnormal_premi, payroll.pyr_batal_premi, payroll.pyr_subsidy_rule,
  payroll.pyr_gl_setup, payroll.pyr_gl_group_map, payroll.pyr_fx_rate TO payroll_etl;
-- snapshot absensi LEGACY (000029, 000030)
GRANT SELECT, INSERT, UPDATE ON payroll.pyr_att_snapshot, payroll.pyr_att_snapshot_row TO payroll_etl;
-- baris snapshot LEGACY yang hilang dari spool dihapus (periode tanpa run ENGINE, belum APPROVED/CLOSED; T033h2)
GRANT DELETE ON payroll.pyr_att_snapshot_row TO payroll_etl;
GRANT SELECT (pas_snapshot_id, pas_yymm, pas_division, pas_company_id, pas_locked) ON payroll.pyr_att_snapshot TO payroll_etl;
-- run gaji LEGACY (000029, 000031): INSERT saja di head/detail; SELECT/UPDATE per kolom tanpa nominal
GRANT INSERT ON payroll.pyr_run, payroll.pyr_period, payroll.pyr_salary_head, payroll.pyr_salary_detail TO payroll_etl;
GRANT SELECT (pr_id, pr_company_id, pr_yymm, pr_division, pr_kind, pr_status, pr_snapshot_id, pr_emp_count, pr_line_count, pr_input_hash)
  ON payroll.pyr_run TO payroll_etl;
GRANT SELECT (pp_yymm, pp_division, pp_company_id, pp_status, pp_active_run_id) ON payroll.pyr_period TO payroll_etl;
GRANT UPDATE (pp_status, pp_active_run_id, closed_by, closed_at) ON payroll.pyr_period TO payroll_etl;
-- audit hanya INSERT aksi ETL_* (000032; policy p_etl_ins)
GRANT INSERT ON payroll.pyr_audit_log TO payroll_etl;
-- THR LEGACY (000039)
GRANT SELECT, INSERT ON payroll.pyr_thr_event TO payroll_etl;
GRANT UPDATE (pte_active_run_id) ON payroll.pyr_thr_event TO payroll_etl;
GRANT INSERT ON payroll.pyr_thr_run, payroll.pyr_thr_head, payroll.pyr_thr_detail TO payroll_etl;
GRANT SELECT (ptr_id, ptr_event_id, ptr_kind, ptr_scheme_id, ptr_rule_set_id, ptr_status, ptr_input_hash, ptr_emp_count,
  ptr_warnings, ptr_started_by, ptr_started_at, ptr_finished_at) ON payroll.pyr_thr_run TO payroll_etl;
GRANT UPDATE (ptr_status, ptr_input_hash, ptr_emp_count, ptr_tot_tunjangan, ptr_tot_potongan, ptr_finished_at)
  ON payroll.pyr_thr_run TO payroll_etl;

-- 5. Fungsi milik payroll: tidak untuk PUBLIC; EXECUTE eksplisit (000007, 000016, 000021, 000024, 000035, 000036, 000039, 000053, 000054, 20261217100100, 20261217100200, 20261218011151, 20261218011154, 20261218044949, 20261218070138, 20261218084926, 20261219065438, 20270101054013).
REVOKE ALL ON FUNCTION payroll.fn_guard_closed(), payroll.fn_guard_thr_closed(),
  payroll.fn_in_scope(smallint, varchar), payroll.fn_purge_idempotency(interval),
  payroll.fn_component_in_use(bigint), payroll.fn_ytd_out_of_scope(smallint, varchar, int, int, text[], int),
  payroll.fn_employee_tax_hist(), payroll.fn_correct_employee_tax(bigint, varchar, date, varchar),
  payroll.fn_gl_final_exists(int), payroll.fn_purge_emp_sync_run(interval), payroll.fn_guard_holiday(),
  payroll.fn_update_gl_export_layout(text, text[], text[]), payroll.fn_purge_slip_pdf(smallint, timestamptz, boolean),
  payroll.fn_ytd_members(smallint, bigint[], int, boolean), payroll.fn_ytd_ids_out_of_scope(smallint, bigint[], int, int, int),
  payroll.fn_ytd_subject(smallint, bigint[], int, boolean), payroll.fn_ytd_conflicts(smallint, bigint[], int),
  payroll.fn_gl_setup_decide(bigint, boolean, varchar), payroll.fn_dept_cost_group_decide(bigint, boolean, varchar)
  FROM PUBLIC, payroll_app, payroll_etl, payroll_ro;
GRANT EXECUTE ON FUNCTION payroll.fn_in_scope(smallint, varchar) TO payroll_app, payroll_ro;
GRANT EXECUTE ON FUNCTION payroll.fn_ytd_out_of_scope(smallint, varchar, int, int, text[], int) TO payroll_app, payroll_ro;
-- kunci YTD bersama (20261219065438, T228 D-125 (2)): run (ytdSQL, juga cmd/recon sebagai payroll_ro) dan report A1
GRANT EXECUTE ON FUNCTION payroll.fn_ytd_members(smallint, bigint[], int, boolean) TO payroll_app, payroll_ro;
GRANT EXECUTE ON FUNCTION payroll.fn_ytd_ids_out_of_scope(smallint, bigint[], int, int, int) TO payroll_app, payroll_ro;
-- pemecahan subjek konflik identitas (20270101054013, T248a D-134 (5)): run, report A1, laporan PPh tahunan
GRANT EXECUTE ON FUNCTION payroll.fn_ytd_subject(smallint, bigint[], int, boolean) TO payroll_app, payroll_ro;
GRANT EXECUTE ON FUNCTION payroll.fn_ytd_conflicts(smallint, bigint[], int) TO payroll_app, payroll_ro;
GRANT EXECUTE ON FUNCTION payroll.fn_purge_idempotency(interval) TO payroll_app;
GRANT EXECUTE ON FUNCTION payroll.fn_component_in_use(bigint) TO payroll_app;
GRANT EXECUTE ON FUNCTION payroll.fn_correct_employee_tax(bigint, varchar, date, varchar) TO payroll_app;
GRANT EXECUTE ON FUNCTION payroll.fn_gl_final_exists(int) TO payroll_app;
-- edit layout ekspor GL: satu-satunya jalur tulis payroll_app ke pyr_gl_export_layout (tabel tetap tanpa IUD; 20261218070138, T209)
GRANT EXECUTE ON FUNCTION payroll.fn_update_gl_export_layout(text, text[], text[]) TO payroll_app;
-- retensi riwayat sync hris-emp: hanya job/CLI ETL (tanpa DELETE di tabelnya; 20261218011154, T191)
GRANT EXECUTE ON FUNCTION payroll.fn_purge_emp_sync_run(interval) TO payroll_etl;
-- purge salinan PDF slip kedaluwarsa: hanya job/CLI ETL (tanpa DELETE di tabelnya; 20261218084926, T212)
GRANT EXECUTE ON FUNCTION payroll.fn_purge_slip_pdf(smallint, timestamptz, boolean) TO payroll_etl;
GRANT EXECUTE ON FUNCTION payroll.fn_gl_setup_decide(bigint, boolean, varchar) TO payroll_app;
GRANT EXECUTE ON FUNCTION payroll.fn_dept_cost_group_decide(bigint, boolean, varchar) TO payroll_app;

COMMIT;
