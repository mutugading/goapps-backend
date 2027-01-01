-- [T245a] Sisa review T245: (b) satu pengajuan PENDING per (company, division, upper(btrim(dept))) dijaga DB (bukan hanya cek di
-- Propose: dua Propose bersamaan tidak boleh lolos dua-duanya); (a) catatan keputusan > 500 karakter ditolak 22023 (bukan 22001
-- mentah dari kolom varchar(500)); (d) kunci audit 'grup' diganti 'grup_biaya' (hanya payload REMOVE di fungsi ini yang memakainya).
-- CREATE OR REPLACE mempertahankan ACL (EXECUTE payroll_app dari deploy/grants.sql). Catatan: kalau ada dua PENDING ganda untuk
-- kunci yang sama (tidak mungkin lewat Propose sejak T245), putuskan salah satunya sebelum migrasi ini.
CREATE UNIQUE INDEX IF NOT EXISTS ux_pdc_one_pending ON payroll.pyr_dept_cost_group_change
  (pdc_company_id, pdc_division, upper(btrim(pdc_dept_code))) WHERE pdc_status = 'PENDING';

-- Keputusan atas pengajuan. Aktor = app.user_id sesi (ScopedTx), bukan parameter. Kode kesalahan: P0002 tidak ada/di luar scope,
-- 42501 melanggar 4-eyes, P0001 aturan bisnis/konflik, 22023 input ditolak.
CREATE OR REPLACE FUNCTION payroll.fn_dept_cost_group_decide(p_id bigint, p_approve boolean, p_note varchar) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = payroll, pg_catalog AS $$
DECLARE
  v_raw text := NULLIF(btrim(current_setting('app.user_id', true)), '');
  v_actor text := lower(NULLIF(btrim(current_setting('app.user_id', true)), ''));
  c payroll.pyr_dept_cost_group_change%ROWTYPE;
  v_key text; v_dept text; v_row payroll.pyr_dept_cost_group%ROWTYPE; v_found boolean;
BEGIN
  IF v_actor IS NULL THEN
    RAISE EXCEPTION 'dept cost group: app.user_id wajib' USING ERRCODE = '22023';
  END IF;
  IF length(btrim(coalesce(p_note, ''))) > 500 THEN
    RAISE EXCEPTION 'dept cost group: catatan maksimal 500 karakter' USING ERRCODE = '22023';
  END IF;
  SELECT * INTO c FROM payroll.pyr_dept_cost_group_change WHERE pdc_id = p_id FOR UPDATE;
  IF NOT FOUND OR NOT payroll.fn_in_scope(c.pdc_company_id, c.pdc_division) THEN
    RAISE EXCEPTION 'dept cost group: pengajuan % tidak ada atau di luar scope', p_id USING ERRCODE = 'P0002';
  END IF;
  IF c.pdc_status <> 'PENDING' THEN
    RAISE EXCEPTION 'dept cost group: pengajuan % sudah %', p_id, c.pdc_status USING ERRCODE = 'P0001';
  END IF;
  v_dept := upper(btrim(c.pdc_dept_code));
  v_key := c.pdc_division || '/' || v_dept;

  IF NOT p_approve THEN
    IF p_note IS NULL OR btrim(p_note) = '' THEN
      RAISE EXCEPTION 'dept cost group: catatan penolakan wajib' USING ERRCODE = '22023';
    END IF;
    UPDATE payroll.pyr_dept_cost_group_change SET pdc_status = 'REJECTED', pdc_decided_by = v_raw, pdc_decided_at = now(),
      pdc_decision_note = btrim(p_note) WHERE pdc_id = p_id;
    INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_division, pal_after)
    VALUES (v_raw, 'DEPT_COST_GROUP_REJECT', 'dept_cost_group', v_key, c.pdc_company_id, c.pdc_division,
      jsonb_build_object('change_id', p_id, 'aksi', c.pdc_action, 'pengaju', c.pdc_requested_by, 'pemutus', v_raw, 'catatan', btrim(p_note)));
    RETURN;
  END IF;

  IF v_actor = lower(btrim(c.pdc_requested_by)) THEN
    RAISE EXCEPTION '4-eyes: pengaju tidak boleh menyetujui pengajuannya sendiri' USING ERRCODE = '42501';
  END IF;
  -- Satu penerapan per kunci pada satu waktu (dua approve ADD bersamaan tidak boleh lolos dua-duanya).
  PERFORM pg_advisory_xact_lock(hashtext('dept_cost_group'), hashtext(v_key || '/' || c.pdc_company_id));
  SELECT * INTO v_row FROM payroll.pyr_dept_cost_group
   WHERE pdcg_company_id = c.pdc_company_id AND pdcg_division = c.pdc_division AND upper(btrim(pdcg_dept_code)) = v_dept
   ORDER BY pdcg_dept_code LIMIT 1 FOR UPDATE;
  v_found := FOUND;

  IF c.pdc_action = 'ADD' THEN
    IF v_found THEN
      RAISE EXCEPTION 'dept cost group: departemen % sudah ada di daftar MB', v_dept USING ERRCODE = 'P0001';
    END IF;
    INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code, pdcg_cost_group, created_by)
    VALUES (c.pdc_company_id, c.pdc_division, v_dept, 'MB', c.pdc_requested_by);
  ELSE
    IF NOT v_found THEN
      RAISE EXCEPTION 'dept cost group: departemen % tidak ada di daftar MB', v_dept USING ERRCODE = 'P0001';
    END IF;
    DELETE FROM payroll.pyr_dept_cost_group
     WHERE pdcg_company_id = v_row.pdcg_company_id AND pdcg_division = v_row.pdcg_division AND pdcg_dept_code = v_row.pdcg_dept_code;
  END IF;

  UPDATE payroll.pyr_dept_cost_group_change SET pdc_status = 'APPLIED', pdc_decided_by = v_raw, pdc_decided_at = now(),
    pdc_decision_note = NULLIF(btrim(coalesce(p_note, '')), '') WHERE pdc_id = p_id;
  INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_division, pal_before, pal_after)
  VALUES (v_raw, 'DEPT_COST_GROUP_APPLY', 'dept_cost_group', v_key, c.pdc_company_id, c.pdc_division,
    CASE WHEN c.pdc_action = 'REMOVE' THEN jsonb_build_object('grup_biaya', v_row.pdcg_cost_group, 'dibuat_oleh', v_row.created_by) END,
    jsonb_build_object('change_id', p_id, 'aksi', c.pdc_action, 'alasan', c.pdc_reason, 'pengaju', c.pdc_requested_by, 'pemutus', v_raw,
                       'catatan', NULLIF(btrim(coalesce(p_note, '')), '')));
END $$;
