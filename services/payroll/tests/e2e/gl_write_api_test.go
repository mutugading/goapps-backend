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

// T133 (D-98 (4)(5), D-100): PutGLGroupMap / DeleteGLGroupMap / UpsertFxRate against PG18 as payroll_app (RLS per
// company/division). Own level 'ZWL*' and currencies ZWA/ZWB so the other GL tests keep their data. The BOOK guard seeds a
// FINAL pyr_gl_export row of a run of glWriteFinalYYMM (the state ExportGL leaves for a CLOSED period).
const glWriteFinalYYMM = 205301

func TestGLWriteAPI_GroupMapAndFx(t *testing.T) {
	seedReportRun(t, glWriteFinalYYMM, "APPROVED")
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_total_debit, pge_total_credit, pge_generated_by)
		 SELECT pr_id,'GAJI','FINAL',10,10,'zwl' FROM payroll.pyr_run WHERE pr_yymm = 205301 AND pr_kind = 'ENGINE'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // leave no ZWL*/ZWA rows behind for the list tests that count rows of company 1
		for _, q := range []string{`DELETE FROM payroll.pyr_gl_group_map WHERE pggm_level LIKE 'ZWL%'`, `DELETE FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA'`} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(svc).WithGLWriter(svc)
	const permRead, permSetup = "payroll.gl.export.execute", "payroll.gl.setup.update"
	rw := ctxFor(t, userRW, permRead, permSetup)
	jkt := ctxFor(t, userJkt, permRead, permSetup)
	both := ctxFor(t, userBoth, permRead, permSetup)
	noSetup := ctxFor(t, userRW, permRead)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }

	put := func(ctx2 context.Context, level, dept, group string) (*payrollv1.GLGroupMap, error) {
		resp, err := h.PutGLGroupMap(ctx2, &payrollv1.PutGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: level, GlGroup: group, DeptCode: dept})
		return resp.GetData(), err
	}
	del := func(ctx2 context.Context, level, dept string) (*payrollv1.GLGroupMap, error) {
		resp, err := h.DeleteGLGroupMap(ctx2, &payrollv1.DeleteGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: level, DeptCode: dept})
		return resp.GetData(), err
	}
	// rows lists the ZWL* rows of SOLO as "level/dept=group", through the read RPC.
	rows := func(prefix string) string {
		resp, err := h.ListGLGroupMaps(rw, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Division: "SOLO"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range resp.GetData() {
			if strings.HasPrefix(g.GetLevel(), prefix) {
				out = append(out, g.GetLevel()+"/"+g.GetDeptCode()+"="+g.GetGlGroup())
			}
		}
		return strings.Join(out, ",")
	}
	audits := func(entity, key, action string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = '`+entity+`' AND pal_entity_key = '`+key+`' AND pal_action = '`+action+`'`)
	}

	// Permission: GL read alone writes nothing.
	if _, err := put(noSetup, "ZWL1", "", "G"); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("put without setup.update: %v", err)
	}
	if _, err := del(noSetup, "ZWL1", ""); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("delete without setup.update: %v", err)
	}
	if _, err := h.UpsertFxRate(noSetup, &payrollv1.UpsertFxRateRequest{RateDate: "2054-01-15", FromCcy: "ZWA", ToCcy: "ZWB", RateType: "PAY", Rate: "1", Source: "MANUAL"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("fx without setup.update: %v", err)
	}

	// Put: an all-departments row and a dept row at the same level are two rows (D-100); the key is NULL-as-'*'.
	a, err := put(rw, "ZWL1", "", "GRP-ALL")
	if err != nil || a.GetDeptCode() != "" || a.GetGlGroup() != "GRP-ALL" {
		t.Fatalf("put all-dept: %v %+v", err, a)
	}
	d, err := put(rw, "ZWL1", "HRMC", "GRP-HRMC")
	if err != nil || d.GetDeptCode() != "HRMC" {
		t.Fatalf("put dept: %v %+v", err, d)
	}
	if got := rows("ZWL1"); got != "ZWL1/=GRP-ALL,ZWL1/HRMC=GRP-HRMC" {
		t.Fatalf("rows after put = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_group_map WHERE pggm_level = 'ZWL1' AND pggm_dept_code IS NULL`); got != "1" {
		t.Fatalf("all-dept rows with dept_code NULL = %s (empty dept_code must store NULL, not '')", got)
	}
	// Put again = upsert on the same key: same group is a no-op (no audit), a new group replaces only that row.
	if _, err = put(rw, "ZWL1", "", "GRP-ALL"); err != nil {
		t.Fatal(err)
	}
	if got := audits("pyr_gl_group_map", "1|SOLO|ZWL1|", "UPDATE"); got != "0" {
		t.Fatalf("identical put wrote %s UPDATE audit rows", got)
	}
	if _, err = put(rw, "ZWL1", "", "GRP-ALL2"); err != nil {
		t.Fatal(err)
	}
	if got := rows("ZWL1"); got != "ZWL1/=GRP-ALL2,ZWL1/HRMC=GRP-HRMC" {
		t.Fatalf("rows after replace = %s", got)
	}
	if got := scalar(t, `SELECT (pal_before->>'GLGroup' = 'GRP-ALL' AND pal_after->>'GLGroup' = 'GRP-ALL2')::text FROM payroll.pyr_audit_log
	  WHERE pal_entity = 'pyr_gl_group_map' AND pal_entity_key = '1|SOLO|ZWL1|' AND pal_action = 'UPDATE'`); got != "true" {
		t.Fatalf("replace audit before/after = %s", got)
	}
	if got := audits("pyr_gl_group_map", "1|SOLO|ZWL1|", "CREATE"); got != "1" {
		t.Fatalf("all-dept CREATE audit rows = %s", got)
	}
	if got := audits("pyr_gl_group_map", "1|SOLO|ZWL1|HRMC", "CREATE"); got != "1" {
		t.Fatalf("dept CREATE audit rows = %s", got)
	}

	// Delete addresses one row by dept_code and never removes the other (D-100).
	if g, e := del(rw, "ZWL1", ""); e != nil || g.GetGlGroup() != "GRP-ALL2" || g.GetDeptCode() != "" {
		t.Fatalf("delete all-dept: %v %+v", e, g)
	}
	if got := rows("ZWL1"); got != "ZWL1/HRMC=GRP-HRMC" {
		t.Fatalf("rows after deleting the all-dept row = %s (dept row must stay)", got)
	}
	if _, err = put(rw, "ZWL1", "", "GRP-ALL"); err != nil {
		t.Fatal(err)
	}
	if g, e := del(rw, "ZWL1", "HRMC"); e != nil || g.GetGlGroup() != "GRP-HRMC" || g.GetDeptCode() != "HRMC" {
		t.Fatalf("delete dept: %v %+v", e, g)
	}
	if got := rows("ZWL1"); got != "ZWL1/=GRP-ALL" {
		t.Fatalf("rows after deleting the dept row = %s (all-dept row must stay)", got)
	}
	// A dept that has no row is NOT_FOUND and leaves the all-dept row alone; so does an unknown level.
	if _, err = del(rw, "ZWL1", "NOPE"); code(err) != apperr.CodeNotFound {
		t.Fatalf("delete unknown dept: %v", err)
	}
	if _, err = del(rw, "ZWL9", ""); code(err) != apperr.CodeNotFound {
		t.Fatalf("delete unknown level: %v", err)
	}
	if got := rows("ZWL1"); got != "ZWL1/=GRP-ALL" {
		t.Fatalf("rows after failed deletes = %s", got)
	}
	if got := audits("pyr_gl_group_map", "1|SOLO|ZWL1|HRMC", "DELETE"); got != "1" {
		t.Fatalf("dept DELETE audit rows = %s", got)
	}
	if got := scalar(t, `SELECT (pal_after IS NULL AND pal_before->>'GLGroup' = 'GRP-HRMC')::text FROM payroll.pyr_audit_log
	  WHERE pal_entity = 'pyr_gl_group_map' AND pal_entity_key = '1|SOLO|ZWL1|HRMC' AND pal_action = 'DELETE'`); got != "true" {
		t.Fatalf("delete audit before/after = %s", got)
	}
	// Validation: '*' is the NULL stand-in of the unique index and is refused; empty level too.
	if _, err = put(rw, "ZWL1", "*", "G"); code(err) != apperr.CodeValidation {
		t.Fatalf("put dept '*': %v", err)
	}
	if _, err = del(rw, "", ""); code(err) != apperr.CodeValidation {
		t.Fatalf("delete empty level: %v", err)
	}

	// Scope / RLS: userJkt cannot touch SOLO, userRW cannot touch JAKARTA, userBoth can do both.
	if _, err = put(jkt, "ZWL2", "", "G"); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt put SOLO: %v", err)
	}
	if _, err = del(jkt, "ZWL1", ""); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt delete SOLO: %v", err)
	}
	if got := rows("ZWL1"); got != "ZWL1/=GRP-ALL" {
		t.Fatalf("SOLO row after jkt attempts = %s", got)
	}
	inJKT := func(ctx2 context.Context) error {
		_, e := h.PutGLGroupMap(ctx2, &payrollv1.PutGLGroupMapRequest{CompanyId: 1, Division: "JAKARTA", Level: "ZWL3", GlGroup: "G"})
		return e
	}
	if code(inJKT(rw)) != apperr.CodeDivisionForbidden {
		t.Fatal("rw put JAKARTA must be forbidden")
	}
	if err = inJKT(both); err != nil {
		t.Fatalf("both put JAKARTA: %v", err)
	}
	if _, err = h.DeleteGLGroupMap(rw, &payrollv1.DeleteGLGroupMapRequest{CompanyId: 1, Division: "JAKARTA", Level: "ZWL3"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rw delete JAKARTA: %v", err)
	}
	if _, err = h.DeleteGLGroupMap(both, &payrollv1.DeleteGLGroupMapRequest{CompanyId: 1, Division: "JAKARTA", Level: "ZWL3"}); err != nil {
		t.Fatalf("both delete JAKARTA: %v", err)
	}
	if _, err = h.PutGLGroupMap(both, &payrollv1.PutGLGroupMapRequest{CompanyId: 2, Division: "SOLO", Level: "ZWL3", GlGroup: "G"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("put company 2: %v", err)
	}

	// FX rate: 12 decimals go in and come back untouched (string end to end, numeric(24,12)).
	fx := func(ctx2 context.Context, date, typ, rate, source string) (*payrollv1.FxRate, error) {
		resp, e := h.UpsertFxRate(ctx2, &payrollv1.UpsertFxRateRequest{RateDate: date, FromCcy: "ZWA", ToCcy: "ZWB", RateType: typ, Rate: rate, Source: source})
		return resp.GetData(), e
	}
	listFx := func(date string) string {
		resp, e := h.ListFxRates(rw, &payrollv1.ListFxRatesRequest{FromCcy: "ZWA", ToCcy: "ZWB", DateFrom: date, DateTo: date})
		if e != nil {
			t.Fatal(e)
		}
		var out []string
		for _, r := range resp.GetData() {
			out = append(out, r.GetRateType()+"="+r.GetRate()+"/"+r.GetSource())
		}
		return strings.Join(out, ",")
	}
	const r12 = "0.000055561729"
	if r, e := fx(rw, "2054-01-15", "PAY", r12, "MANUAL"); e != nil || r.GetRate() != r12 || r.GetRateDate() != "2054-01-15" || r.GetRateType() != "PAY" {
		t.Fatalf("fx create: %v %+v", e, r)
	}
	if got := scalar(t, `SELECT pfr_rate::text FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2054-01-15' AND pfr_rate_type = 'PAY'`); got != r12 {
		t.Fatalf("stored rate = %s, want %s (no rounding)", got, r12)
	}
	if got := scalar(t, `SELECT created_by FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2054-01-15' AND pfr_rate_type = 'PAY'`); got != userRW {
		t.Fatalf("created_by = %q, want the actor %q", got, userRW)
	}
	if got := listFx("2054-01-15"); got != "PAY="+r12+"/MANUAL" {
		t.Fatalf("list = %s", got)
	}
	// Round trip with the largest value that fits: 12 integer + 12 fraction digits.
	const big = "999999999999.999999999999"
	if r, e := fx(rw, "2054-01-16", "TAX", big, "MANUAL"); e != nil || r.GetRate() != big {
		t.Fatalf("fx big: %v %+v", e, r)
	}
	// Replace: new rate + source, audited with before/after as strings; the same input again writes nothing.
	const r12b = "0.000055561730"
	if r, e := fx(rw, "2054-01-15", "PAY", r12b, "KMK"); e != nil || r.GetRate() != "0.00005556173" {
		t.Fatalf("fx replace: %v %+v", e, r)
	}
	if got := scalar(t, `SELECT pfr_rate::text FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2054-01-15' AND pfr_rate_type = 'PAY'`); got != r12b {
		t.Fatalf("stored replaced rate = %s", got)
	}
	if _, e := fx(rw, "2054-01-15", "PAY", r12b, "KMK"); e != nil {
		t.Fatal(e)
	}
	const fxKey = "2054-01-15|ZWA|ZWB|PAY"
	if got := audits("pyr_fx_rate", fxKey, "CREATE") + audits("pyr_fx_rate", fxKey, "UPDATE"); got != "11" {
		t.Fatalf("fx audit rows CREATE+UPDATE = %s, want 1+1 (identical repeat is a no-op)", got)
	}
	if got := scalar(t, `SELECT (pal_before->>'Rate' = '`+r12+`' AND pal_after->>'Rate' = '0.00005556173' AND pal_after->>'Source' = 'KMK')::text
	  FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_fx_rate' AND pal_entity_key = '`+fxKey+`' AND pal_action = 'UPDATE'`); got != "true" {
		t.Fatalf("fx audit before/after = %s", got)
	}
	// Refused before any write: 13 decimals, zero, negative, exponent, bad type/ccy/date/source.
	for name, c := range map[string][3]string{
		"13 decimals": {"2054-01-17", "PAY", "0.0000555617291"},
		"zero":        {"2054-01-17", "PAY", "0"},
		"negative":    {"2054-01-17", "PAY", "-1"},
		"exponent":    {"2054-01-17", "PAY", "1e-5"},
		"rate type":   {"2054-01-17", "XXX", "1"},
		"date":        {"2054-02-30", "PAY", "1"},
	} {
		if _, e := fx(rw, c[0], c[1], c[2], "MANUAL"); code(e) != apperr.CodeValidation {
			t.Errorf("fx %s: %v", name, e)
		}
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2054-01-17'`); got != "0" {
		t.Fatalf("refused fx rows written = %s", got)
	}
	// BOOK guard: a month with a FINAL export refuses a BOOK change (CONFLICT); TAX/PAY and other months are free.
	if _, e := fx(rw, "2053-01-10", "BOOK", r12, "MANUAL"); code(e) != apperr.CodeConflict {
		t.Fatalf("BOOK in a FINAL month: %v", e)
	}
	if _, e := fx(rw, "2053-01-10", "PAY", r12, "MANUAL"); e != nil {
		t.Fatalf("PAY in a FINAL month: %v", e)
	}
	if r, e := fx(rw, "2053-02-10", "BOOK", r12, "MANUAL"); e != nil || r.GetRateType() != "BOOK" {
		t.Fatalf("BOOK in a free month: %v %+v", e, r)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2053-01-10' AND pfr_rate_type = 'BOOK'`); got != "0" {
		t.Fatalf("refused BOOK row written = %s", got)
	}
	// D-101: pyr_fx_rate is global but the FINAL export belongs to SOLO (RLS hides it from a JAKARTA-only caller). The guard
	// goes through the SECURITY DEFINER fn_gl_final_exists, so userJkt is refused too (before, it saw no FINAL and could
	// overwrite the BOOK rate of the month); userBoth (full scope) as well; a free month stays open to userJkt.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
	  WHERE x.pge_status = 'FINAL' AND r.pr_yymm = 205301 AND r.pr_division = 'SOLO'`); got != "1" {
		t.Fatalf("seeded SOLO FINAL rows = %s", got)
	}
	for name, ctx2 := range map[string]context.Context{"jkt": jkt, "both": both} {
		if _, e := fx(ctx2, "2053-01-10", "BOOK", "0.000011111111", "MANUAL"); code(e) != apperr.CodeConflict {
			t.Fatalf("%s: BOOK in a month whose FINAL belongs to SOLO: %v", name, e)
		}
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_fx_rate WHERE pfr_from_ccy = 'ZWA' AND pfr_rate_date = '2053-01-10' AND pfr_rate_type = 'BOOK'`); got != "0" {
		t.Fatalf("BOOK row written by a caller outside the FINAL's scope = %s", got)
	}
	if _, e := fx(jkt, "2053-01-10", "TAX", r12, "MANUAL"); e != nil {
		t.Fatalf("jkt TAX in a FINAL month: %v", e)
	}
	if r, e := fx(jkt, "2053-03-10", "BOOK", r12, "MANUAL"); e != nil || r.GetRateType() != "BOOK" {
		t.Fatalf("jkt BOOK in a free month: %v %+v", e, r)
	}
	// The function answers a boolean only and is executable by payroll_app alone (not PUBLIC).
	if got := scalar(t, `SELECT (payroll.fn_gl_final_exists(205301) AND NOT payroll.fn_gl_final_exists(205302))::text`); got != "true" {
		t.Fatalf("fn_gl_final_exists = %s", got)
	}
	if got := scalar(t, `SELECT (has_function_privilege('payroll_app','payroll.fn_gl_final_exists(int)','EXECUTE')
	  AND NOT has_function_privilege('payroll_ro','payroll.fn_gl_final_exists(int)','EXECUTE'))::text`); got != "true" {
		t.Fatalf("fn_gl_final_exists privileges = %s", got)
	}
	// Audit rows carry no float-looking rate and the allowlist keeps rate/date/ccy readable (not masked).
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity IN ('pyr_fx_rate','pyr_gl_group_map') AND (pal_after::text LIKE '%***%' OR pal_before::text LIKE '%***%')`); got != "0" {
		t.Fatalf("audit rows with masked fields = %s", got)
	}
}
