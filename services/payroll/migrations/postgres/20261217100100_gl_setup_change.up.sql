-- [T243] D-133 (3): akun jurnal (pyr_gl_setup) dikelola di GoApps sesudah seed sekali dari dump 2026-12-22.
-- Perubahan lewat pengajuan (UPSERT/DISABLE) yang harus disetujui orang lain (4-eyes), keduanya diaudit (GL_SETUP_*).
-- Penerapan membuat VERSI baru (pgs_valid_from = periode efektif) dan menutup versi lama (pgs_valid_to), sehingga jurnal
-- periode yang sudah lewat tidak berubah. Periode efektif harus sesudah periode APPROVED/CLOSED terakhir divisi itu.
-- Penegakan di DB (review T243): payroll_app hanya boleh INSERT pengajuan PENDING atas nama dirinya (policy p_ins) dan
-- memutuskan lewat payroll.fn_gl_setup_decide (SECURITY DEFINER): 4-eyes, periode final, penerapan versi, dan audit
-- ditulis fungsi itu sendiri; DML langsung ke pyr_gl_setup dan UPDATE/DELETE pyr_gl_setup_change dicabut (deploy/grants.sql).
CREATE TABLE IF NOT EXISTS payroll.pyr_gl_setup_change (
  pgc_id               bigserial PRIMARY KEY,
  pgc_company_id       smallint     NOT NULL REFERENCES payroll.pyr_company,
  pgc_division         varchar(30)  NOT NULL,
  pgc_action           varchar(10)  NOT NULL CHECK (pgc_action IN ('UPSERT', 'DISABLE')),
  pgc_journal_type     varchar(5)   NOT NULL CHECK (pgc_journal_type IN ('GAJI', 'THR', 'BONUS')),
  pgc_gl_group         varchar(50)  NOT NULL,
  pgc_cost_group       varchar(15),
  pgc_component_sysid  bigint       REFERENCES payroll.pyr_component,
  pgc_line_kind        varchar(20)  NOT NULL CHECK (pgc_line_kind IN ('COMPONENT', 'PAYABLE')),
  pgc_account_main     varchar(20),
  pgc_account_sub      varchar(20),
  pgc_sub_from_employee boolean     NOT NULL DEFAULT false,
  pgc_drcr             char(1)      CHECK (pgc_drcr IN ('D', 'C')),
  pgc_description      varchar(200),
  pgc_effective_yymm   payroll.yymm NOT NULL,
  pgc_reason           varchar(500) NOT NULL,
  pgc_status           varchar(10)  NOT NULL DEFAULT 'PENDING' CHECK (pgc_status IN ('PENDING', 'APPLIED', 'REJECTED')),
  pgc_requested_by     varchar(64)  NOT NULL,
  pgc_requested_at     timestamptz  NOT NULL DEFAULT now(),
  pgc_decided_by       varchar(64),
  pgc_decided_at       timestamptz,
  pgc_decision_note    varchar(500),
  FOREIGN KEY (pgc_company_id, pgc_division) REFERENCES payroll.pyr_division_ref,
  CONSTRAINT chk_pgc_reason CHECK (length(btrim(pgc_reason)) > 0),
  CONSTRAINT chk_pgc_upsert CHECK (pgc_action <> 'UPSERT'
    OR (length(btrim(coalesce(pgc_account_main, ''))) > 0 AND pgc_drcr IS NOT NULL)),
  CONSTRAINT chk_pgc_component CHECK ((pgc_line_kind = 'COMPONENT') = (pgc_component_sysid IS NOT NULL)),
  CONSTRAINT chk_pgc_decided CHECK ((pgc_status = 'PENDING') = (pgc_decided_by IS NULL)),
  -- 4-eyes (K8): pengaju tidak boleh menyetujui pengajuannya sendiri (menarik kembali = REJECTED, boleh).
  CONSTRAINT chk_pgc_four_eyes CHECK (pgc_status <> 'APPLIED' OR lower(btrim(pgc_decided_by)) <> lower(btrim(pgc_requested_by)))
);
CREATE INDEX IF NOT EXISTS ix_pgc_status ON payroll.pyr_gl_setup_change (pgc_company_id, pgc_division, pgc_status);

ALTER TABLE payroll.pyr_gl_setup_change ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_gl_setup_change;
DROP POLICY IF EXISTS p_sel ON payroll.pyr_gl_setup_change;
CREATE POLICY p_sel ON payroll.pyr_gl_setup_change FOR SELECT TO payroll_app USING (payroll.fn_in_scope(pgc_company_id, pgc_division));
DROP POLICY IF EXISTS p_ins ON payroll.pyr_gl_setup_change;
CREATE POLICY p_ins ON payroll.pyr_gl_setup_change FOR INSERT TO payroll_app
  WITH CHECK (payroll.fn_in_scope(pgc_company_id, pgc_division) AND pgc_status = 'PENDING' AND pgc_decided_by IS NULL
              AND lower(btrim(pgc_requested_by)) = lower(btrim(current_setting('app.user_id', true))));
