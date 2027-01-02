package etl

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

func glAdminCtx(t *testing.T, user string) context.Context {
	t.Helper()
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	return scope.WithIdentity(context.Background(), scope.Identity{UserID: user, Scopes: []scope.Scope{sc}})
}

// glGroupMap registers gl_group in pyr_gl_group_map of SOLO for the test (Propose UPSERT refuses unmapped groups, T247).
func glGroupMap(t *testing.T, group string) {
	t.Helper()
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group)
	  VALUES (1,'SOLO','LVL-'||$1,$1) ON CONFLICT DO NOTHING`, group); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ownDB.Exec(`DELETE FROM payroll.pyr_gl_group_map WHERE pggm_gl_group = $1`, group) //nolint:errcheck // test
	})
}

func wantCode(t *testing.T, err error, code apperr.Code) {
	t.Helper()
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != code {
		t.Fatalf("err = %v, mau kode %s", err, code)
	}
}

// T243 (D-133 (3)): master akun jurnal di GoApps: ajukan -> setujui orang lain -> versi baru; audit; 4-eyes; periode final.
func TestGlSetupAdmin(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := glsetup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	const code = "TGL243"
	glGroupMap(t, "GLADMIN")
	t.Cleanup(func() { // jangan tinggalkan APPLIED: gl-seed di tes lain akan menolak
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'GLADMIN'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLADMIN/%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'GLADMIN'`,
			`DELETE FROM payroll.pyr_component WHERE pc_code = '` + code + `'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	for _, q := range []string{
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from) VALUES (1,'` + code + `','Tunjangan','Uji GL admin',201712)`,
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_cost_group, pgs_component_sysid, pgs_line_kind,
		   pgs_account_main, pgs_account_sub, pgs_drcr, pgs_valid_from, pgs_legacy_row)
		 SELECT 1,'SOLO','GAJI','GLADMIN','MGT',pc_sysid,'COMPONENT','405300','405301','D',201712,'{}'::jsonb FROM payroll.pyr_component WHERE pc_code='` + code + `'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	key := glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "GLADMIN", CostGroup: "MGT", ComponentCode: code, Kind: "COMPONENT"}
	prop := func(eff int, main string) glsetup.Proposal {
		return glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Key: key, Effective: eff, Reason: "uji",
			Account: glsetup.Account{Main: main, Sub: "1", DrCr: "C"}}
	}
	alice, bob := glAdminCtx(t, "alice"), glAdminCtx(t, "bob")

	// validasi + periode final
	bad := prop(209001, "")
	if _, err := svc.Propose(alice, bad); err == nil {
		t.Error("akun kosong harus ditolak")
	}
	if _, err := svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActDisable, Key: key, Effective: 209001}); err == nil {
		t.Error("alasan kosong harus ditolak")
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
	  VALUES (1,209003,'SOLO','2090-02-26','2090-03-25','CLOSED') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ownDB.Exec(`DELETE FROM payroll.pyr_period WHERE pp_yymm = 209003 AND pp_division = 'SOLO'`)
	}) //nolint:errcheck // test
	_, err = svc.Propose(alice, prop(209003, "500000"))
	wantCode(t, err, apperr.CodeBusinessRule) // periode efektif tidak sesudah periode CLOSED

	// ajukan: baris setup belum berubah
	id, err := svc.Propose(alice, prop(209004, "500000"))
	if err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, `SELECT count(*)||'/'||max(pgs_account_main) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLADMIN'`); got != "1/405300" {
		t.Fatalf("sebelum approve = %s, mau 1/405300", got)
	}
	// 4-eyes: pengaju tidak boleh menyetujui; DB juga menolak
	wantCode(t, svc.Approve(alice, 1, "SOLO", id, ""), apperr.CodePermissionDenied)
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_gl_setup_change SET pgc_status='APPLIED', pgc_decided_by=pgc_requested_by WHERE pgc_id=$1`, id); err == nil {
		t.Error("CHECK 4-eyes di DB harus menolak pemutus = pengaju")
	}
	if err := svc.Approve(bob, 1, "SOLO", id, "ok"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.Approve(bob, 1, "SOLO", id, ""), apperr.CodeConflict) // sudah APPLIED

	// versi lama ditutup, versi baru terbuka; jurnal sebelum efektif memakai akun lama
	if got := scalar(t, `SELECT string_agg(pgs_account_main||':'||pgs_valid_from||'-'||coalesce(pgs_valid_to::text,''), ',' ORDER BY pgs_valid_from)
	  FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLADMIN'`); got != "405300:201712-209003,500000:209004-" {
		t.Fatalf("versi = %s", got)
	}
	// audit: propose + apply, tanpa PII; actor = identitas
	if got := scalar(t, `SELECT string_agg(pal_action||'='||pal_actor, ',' ORDER BY pal_id) FROM payroll.pyr_audit_log WHERE pal_action LIKE 'GL\_SETUP\_%' AND pal_entity_key LIKE '%/GLADMIN/%'`); got != "GL_SETUP_PROPOSE=alice,GL_SETUP_APPLY=bob" {
		t.Fatalf("audit = %s", got)
	}

	// isi audit: akun lama dan baru terbaca (bukan "***"), pemutus tercatat
	if got := scalar(t, `SELECT (pal_before->>'akun_main')||'>'||(pal_after->'hasil'->>'akun_main')||'@'||(pal_after->>'efektif')||'/'||(pal_after->>'pemutus')
	  FROM payroll.pyr_audit_log WHERE pal_action='GL_SETUP_APPLY' AND pal_entity_key LIKE '%/GLADMIN/%' ORDER BY pal_id LIMIT 1`); got != "405300>500000@209004/bob" {
		t.Fatalf("isi audit = %q", got)
	}

	// disable: pengajuan, reject (butuh catatan), ajukan lagi, approve -> versi ditutup
	did, err := svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActDisable, Key: key, Effective: 209006, Reason: "komponen dihentikan"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Reject(bob, 1, "SOLO", did, ""); err == nil {
		t.Error("reject tanpa catatan harus ditolak")
	}
	if err := svc.Reject(alice, 1, "SOLO", did, "salah ajukan"); err != nil { // pengaju boleh menarik kembali
		t.Fatal(err)
	}
	did, err = svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActDisable, Key: key, Effective: 209006, Reason: "komponen dihentikan"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(bob, 1, "SOLO", did, ""); err != nil {
		t.Fatal(err)
	}
	lines, err := svc.List(bob, glsetup.Filter{CompanyID: 1, Division: "SOLO", Group: "GLADMIN", AtYYMM: 209007})
	if err != nil || len(lines) != 0 {
		t.Fatalf("setelah disable, aktif di 209007 = %d baris, err %v", len(lines), err)
	}
	lines, err = svc.List(bob, glsetup.Filter{CompanyID: 1, Division: "SOLO", Group: "GLADMIN", AtYYMM: 209005})
	if err != nil || len(lines) != 1 || lines[0].Account.Main != "500000" {
		t.Fatalf("aktif di 209005 = %+v, err %v", lines, err)
	}
	// disable baris yang tidak ada / divisi di luar scope
	if _, err := svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActDisable, Key: key, Effective: 209008, Reason: "x"}); err == nil {
		t.Error("disable baris yang sudah ditutup harus ditolak")
	}
	k2 := key
	k2.Division = "JAKARTA"
	_, err = svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActDisable, Key: k2, Effective: 209008, Reason: "x"})
	wantCode(t, err, apperr.CodeDivisionForbidden)
}

