package e2e

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
	"google.golang.org/grpc/peer"
)

// T132 (D-98 (1)(3)) + T256 (D-133 (3)): CreateGLSetup / UpdateGLSetup / CloseGLSetup against PG18 as payroll_app. payroll_app
// has no DML on pyr_gl_setup (T243), so the three RPCs propose a PENDING pyr_gl_setup_change and another user applies it
// through fn_gl_setup_decide (4-eyes). Own gl_group 'ZWR*' so the other GL tests keep their data.
//
// Periods: glSetupFinalYYMM is APPROVED with a FINAL GAJI export (an effective period must come after it). glSetupOpenFinal
// is an OPEN period that already has a FINAL BONUS export (the D-98 FINAL guard on its own, independent of the period rule);
// glSetupLateFinal gets a FINAL THR export only after a change was proposed (the guard runs again on approval).
const (
	glSetupFinalYYMM = 208001
	glSetupOpenFinal = 208501
	glSetupLateFinal = 208701
)

func TestGLSetupWriteAPI(t *testing.T) {
	seedReportRun(t, glSetupFinalYYMM, "APPROVED")
	seedReportRun(t, glSetupOpenFinal, "OPEN")
	seedReportRun(t, glSetupLateFinal, "OPEN")
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group LIKE 'ZWR%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group LIKE 'ZWR%'`,
			`DELETE FROM payroll.pyr_gl_group_map WHERE pggm_gl_group LIKE 'ZWR%'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	for _, q := range []string{
		`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_total_debit, pge_total_credit, pge_generated_by)
		 SELECT pr_id,'GAJI','FINAL',10,10,'zwr' FROM payroll.pyr_run WHERE pr_yymm = 208001 AND pr_kind = 'ENGINE'`,
		`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_total_debit, pge_total_credit, pge_generated_by)
		 SELECT pr_id,'BONUS','FINAL',10,10,'zwr' FROM payroll.pyr_run WHERE pr_yymm = 208501 AND pr_kind = 'ENGINE'`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from) VALUES (1,'TZW901','Tunjangan','ZWR Gaji',200001)
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group) VALUES
		 (1,'SOLO','ZWR LA','ZWRA'),(1,'SOLO','ZWR LF','ZWRF'),(1,'SOLO','ZWR LG','ZWRG'),(1,'SOLO','ZWR LL','ZWRLEG'),(1,'SOLO','ZWR LP','ZWRP'),(1,'JAKARTA','ZWR LC','ZWRC')`,
		// Seeded rows (the master as sync gl-seed leaves it): a legacy row, a row covering the OPEN FINAL month, a THR row.
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind, pgs_account_main, pgs_drcr,
		   pgs_description, pgs_valid_from, pgs_valid_to, pgs_legacy_row) VALUES
		 (1,'SOLO','GAJI','ZWRLEG','PAYABLE','111111','C','baris etl',208101,NULL,'{"secret":"legacy"}'),
		 (1,'SOLO','BONUS','ZWRF','PAYABLE','333333','C','final',208401,NULL,NULL),
		 (1,'SOLO','THR','ZWRG','PAYABLE','444444','C','thr',208401,NULL,NULL)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(svc).WithGLWriter(svc)
	const permRead, permSetup, permView = "payroll.gl.export.execute", "payroll.gl.setup.update", "payroll.report.data.view"
	rw := ctxFor(t, userRW, permRead, permSetup, permView)
	rwIP := peer.NewContext(rw, &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4242}})
	jkt := ctxFor(t, userJkt, permRead, permSetup, permView)
	both := ctxFor(t, userBoth, permRead, permSetup, permView)
	noSetup := ctxFor(t, userRW, permRead, permView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	idOf := func(q string) int64 {
		v, err := strconv.ParseInt(scalar(t, q), 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	create := func(ctx context.Context, group string, from int32, mut func(*payrollv1.CreateGLSetupRequest)) (*payrollv1.GLSetupChange, error) {
		r := &payrollv1.CreateGLSetupRequest{CompanyId: 1, Division: "SOLO", JournalType: "GAJI", GlGroup: group, LineKind: "PAYABLE",
			AccountMain: "205012", Drcr: "C", Description: "ZWR", ValidFrom: from, Reason: "akun baru ZWR"}
		if mut != nil {
			mut(r)
		}
		resp, err := h.CreateGLSetup(ctx, r)
		if err == nil && resp.GetData() != nil {
			t.Fatalf("create must not return a setup row before approval: %+v", resp.GetData())
		}
		return resp.GetChange(), err
	}
	approve := func(ctx context.Context, id int64) (*payrollv1.GLSetupChange, error) {
		resp, err := h.ApproveGLSetupChange(ctx, &payrollv1.ApproveGLSetupChangeRequest{Id: id, Note: "ok"})
		return resp.GetData(), err
	}
	mustApply := func(c *payrollv1.GLSetupChange, err error) {
		t.Helper()
		if err != nil || c.GetStatus() != "PENDING" {
			t.Fatalf("propose: %v %+v", err, c)
		}
		if a, err := approve(both, c.GetId()); err != nil || a.GetStatus() != "APPLIED" || a.GetDecidedBy() != userBoth {
			t.Fatalf("approve %d: %v %+v", c.GetId(), err, a)
		}
	}
	ranges := func(group, kind string) string {
		resp, err := h.ListGLSetups(rw, &payrollv1.ListGLSetupsRequest{CompanyId: 1, GlGroup: group, LineKind: kind})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range resp.GetData() {
			out = append(out, itoa(int(g.GetValidFrom()))+"-"+itoa(int(g.GetValidTo())))
		}
		return strings.Join(out, ",")
	}
	setupID := func(group, kind string, from int) int64 {
		return idOf(`SELECT pgs_id::text FROM payroll.pyr_gl_setup WHERE pgs_gl_group = '` + group + `' AND pgs_line_kind = '` + kind +
			`' AND pgs_cost_group IS NULL AND pgs_valid_from = ` + itoa(from))
	}

	// Permission: report/GL read alone does not propose.
	if _, err := create(noSetup, "ZWRA", 208201, nil); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no setup.update: %v", err)
	}
	// Create = PENDING change; pyr_gl_setup unchanged until another user approves. Self-approval = PERMISSION_DENIED (4-eyes).
	a1, err := create(rwIP, "ZWRA", 208201, nil)
	if err != nil || a1.GetId() == 0 || a1.GetStatus() != "PENDING" || a1.GetRequestedBy() != userRW || a1.GetAction() != "UPSERT" ||
		a1.GetEffectiveYymm() != 208201 || a1.GetReason() != "akun baru ZWR" {
		t.Fatalf("create: %v %+v", err, a1)
	}
	if got := ranges("ZWRA", ""); got != "" {
		t.Fatalf("a PENDING change must not write pyr_gl_setup: %s", got)
	}
	if _, err = approve(rw, a1.GetId()); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("self-approve: %v", err)
	}
	pending, err := h.ListGLSetupChanges(rw, &payrollv1.ListGLSetupChangesRequest{CompanyId: 1, Division: "SOLO"})
	if err != nil || len(pending.GetData()) != 1 || pending.GetData()[0].GetId() != a1.GetId() {
		t.Fatalf("pending list: %v %+v", err, pending)
	}
	mustApply(a1, nil)
	if got := ranges("ZWRA", "PAYABLE"); got != "208201-0" {
		t.Fatalf("after approval = %s", got)
	}
	if _, err = approve(both, a1.GetId()); code(err) != apperr.CodeConflict {
		t.Fatalf("approve twice: %v", err)
	}
	// Overlap on the same key = CONFLICT (change it with Update); valid_to on create, an unmapped group, a missing reason =
	// VALIDATION; an effective period not after the last APPROVED period = BUSINESS_RULE.
	if _, err = create(rw, "ZWRA", 208205, nil); code(err) != apperr.CodeConflict {
		t.Errorf("overlap: %v", err)
	}
	for name, mut := range map[string]func(*payrollv1.CreateGLSetupRequest){
		"valid_to":  func(r *payrollv1.CreateGLSetupRequest) { r.ValidTo = 208212 },
		"unmapped":  func(r *payrollv1.CreateGLSetupRequest) { r.GlGroup = "ZWRX" },
		"no reason": func(r *payrollv1.CreateGLSetupRequest) { r.Reason = "" },
		"component": func(r *payrollv1.CreateGLSetupRequest) { r.LineKind, r.ComponentSysid = "COMPONENT", 999999999 },
	} {
		if _, err = create(rw, "ZWRB", 208201, mut); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err = create(rw, "ZWRG", glSetupFinalYYMM, nil); code(err) != apperr.CodeBusinessRule {
		t.Errorf("effective in an APPROVED period: %v", err)
	}
	// A second proposal on a key that already has a PENDING change (same or another period) = CONFLICT: approving both
	// would silently overwrite the first account in place.
	p1, err := create(rw, "ZWRP", 208201, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []int32{208201, 208205} {
		if _, err = create(both, "ZWRP", from, nil); code(err) != apperr.CodeConflict {
			t.Errorf("second pending create %d: %v", from, err)
		}
	}
	if _, err = h.RejectGLSetupChange(rw, &payrollv1.RejectGLSetupChangeRequest{Id: p1.GetId(), Note: "uji"}); err != nil {
		t.Fatal(err)
	}
	mustApply(create(rw, "ZWRP", 208205, nil)) // free again once the first is decided

	// Component line, then Update in place (effective 0 = valid_from): only the account fields change, sub "" = NULL.
	sysid := idOf(`SELECT pc_sysid::text FROM payroll.pyr_component WHERE pc_company_id = 1 AND pc_code = 'TZW901'`)
	mustApply(create(rw, "ZWRA", 208201, func(r *payrollv1.CreateGLSetupRequest) {
		r.LineKind, r.ComponentSysid, r.AccountSub, r.SubFromEmployee, r.Drcr = "COMPONENT", sysid, "S1", true, "D"
	}))
	c1 := setupID("ZWRA", "COMPONENT", 208201)
	u, err := h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: c1, AccountMain: "999999", Drcr: "C", Description: "baru", Reason: "ganti akun"})
	if err != nil || u.GetData().GetAccountMain() != "205012" || u.GetChange().GetAccountMain() != "999999" || u.GetChange().GetComponentCode() != "TZW901" {
		t.Fatalf("update: %v %+v", err, u)
	}
	if _, err = h.UpdateGLSetup(both, &payrollv1.UpdateGLSetupRequest{Id: c1, AccountMain: "888888", Drcr: "C", Reason: "lain"}); code(err) != apperr.CodeConflict {
		t.Fatalf("second pending update of the same period: %v", err)
	}
	mustApply(u.GetChange(), nil)
	if got := scalar(t, `SELECT pgs_account_main || '|' || (pgs_account_sub IS NULL)::text || '|' || pgs_sub_from_employee::text || '|' || pgs_valid_from
	  FROM payroll.pyr_gl_setup WHERE pgs_id = `+i64(c1)); got != "999999|true|false|208201" {
		t.Fatalf("update in place = %s", got)
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: 999999999, AccountMain: "1", Drcr: "D", Reason: "r"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("update unknown id: %v", err)
	}
	// Update from a later period = a new version; the old row is closed the month before.
	a1id := setupID("ZWRA", "PAYABLE", 208201)
	u, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: a1id, AccountMain: "205099", Drcr: "C", EffectiveYymm: 208301, Reason: "versi baru"})
	mustApply(u.GetChange(), err)
	if got := ranges("ZWRA", "PAYABLE"); got != "208201-208212,208301-0" {
		t.Fatalf("versions = %s", got)
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: a1id, AccountMain: "1", Drcr: "D", EffectiveYymm: 208205, Reason: "r"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("new version of a closed row: %v", err)
	}

	// Close: shorten (DISABLE effective valid_to + 1); the same valid_to again is a no-op; extending / before valid_from refused.
	v2 := setupID("ZWRA", "PAYABLE", 208301)
	cl, err := h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: v2, ValidTo: 208306, Reason: "tutup"})
	if err != nil || cl.GetChange().GetAction() != "DISABLE" || cl.GetChange().GetEffectiveYymm() != 208307 {
		t.Fatalf("close: %v %+v", err, cl)
	}
	mustApply(cl.GetChange(), nil)
	if got := ranges("ZWRA", "PAYABLE"); got != "208201-208212,208301-208306" {
		t.Fatalf("after close = %s", got)
	}
	before := scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'ZWRA'`)
	if cl, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: v2, ValidTo: 208306, Reason: "tutup"}); err != nil || cl.GetChange() != nil {
		t.Fatalf("close same month: %v %+v", err, cl)
	}
	if scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'ZWRA'`) != before {
		t.Fatal("closing to the same month must not propose")
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: v2, ValidTo: 208312, Reason: "r"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("extend valid_to: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: v2, ValidTo: 208212, Reason: "r"}); code(err) != apperr.CodeValidation {
		t.Fatalf("close before valid_from: %v", err)
	}

	// Reject: note required; the requester may withdraw; a rejected change is never applied and cannot be approved later.
	mg, err := create(rw, "ZWRA", 208201, func(r *payrollv1.CreateGLSetupRequest) {
		r.LineKind, r.ComponentSysid, r.CostGroup = "COMPONENT", sysid, "MGT"
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.RejectGLSetupChange(rw, &payrollv1.RejectGLSetupChangeRequest{Id: mg.GetId()}); code(err) != apperr.CodeValidation {
		t.Fatalf("reject without note: %v", err)
	}
	rj, err := h.RejectGLSetupChange(rw, &payrollv1.RejectGLSetupChangeRequest{Id: mg.GetId(), Note: "salah cost group"})
	if err != nil || rj.GetData().GetStatus() != "REJECTED" || rj.GetData().GetDecisionNote() != "salah cost group" {
		t.Fatalf("reject: %v %+v", err, rj)
	}
	if _, err = approve(both, mg.GetId()); code(err) != apperr.CodeConflict {
		t.Fatalf("approve rejected: %v", err)
	}
	if scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'ZWRA' AND pgs_cost_group = 'MGT'`) != "0" {
		t.Fatal("a rejected change must not be applied")
	}

	// RLS / scope: userJkt cannot propose in SOLO nor see/decide a SOLO change or row; userRW cannot act in JAKARTA.
	sp, err := create(rw, "ZWRA", 208201, func(r *payrollv1.CreateGLSetupRequest) {
		r.LineKind, r.ComponentSysid, r.CostGroup = "COMPONENT", sysid, "MB"
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = create(jkt, "ZWRC", 208201, nil); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt create SOLO: %v", err)
	}
	if _, err = create(rw, "ZWRC", 208201, func(r *payrollv1.CreateGLSetupRequest) { r.CompanyId = 2 }); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rw create company 2: %v", err)
	}
	if _, err = approve(jkt, sp.GetId()); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt approve SOLO change: %v", err)
	}
	if _, err = h.RejectGLSetupChange(jkt, &payrollv1.RejectGLSetupChangeRequest{Id: sp.GetId(), Note: "x"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt reject SOLO change: %v", err)
	}
	if _, err = h.ListGLSetupChanges(jkt, &payrollv1.ListGLSetupChangesRequest{CompanyId: 1, Division: "SOLO"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt list SOLO: %v", err)
	}
	if _, err = h.UpdateGLSetup(jkt, &payrollv1.UpdateGLSetupRequest{Id: c1, AccountMain: "1", Drcr: "D", Reason: "r"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt update SOLO row: %v", err)
	}
	if _, err = h.CloseGLSetup(jkt, &payrollv1.CloseGLSetupRequest{Id: c1, ValidTo: 208212, Reason: "r"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt close SOLO row: %v", err)
	}
	jk, err := create(both, "ZWRC", 208201, func(r *payrollv1.CreateGLSetupRequest) { r.Division = "JAKARTA" })
	if err != nil {
		t.Fatalf("both create JAKARTA: %v", err)
	}
	if _, err = approve(rw, jk.GetId()); code(err) != apperr.CodeNotFound {
		t.Fatalf("rw approve JAKARTA change: %v", err)
	}
	if a, err := approve(jkt, jk.GetId()); err != nil || a.GetStatus() != "APPLIED" {
		t.Fatalf("jkt approve JAKARTA change: %v %+v", err, a)
	}

	// Legacy row: editable through a change, pgs_legacy_row stays untouched and never reaches an audit row.
	u, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: setupID("ZWRLEG", "PAYABLE", 208101), AccountMain: "222222", Drcr: "C", Reason: "koreksi"})
	mustApply(u.GetChange(), err)
	if scalar(t, `SELECT pgs_account_main || pgs_legacy_row::text FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'ZWRLEG'`) != `222222{"secret": "legacy"}` {
		t.Fatal("pgs_legacy_row must stay untouched")
	}
	// Close at December: the DISABLE takes effect in January of the next year.
	cl, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: setupID("ZWRLEG", "PAYABLE", 208101), ValidTo: 208212, Reason: "akhir tahun"})
	if err != nil || cl.GetChange().GetEffectiveYymm() != 208301 {
		t.Fatalf("close at December: %v %+v", err, cl)
	}
	mustApply(cl.GetChange(), nil)
	if got := ranges("ZWRLEG", "PAYABLE"); got != "208101-208212" {
		t.Fatalf("after December close = %s", got)
	}

	// FINAL guard (D-98 (3)): the OPEN month 208501 already has a FINAL BONUS journal, so a change of a row covering it is
	// CONFLICT on proposal; another journal type is not blocked. A FINAL made after the proposal blocks the approval.
	zf := setupID("ZWRF", "PAYABLE", 208401)
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: zf, AccountMain: "1", Drcr: "D", Reason: "r"}); code(err) != apperr.CodeConflict {
		t.Fatalf("update over FINAL: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: zf, ValidTo: 208412, Reason: "r"}); code(err) != apperr.CodeConflict {
		t.Fatalf("close dropping the FINAL month: %v", err)
	}
	if _, err = create(rw, "ZWRF", 208401, func(r *payrollv1.CreateGLSetupRequest) {
		r.JournalType, r.LineKind, r.ComponentSysid = "BONUS", "COMPONENT", sysid
	}); code(err) != apperr.CodeConflict {
		t.Fatalf("create over a FINAL month: %v", err)
	}
	thr, err := h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: setupID("ZWRG", "PAYABLE", 208401), AccountMain: "1", Drcr: "D",
		EffectiveYymm: glSetupLateFinal, Reason: "thr"})
	if err != nil {
		t.Fatalf("THR setup is not blocked by a BONUS FINAL: %v", err)
	}
	if _, err = ownDB.Exec(`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_total_debit, pge_total_credit, pge_generated_by)
	  SELECT pr_id,'THR','FINAL',10,10,'zwr' FROM payroll.pyr_run WHERE pr_yymm = 208701 AND pr_kind = 'ENGINE'`); err != nil {
		t.Fatal(err)
	}
	if _, err = approve(both, thr.GetChange().GetId()); code(err) != apperr.CodeConflict {
		t.Fatalf("approve over a later FINAL: %v", err)
	}
	if scalar(t, `SELECT pgc_status FROM payroll.pyr_gl_setup_change WHERE pgc_id = `+i64(thr.GetChange().GetId())) != "PENDING" {
		t.Fatal("a refused approval must leave the change PENDING")
	}

	// Audit: one GL_SETUP_PROPOSE per proposal (requester) and one GL_SETUP_APPLY / GL_SETUP_REJECT per decision (decider);
	// no pgs_legacy_row anywhere; the old direct-write audit (entity pyr_gl_setup) is no longer written.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'GL_SETUP_APPLY' AND pal_actor = 'user-both'
	  AND (pal_after->>'change_id')::bigint = `+i64(a1.GetId())+` AND pal_after->>'pengaju' = 'user-rw'`); got != "1" {
		t.Fatalf("apply audit = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'GL_SETUP_PROPOSE' AND pal_actor = 'user-rw'
	  AND (pal_after->>'change_id')::bigint = `+i64(mg.GetId())+``); got != "1" {
		t.Fatalf("propose audit = %s", got)
	}
	if got := scalar(t, `SELECT coalesce(host(pal_ip), '') FROM payroll.pyr_audit_log WHERE pal_action = 'GL_SETUP_PROPOSE'
	  AND (pal_after->>'change_id')::bigint = `+i64(a1.GetId())); got != "10.9.8.7" {
		t.Fatalf("propose audit IP = %q", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'GL_SETUP_REJECT'
	  AND (pal_after->>'change_id')::bigint = `+i64(mg.GetId())+``); got != "1" {
		t.Fatalf("reject audit = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity IN ('gl_setup', 'pyr_gl_setup')
	  AND (pal_after::text ILIKE '%secret%' OR pal_before::text ILIKE '%secret%')`); got != "0" {
		t.Fatalf("audit rows mentioning legacy = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup'`); got != "0" {
		t.Fatalf("direct-write audit rows = %s", got)
	}
}

func i64(v int64) string { return strconv.FormatInt(v, 10) }