DROP POLICY IF EXISTS p_ro ON payroll.pyr_gl_setup_change;
CREATE POLICY p_ro ON payroll.pyr_gl_setup_change FOR SELECT TO payroll_ro USING (true);
-- Seed ETL (sync gl-seed) menolak jalan bila sudah ada perubahan APPLIED (master sudah dikelola di GoApps): hanya baca.
DROP POLICY IF EXISTS p_etl_sel ON payroll.pyr_gl_setup_change;
CREATE POLICY p_etl_sel ON payroll.pyr_gl_setup_change FOR SELECT TO payroll_etl USING (true);

-- Keputusan atas pengajuan. Aktor = app.user_id sesi (ScopedTx), bukan parameter. Kode kesalahan: P0002 tidak ada/di luar scope,
-- 42501 melanggar 4-eyes, P0001 aturan bisnis/konflik, 22023 input ditolak.
CREATE OR REPLACE FUNCTION payroll.fn_gl_setup_decide(p_id bigint, p_approve boolean, p_note varchar) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE
  v_raw text := NULLIF(btrim(current_setting('app.user_id', true)), '');
  v_actor text := lower(NULLIF(btrim(current_setting('app.user_id', true)), ''));
  c payroll.pyr_gl_setup_change%ROWTYPE;
  cur payroll.pyr_gl_setup%ROWTYPE;
  v_code text; v_last int; v_prev int; v_found boolean; v_key text; v_before jsonb; v_after jsonb;
