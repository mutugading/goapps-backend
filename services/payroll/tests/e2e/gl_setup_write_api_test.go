package e2e

import (
	"context"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T132 (D-98 (1)(3)): CreateGLSetup / UpdateGLSetup / CloseGLSetup against PG18 as payroll_app (RLS per company/division).
// Own gl_group 'ZWR*' so the other GL tests keep their data. The FINAL guard seeds a FINAL pyr_gl_export row of a run of
// glSetupFinalYYMM (the state ExportGL leaves after the CLI path of a CLOSED period; TestReport_GL covers that path).
const glSetupFinalYYMM = 205101

func TestGLSetupWriteAPI(t *testing.T) {
	t.Skip("T256: payroll_app tidak lagi menulis pyr_gl_setup langsung (REVOKE D-133 (3), T243); API dipindah ke pengajuan + 4-eyes")
	seedReportRun(t, glSetupFinalYYMM, "APPROVED")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_total_debit, pge_total_credit, pge_generated_by)
		 SELECT pr_id,'GAJI','FINAL',10,10,'zwr' FROM payroll.pyr_run WHERE pr_yymm = 205101 AND pr_kind = 'ENGINE'`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from) VALUES (1,'TZW901','Tunjangan','ZWR Gaji',200001)
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind, pgs_account_main, pgs_drcr,
		   pgs_description, pgs_valid_from, pgs_valid_to, pgs_legacy_row)
		 VALUES (1,'SOLO','GAJI','ZWRLEG','PAYABLE','111111','C','baris etl',206001,206012,'{"secret":"legacy"}')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(svc).WithGLWriter(svc)
	const permRead, permSetup = "payroll.gl.export.execute", "payroll.gl.setup.update"
	rw := ctxFor(t, userRW, permRead, permSetup)
	jkt := ctxFor(t, userJkt, permRead, permSetup)
	both := ctxFor(t, userBoth, permRead, permSetup)
	noSetup := ctxFor(t, userRW, permRead)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	create := func(ctx context.Context, group string, from, to int32, mut func(*payrollv1.CreateGLSetupRequest)) (*payrollv1.GLSetup, error) {
		r := &payrollv1.CreateGLSetupRequest{CompanyId: 1, Division: "SOLO", JournalType: "GAJI", GlGroup: group, LineKind: "PAYABLE",
			AccountMain: "205012", Drcr: "C", Description: "ZWR", ValidFrom: from, ValidTo: to}
		if mut != nil {
			mut(r)
		}
		resp, err := h.CreateGLSetup(ctx, r)
		return resp.GetData(), err
	}
	listIDs := func(ctx context.Context, group string) string {
		resp, err := h.ListGLSetups(ctx, &payrollv1.ListGLSetupsRequest{CompanyId: 1, GlGroup: group})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range resp.GetData() {
			out = append(out, itoa(int(g.GetValidFrom()))+"-"+itoa(int(g.GetValidTo())))
		}
		return strings.Join(out, ",")
	}

	// Permission: report/GL read alone does not write.
	if _, err := create(noSetup, "ZWRA", 205201, 205212, nil); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no setup.update: %v", err)
	}
	// Create → list sees the row; NULL columns come back empty/0.
	a1, err := create(rw, "ZWRA", 205201, 205212, nil)
	if err != nil || a1.GetId() == 0 || a1.GetAccountSub() != "" || a1.GetCostGroup() != "" || a1.GetComponentSysid() != 0 || a1.GetValidTo() != 205212 {
		t.Fatalf("create: %v %+v", err, a1)
	}
	if got := listIDs(rw, "ZWRA"); got != "205201-205212" {
		t.Fatalf("list = %s", got)
	}
	// Overlap on the same key = CONFLICT (also the same valid_from = the unique key), adjacent range is fine, open-ended overlaps.
	for name, c := range map[string][2]int32{"inside": {205206, 205208}, "same from": {205201, 205203}, "open from inside": {205210, 0}, "covers": {205101, 205301}} {
		if _, err = create(rw, "ZWRA", c[0], c[1], nil); code(err) != apperr.CodeConflict {
			t.Errorf("overlap %s: %v", name, err)
		}
	}
	if _, err = create(rw, "ZWRA", 205301, 205312, nil); err != nil {
		t.Fatalf("adjacent: %v", err)
	}
	// A different cost group / component / line kind is another key: the same months are fine.
	if _, err = create(rw, "ZWRA", 205201, 205212, func(r *payrollv1.CreateGLSetupRequest) { r.CostGroup = "MGT" }); err != nil {
		t.Fatalf("other cost group: %v", err)
	}
	comp := scalar(t, `SELECT pc_sysid::text FROM payroll.pyr_component WHERE pc_company_id = 1 AND pc_code = 'TZW901'`)
	var sysid int64
	for _, ch := range comp {
		sysid = sysid*10 + int64(ch-'0')
	}
	c1, err := create(rw, "ZWRA", 205201, 205212, func(r *payrollv1.CreateGLSetupRequest) {
		r.LineKind, r.ComponentSysid, r.AccountSub, r.SubFromEmployee, r.Drcr = "COMPONENT", sysid, "S1", true, "D"
	})
	if err != nil || c1.GetComponentSysid() != sysid || c1.GetAccountSub() != "S1" || !c1.GetSubFromEmployee() || c1.GetDrcr() != "D" {
		t.Fatalf("component setup: %v %+v", err, c1)
	}
	// Unknown component / reference, bad range = VALIDATION.
	if _, err = create(rw, "ZWRB", 205201, 205212, func(r *payrollv1.CreateGLSetupRequest) { r.LineKind, r.ComponentSysid = "COMPONENT", 999999999 }); code(err) != apperr.CodeValidation {
		t.Errorf("unknown component: %v", err)
	}
	if _, err = create(rw, "ZWRB", 205212, 205201, nil); code(err) != apperr.CodeValidation {
		t.Errorf("valid_to < valid_from: %v", err)
	}
	if _, err = create(rw, "ZWRB", 205213, 0, nil); code(err) != apperr.CodeValidation {
		t.Errorf("month 13: %v", err)
	}

	// Update: only the mutable fields change (key and validity stay), sub "" = NULL.
	u, err := h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: c1.GetId(), AccountMain: "999999", AccountSub: "", Drcr: "C", Description: "baru"})
	if err != nil || u.GetData().GetAccountMain() != "999999" || u.GetData().GetAccountSub() != "" || u.GetData().GetSubFromEmployee() ||
		u.GetData().GetDrcr() != "C" || u.GetData().GetDescription() != "baru" || u.GetData().GetGlGroup() != "ZWRA" || u.GetData().GetValidFrom() != 205201 {
		t.Fatalf("update: %v %+v", err, u)
	}
	if scalar(t, `SELECT (pgs_account_sub IS NULL)::text FROM payroll.pyr_gl_setup WHERE pgs_id = `+i64(c1.GetId())) != "true" {
		t.Fatal("empty sub must be stored as NULL")
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: 999999999, AccountMain: "1", Drcr: "D"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("update unknown id: %v", err)
	}

	// Close: shorten, then the freed months can be created; moving valid_to back into the new row = CONFLICT.
	cl, err := h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: a1.GetId(), ValidTo: 205208})
	if err != nil || cl.GetData().GetValidTo() != 205208 {
		t.Fatalf("close: %v %+v", err, cl)
	}
	if _, err = create(rw, "ZWRA", 205209, 205210, nil); err != nil {
		t.Fatalf("freed months: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: a1.GetId(), ValidTo: 205209}); code(err) != apperr.CodeConflict {
		t.Fatalf("close into another row: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: a1.GetId(), ValidTo: 205112}); code(err) != apperr.CodeValidation {
		t.Fatalf("close before valid_from: %v", err)
	}
	before := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND pal_action = 'CLOSE'`)
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: a1.GetId(), ValidTo: 205208}); err != nil {
		t.Fatalf("close same month: %v", err)
	}
	if scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND pal_action = 'CLOSE'`) != before {
		t.Fatal("closing to the same month must not write an audit row")
	}

	// RLS / scope: userJkt cannot create in SOLO nor see/update/close a SOLO row; userRW cannot create in JAKARTA; both can.
	if _, err = create(jkt, "ZWRC", 205201, 0, nil); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt create SOLO: %v", err)
	}
	if _, err = create(rw, "ZWRC", 205201, 0, func(r *payrollv1.CreateGLSetupRequest) { r.Division = "JAKARTA" }); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rw create JAKARTA: %v", err)
	}
	if _, err = create(rw, "ZWRC", 205201, 0, func(r *payrollv1.CreateGLSetupRequest) { r.CompanyId = 2 }); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rw create company 2: %v", err)
	}
	if _, err = h.UpdateGLSetup(jkt, &payrollv1.UpdateGLSetupRequest{Id: c1.GetId(), AccountMain: "1", Drcr: "D"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt update SOLO row: %v", err)
	}
	if _, err = h.CloseGLSetup(jkt, &payrollv1.CloseGLSetupRequest{Id: c1.GetId(), ValidTo: 205212}); code(err) != apperr.CodeNotFound {
		t.Fatalf("jkt close SOLO row: %v", err)
	}
	jk, err := create(both, "ZWRC", 205201, 0, func(r *payrollv1.CreateGLSetupRequest) { r.Division = "JAKARTA" })
	if err != nil {
		t.Fatalf("both create JAKARTA: %v", err)
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: jk.GetId(), AccountMain: "1", Drcr: "D"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("rw update JAKARTA row: %v", err)
	}

	// Legacy row: editable through the API, pgs_legacy_row stays untouched and never reaches the audit row.
	leg := scalar(t, `SELECT pgs_id::text FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'ZWRLEG'`)
	var legID int64
	for _, ch := range leg {
		legID = legID*10 + int64(ch-'0')
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: legID, AccountMain: "222222", Drcr: "C"}); err != nil {
		t.Fatalf("update legacy row: %v", err)
	}
	if scalar(t, `SELECT pgs_legacy_row::text FROM payroll.pyr_gl_setup WHERE pgs_id = `+leg) != `{"secret": "legacy"}` {
		t.Fatal("pgs_legacy_row must stay untouched")
	}

	// FINAL guard: a FINAL journal of the company/division/type exists in 205101. A setup covering it cannot be updated,
	// and Close cannot drop that month; shortening only later months (no FINAL there) is allowed. Create stays allowed.
	g, err := create(rw, "ZWRF", 205001, 205112, nil)
	if err != nil {
		t.Fatalf("create over FINAL month: %v", err)
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: g.GetId(), AccountMain: "1", Drcr: "D"}); code(err) != apperr.CodeConflict {
		t.Fatalf("update over FINAL: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: g.GetId(), ValidTo: 205012}); code(err) != apperr.CodeConflict {
		t.Fatalf("close dropping the FINAL month: %v", err)
	}
	if _, err = h.CloseGLSetup(rw, &payrollv1.CloseGLSetupRequest{Id: g.GetId(), ValidTo: 205105}); err != nil {
		t.Fatalf("close after the FINAL month: %v", err)
	}
	// A setup of another journal type / division is not blocked by that FINAL.
	if _, err = create(both, "ZWRF", 205001, 205112, func(r *payrollv1.CreateGLSetupRequest) { r.Division = "JAKARTA" }); err != nil {
		t.Fatal(err)
	}
	other, err := create(rw, "ZWRG", 205001, 205112, func(r *payrollv1.CreateGLSetupRequest) { r.JournalType = "THR" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.UpdateGLSetup(rw, &payrollv1.UpdateGLSetupRequest{Id: other.GetId(), AccountMain: "1", Drcr: "D"}); err != nil {
		t.Fatalf("THR setup is not blocked by a GAJI FINAL: %v", err)
	}

	// Audit: one row per mutation with before/after, no pgs_legacy_row anywhere.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND pal_entity_key = '`+i64(c1.GetId())+`'`); got != "2" {
		t.Fatalf("audit rows of the component setup = %s, want 2 (CREATE + UPDATE)", got)
	}
	if got := scalar(t, `SELECT (pal_before->>'AccountMain' = '205012' AND pal_after->>'AccountMain' = '999999' AND pal_after->>'GLGroup' = 'ZWRA')::text
	  FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND pal_action = 'UPDATE' AND pal_entity_key = '`+i64(c1.GetId())+`'`); got != "true" {
		t.Fatalf("update audit before/after = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND (pal_after::text ILIKE '%secret%' OR pal_before::text ILIKE '%secret%' OR pal_after::text ILIKE '%legacy%' OR pal_before::text ILIKE '%legacy%')`); got != "0" {
		t.Fatalf("audit rows mentioning legacy = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_setup' AND pal_action = 'CREATE' AND pal_before IS NULL`); got == "0" {
		t.Fatal("CREATE audit must carry only after")
	}
}

func i64(v int64) string { return itoa(int(v)) }