// T243: setelah satu perubahan APPLIED, seed dari dump ditolak (akan menimpa akun yang diubah di GoApps).
func TestGlSetupSeedRefusedWhenManaged(t *testing.T) {
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_setup_change (pgc_company_id, pgc_division, pgc_action, pgc_journal_type, pgc_gl_group,
	  pgc_line_kind, pgc_account_main, pgc_drcr, pgc_effective_yymm, pgc_reason, pgc_status, pgc_requested_by, pgc_decided_by)
	  VALUES (1,'SOLO','UPSERT','GAJI','GLADMIN','PAYABLE','1','C',209001,'uji','APPLIED','a','b')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ownDB.Exec(`DELETE FROM payroll.pyr_gl_setup_change`) }) //nolint:errcheck // test
	dir := writePSV(t, "MGT_PAYROLL_SETUP", glHdr)
	_, err := etl.RunGlSetup(context.Background(), etlDB, dir, etl.GlSetupOptions{CompanyID: 1})
	if !errors.Is(err, etl.ErrGlSetupManaged) || !strings.Contains(err.Error(), "1 perubahan") {
		t.Fatalf("err = %v, mau ErrGlSetupManaged", err)
	}
}

func appExec(t *testing.T, q string, args ...any) error {
	t.Helper()
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	_, err = raw.Exec(q, args...)
	return err
}