BEGIN
  IF v_actor IS NULL THEN
    RAISE EXCEPTION 'gl setup: app.user_id wajib' USING ERRCODE = '22023';
  END IF;
  SELECT * INTO c FROM payroll.pyr_gl_setup_change WHERE pgc_id = p_id FOR UPDATE;
  IF NOT FOUND OR NOT payroll.fn_in_scope(c.pgc_company_id, c.pgc_division) THEN
    RAISE EXCEPTION 'gl setup: pengajuan % tidak ada atau di luar scope', p_id USING ERRCODE = 'P0002';
  END IF;
  IF c.pgc_status <> 'PENDING' THEN
    RAISE EXCEPTION 'gl setup: pengajuan % sudah %', p_id, c.pgc_status USING ERRCODE = 'P0001';
  END IF;
  SELECT pc_code INTO v_code FROM payroll.pyr_component WHERE pc_sysid = c.pgc_component_sysid;
  v_key := c.pgc_division || '/' || c.pgc_journal_type || '/' || c.pgc_gl_group || '/cost="' || coalesce(c.pgc_cost_group, '')
           || '"/' || c.pgc_line_kind || '/' || coalesce(v_code, '');

  IF NOT p_approve THEN
    IF p_note IS NULL OR btrim(p_note) = '' THEN
      RAISE EXCEPTION 'gl setup: catatan penolakan wajib' USING ERRCODE = '22023';
    END IF;
    UPDATE payroll.pyr_gl_setup_change SET pgc_status = 'REJECTED', pgc_decided_by = v_raw, pgc_decided_at = now(),
      pgc_decision_note = btrim(p_note) WHERE pgc_id = p_id;
    INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_division, pal_after)
    VALUES (v_raw, 'GL_SETUP_REJECT', 'gl_setup', v_key, c.pgc_company_id, c.pgc_division,
      jsonb_build_object('change_id', p_id, 'aksi', c.pgc_action, 'efektif', c.pgc_effective_yymm, 'pengaju', c.pgc_requested_by,
                         'pemutus', v_raw, 'catatan', btrim(p_note)));
    RETURN;
  END IF;

  IF v_actor = lower(btrim(c.pgc_requested_by)) THEN
    RAISE EXCEPTION '4-eyes: pengaju tidak boleh menyetujui pengajuannya sendiri' USING ERRCODE = '42501';
  END IF;
  -- Satu penerapan per kunci pada satu waktu (tanpa ini dua approve bersamaan bisa membuka dua versi), dan periode divisi
  -- dikunci supaya approve/close yang berjalan bersamaan menunggu transaksi ini (pola fn_correct_employee_tax).
  PERFORM pg_advisory_xact_lock(hashtext('gl_setup'), hashtext(v_key || '/' || c.pgc_company_id));
  PERFORM 1 FROM payroll.pyr_period WHERE pp_company_id = c.pgc_company_id AND pp_division = c.pgc_division FOR SHARE;
  SELECT max(pp_yymm) INTO v_last FROM payroll.pyr_period
   WHERE pp_company_id = c.pgc_company_id AND pp_division = c.pgc_division AND pp_status IN ('APPROVED', 'CLOSED');
  IF v_last IS NOT NULL AND c.pgc_effective_yymm <= v_last THEN
    RAISE EXCEPTION 'gl setup: periode efektif % harus sesudah periode APPROVED/CLOSED terakhir %', c.pgc_effective_yymm, v_last
      USING ERRCODE = 'P0001';
  END IF;
  IF EXISTS (SELECT 1 FROM payroll.pyr_gl_setup s
             WHERE s.pgs_company_id = c.pgc_company_id AND s.pgs_division = c.pgc_division AND s.pgs_journal_type = c.pgc_journal_type
               AND s.pgs_gl_group = c.pgc_gl_group AND coalesce(s.pgs_cost_group, '') = coalesce(c.pgc_cost_group, '')
               AND coalesce(s.pgs_component_sysid, 0) = coalesce(c.pgc_component_sysid, 0) AND s.pgs_line_kind = c.pgc_line_kind
               AND s.pgs_valid_from > c.pgc_effective_yymm) THEN
    RAISE EXCEPTION 'gl setup: sudah ada versi baris ini dengan berlaku-dari lebih baru dari %', c.pgc_effective_yymm USING ERRCODE = 'P0001';
  END IF;
  SELECT * INTO cur FROM payroll.pyr_gl_setup s
   WHERE s.pgs_company_id = c.pgc_company_id AND s.pgs_division = c.pgc_division AND s.pgs_journal_type = c.pgc_journal_type
     AND s.pgs_gl_group = c.pgc_gl_group AND coalesce(s.pgs_cost_group, '') = coalesce(c.pgc_cost_group, '')
     AND coalesce(s.pgs_component_sysid, 0) = coalesce(c.pgc_component_sysid, 0) AND s.pgs_line_kind = c.pgc_line_kind
     AND s.pgs_valid_from <= c.pgc_effective_yymm AND (s.pgs_valid_to IS NULL OR s.pgs_valid_to >= c.pgc_effective_yymm)
   ORDER BY s.pgs_valid_from DESC LIMIT 1 FOR UPDATE;
  v_found := FOUND;
  v_prev := CASE WHEN c.pgc_effective_yymm % 100 = 1 THEN c.pgc_effective_yymm - 100 + 11 ELSE c.pgc_effective_yymm - 1 END;
  IF v_found THEN
    v_before := jsonb_build_object('id', cur.pgs_id, 'berlaku_dari', cur.pgs_valid_from, 'akun_main', cur.pgs_account_main,
      'akun_sub', cur.pgs_account_sub, 'drcr', cur.pgs_drcr, 'deskripsi', cur.pgs_description, 'sub_dari_karyawan', cur.pgs_sub_from_employee);
  END IF;

  IF c.pgc_action = 'DISABLE' THEN
    IF NOT v_found OR cur.pgs_valid_from >= c.pgc_effective_yymm THEN
      RAISE EXCEPTION 'gl setup: tidak ada versi aktif yang bisa ditutup mulai %', c.pgc_effective_yymm USING ERRCODE = 'P0001';
    END IF;
    UPDATE payroll.pyr_gl_setup SET pgs_valid_to = v_prev WHERE pgs_id = cur.pgs_id;
    v_after := jsonb_build_object('ditutup_sampai', v_prev);
  ELSIF v_found AND cur.pgs_valid_from = c.pgc_effective_yymm THEN
    UPDATE payroll.pyr_gl_setup SET pgs_account_main = c.pgc_account_main, pgs_account_sub = c.pgc_account_sub, pgs_drcr = c.pgc_drcr,
      pgs_description = c.pgc_description, pgs_sub_from_employee = c.pgc_sub_from_employee WHERE pgs_id = cur.pgs_id;
  ELSE
    IF v_found THEN
      UPDATE payroll.pyr_gl_setup SET pgs_valid_to = v_prev WHERE pgs_id = cur.pgs_id;
    END IF;
    INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_cost_group, pgs_component_sysid,
      pgs_line_kind, pgs_account_main, pgs_account_sub, pgs_sub_from_employee, pgs_drcr, pgs_description, pgs_valid_from)
    VALUES (c.pgc_company_id, c.pgc_division, c.pgc_journal_type, c.pgc_gl_group, c.pgc_cost_group, c.pgc_component_sysid,
      c.pgc_line_kind, c.pgc_account_main, c.pgc_account_sub, c.pgc_sub_from_employee, c.pgc_drcr, c.pgc_description, c.pgc_effective_yymm);
  END IF;
  IF c.pgc_action = 'UPSERT' THEN
    v_after := jsonb_build_object('berlaku_dari', c.pgc_effective_yymm, 'akun_main', c.pgc_account_main, 'akun_sub', c.pgc_account_sub,
      'drcr', c.pgc_drcr, 'deskripsi', c.pgc_description, 'sub_dari_karyawan', c.pgc_sub_from_employee);
  END IF;

  UPDATE payroll.pyr_gl_setup_change SET pgc_status = 'APPLIED', pgc_decided_by = v_raw, pgc_decided_at = now(),
    pgc_decision_note = NULLIF(btrim(coalesce(p_note, '')), '') WHERE pgc_id = p_id;
  INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_division, pal_before, pal_after)
  VALUES (v_raw, 'GL_SETUP_APPLY', 'gl_setup', v_key, c.pgc_company_id, c.pgc_division, v_before,
    jsonb_build_object('change_id', p_id, 'aksi', c.pgc_action, 'efektif', c.pgc_effective_yymm, 'pengaju', c.pgc_requested_by,
                       'pemutus', v_raw, 'catatan', NULLIF(btrim(coalesce(p_note, '')), ''), 'hasil', v_after));
END $$;