// T243 review: payroll_app tidak boleh menulis master/pengajuan di luar jalur 4-eyes.
func TestGlSetupAdminDirectWritesDenied(t *testing.T) {
	for name, q := range map[string]string{
		"insert gl_setup":      `INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind, pgs_account_main, pgs_drcr, pgs_valid_from) VALUES (1,'SOLO','GAJI','X','PAYABLE','1','C',209001)`,
		"update gl_setup":      `UPDATE payroll.pyr_gl_setup SET pgs_account_main = '1'`,
		"delete gl_setup":      `DELETE FROM payroll.pyr_gl_setup`,
		"update change":        `UPDATE payroll.pyr_gl_setup_change SET pgc_status = 'APPLIED'`,
		"delete change":        `DELETE FROM payroll.pyr_gl_setup_change`,
		"fn tanpa app.user_id": `SELECT payroll.fn_gl_setup_decide(1, true, '')`,
	} {
		if err := appExec(t, q); err == nil {
			t.Errorf("%s: payroll_app harus ditolak", name)
		}
	}
}

// T243 review: 4-eyes tidak boleh lolos dengan huruf besar/kecil atau spasi lain pada aktor; Januari menyeberang tahun;
// update in-place; PAYABLE tanpa cost group; pengajuan atas nama orang lain ditolak policy.
func TestGlSetupAdminEdgeCases(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := glsetup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'GLEDGE'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLEDGE/%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'GLEDGE'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	glGroupMap(t, "GLEDGE")
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind,
	  pgs_account_main, pgs_drcr, pgs_valid_from, pgs_legacy_row) VALUES (1,'SOLO','GAJI','GLEDGE','PAYABLE','205000','C',201712,'{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	key := glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "GLEDGE", Kind: "PAYABLE"}
	p := func(eff int, main string) glsetup.Proposal {
		return glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Key: key, Effective: eff, Reason: "uji", Account: glsetup.Account{Main: main, DrCr: "C"}}
	}
	alice := glAdminCtx(t, "alice")
	id, err := svc.Propose(alice, p(209101, "205111")) // Januari: versi lama harus ditutup 209012
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"Alice", " alice ", "ALICE"} {
		wantCode(t, svc.Approve(glAdminCtx(t, who), 1, "SOLO", id, ""), apperr.CodePermissionDenied)
	}
	if err := svc.Approve(glAdminCtx(t, "bob"), 1, "SOLO", id, ""); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, `SELECT string_agg(pgs_account_main||':'||pgs_valid_from||'-'||coalesce(pgs_valid_to::text,''), ',' ORDER BY pgs_valid_from) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLEDGE'`); got != "205000:201712-209012,205111:209101-" {
		t.Fatalf("versi = %s", got)
	}
	// update in-place: berlaku-dari sama dengan efektif
	id, err = svc.Propose(alice, p(209101, "205222"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(glAdminCtx(t, "bob"), 1, "SOLO", id, ""); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, `SELECT count(*)||'/'||max(pgs_account_main) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLEDGE' AND pgs_valid_from=209101`); got != "1/205222" {
		t.Fatalf("update in-place = %s", got)
	}
	// efektif sebelum versi terbaru: ditolak sebagai konflik
	_, err = svc.Propose(alice, p(209005, "1"))
	wantCode(t, err, apperr.CodeConflict)
	// PAYABLE tidak boleh ber-cost group
	bad := p(209201, "1")
	bad.Key.CostGroup = "MGT"
	if _, err := svc.Propose(alice, bad); err == nil {
		t.Error("PAYABLE dengan cost group harus ditolak")
	}
	// pengajuan atas nama orang lain ditolak policy p_ins
	if err := appExec(t, `SELECT set_config('app.user_id','mallory',false)`); err != nil { // sesi lain, tidak berpengaruh ke bawah
		t.Fatal(err)
	}
	if err := appExec(t, `INSERT INTO payroll.pyr_gl_setup_change (pgc_company_id, pgc_division, pgc_action, pgc_journal_type, pgc_gl_group, pgc_line_kind,
	  pgc_account_main, pgc_drcr, pgc_effective_yymm, pgc_reason, pgc_requested_by) VALUES (1,'SOLO','UPSERT','GAJI','GLEDGE','PAYABLE','1','C',209301,'x','alice')`); err == nil {
		t.Error("INSERT pengajuan tanpa app.user_id yang cocok harus ditolak policy")
	}
}
