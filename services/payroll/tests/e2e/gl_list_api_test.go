package e2e

import (
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T126 (D-97 (2)(5)): ListGLSetups + ListGLGroupMaps against PG18 as payroll_app (RLS per company/division). Own
// gl_group 'ZLST' and levels 'ZL *' so the other GL tests keep their data (nothing else is deleted).
func TestGLListAPI(t *testing.T) {
	for _, q := range []string{
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind, pgs_account_main, pgs_account_sub,
		   pgs_sub_from_employee, pgs_drcr, pgs_description, pgs_valid_from, pgs_valid_to, pgs_legacy_row) VALUES
		 (1,'SOLO','GAJI','ZLST','PAYABLE','205012',NULL,false,'C','lama',200001,202112,'{"secret":"legacy"}'),
		 (1,'SOLO','GAJI','ZLST','PAYABLE','205013','S1',false,'C','baru',202201,NULL,NULL),
		 (1,'SOLO','GAJI','ZLST','EMPLOYEE_BALANCE','205020',NULL,true,'C','saldo',200001,NULL,NULL),
		 (1,'SOLO','THR','ZLST','PAYABLE','205030',NULL,false,'C','thr',200001,NULL,NULL),
		 (1,'JAKARTA','GAJI','ZLST','PAYABLE','205040',NULL,false,'C','jkt',200001,NULL,NULL)
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group, pggm_dept_code) VALUES
		 (1,'SOLO','ZL A','ZLG1',NULL),(1,'SOLO','ZL A','ZLG2','HRMC'),(1,'SOLO','ZL B','ZLG3',NULL),(1,'JAKARTA','ZL A','ZLG4',NULL)
		 ON CONFLICT DO NOTHING`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(report.NewService(appDB, auditinfra.NewWriter()))
	const permGL = "payroll.gl.export.execute"
	rw, both, jkt := ctxFor(t, userRW, permGL), ctxFor(t, userBoth, permGL), ctxFor(t, userJkt, permGL)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	list := func(ctx0 func() (*payrollv1.ListGLSetupsResponse, error)) []string {
		resp, err := ctx0()
		if err != nil {
			t.Fatal(err)
		}
		var ds []string
		for _, g := range resp.GetData() {
			ds = append(ds, g.GetDescription())
		}
		return ds
	}
	req := func(r *payrollv1.ListGLSetupsRequest) *payrollv1.ListGLSetupsRequest {
		r.CompanyId, r.GlGroup = 1, "ZLST"
		return r
	}
	join := func(s []string) string { return strings.Join(s, ",") }

	// Filter yymm: in force at that period (valid_from <= yymm <= coalesce(valid_to, open)).
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{Yymm: 202106}))
	})); got != "lama,saldo,thr" {
		t.Fatalf("yymm 202106 = %s", got)
	}
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{Yymm: 202301}))
	})); got != "baru,saldo,thr" {
		t.Fatalf("yymm 202301 = %s", got)
	}
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{JournalType: "THR"}))
	})); got != "thr" {
		t.Fatalf("journal THR = %s", got)
	}
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{LineKind: "EMPLOYEE_BALANCE", Division: "SOLO"}))
	})); got != "saldo" {
		t.Fatalf("line kind = %s", got)
	}
	// Columns map (NULL sub = "", NULL valid_to = 0, bool); the legacy row is not part of the message.
	resp, err := h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{Yymm: 202106, LineKind: "PAYABLE", JournalType: "GAJI"}))
	if err != nil || len(resp.GetData()) != 1 {
		t.Fatalf("payable lama: %v %v", resp, err)
	}
	if g := resp.GetData()[0]; g.GetAccountMain() != "205012" || g.GetAccountSub() != "" || g.GetValidFrom() != 200001 || g.GetValidTo() != 202112 ||
		g.GetCostGroup() != "" || g.GetComponentSysid() != 0 || g.GetDrcr() != "C" || strings.Contains(g.String(), "legacy") {
		t.Fatalf("setup row %v", g)
	}

	// Scope: userRW (SOLO) never sees JAKARTA (RLS), userBoth sees all five; two pages of 2 + 2 + 1 by pgs_id.
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{}))
	})); got != "lama,baru,saldo,thr" {
		t.Fatalf("userRW company-wide = %s", got)
	}
	var seen []string
	cursor := ""
	for page := 1; page <= 3; page++ {
		r, err := h.ListGLSetups(both, req(&payrollv1.ListGLSetupsRequest{Limit: 2, Cursor: cursor}))
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range r.GetData() {
			seen = append(seen, g.GetDescription())
		}
		cursor = r.GetNextCursor()
		if (page < 3 && (cursor == "" || len(r.GetData()) != 2)) || (page == 3 && (cursor != "" || len(r.GetData()) != 1)) {
			t.Fatalf("page %d: %d rows, next %q", page, len(r.GetData()), cursor)
		}
	}
	if join(seen) != "lama,baru,saldo,thr,jkt" {
		t.Fatalf("pages = %s", join(seen))
	}
	// A page that ends exactly at the last row has no next cursor.
	if r, err := h.ListGLSetups(both, req(&payrollv1.ListGLSetupsRequest{Limit: 5})); err != nil || len(r.GetData()) != 5 || r.GetNextCursor() != "" {
		t.Fatalf("exact page: %v %v", r, err)
	}
	if _, err := h.ListGLSetups(rw, req(&payrollv1.ListGLSetupsRequest{Cursor: "abc"})); code(err) != apperr.CodeValidation {
		t.Fatalf("bad cursor: %v", err)
	}
	// Out of scope: company the caller has no scope in, or a division outside the scope = PERMISSION_DENIED.
	if _, err := h.ListGLSetups(rw, &payrollv1.ListGLSetupsRequest{CompanyId: 2}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("company 2: %v", err)
	}
	if _, err := h.ListGLSetups(jkt, req(&payrollv1.ListGLSetupsRequest{Division: "SOLO"})); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	if _, err := h.ListGLSetups(ctxFor(t, userRW), req(&payrollv1.ListGLSetupsRequest{})); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no gl permission: %v", err)
	}
	if got := join(list(func() (*payrollv1.ListGLSetupsResponse, error) {
		return h.ListGLSetups(jkt, req(&payrollv1.ListGLSetupsRequest{}))
	})); got != "jkt" {
		t.Fatalf("userJkt company-wide = %s", got)
	}

	// Group map: order (division, level, dept), cursor = that triple; dept NULL = "" sorts first.
	type row struct{ div, level, dept, group string }
	maps := func(user string, div string, limit int32) (out []row, pages int) {
		cursor := ""
		for {
			pages++
			c := rw
			if user == "both" {
				c = both
			}
			r, err := h.ListGLGroupMaps(c, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Division: div, Limit: limit, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			for _, g := range r.GetData() {
				if strings.HasPrefix(g.GetLevel(), "ZL ") {
					out = append(out, row{g.GetDivision(), g.GetLevel(), g.GetDeptCode(), g.GetGlGroup()})
				}
			}
			if cursor = r.GetNextCursor(); cursor == "" {
				return out, pages
			}
			if pages > 1000 {
				t.Fatal("cursor does not advance")
			}
		}
	}
	got, pages := maps("both", "", 1)
	want := []row{{"JAKARTA", "ZL A", "", "ZLG4"}, {"SOLO", "ZL A", "", "ZLG1"}, {"SOLO", "ZL A", "HRMC", "ZLG2"}, {"SOLO", "ZL B", "", "ZLG3"}}
	if len(got) != len(want) || pages < 4 {
		t.Fatalf("maps both = %v (%d pages)", got, pages)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("maps both[%d] = %v, want %v", i, got[i], want[i])
		}
	}
	if got, _ := maps("rw", "", 2); len(got) != 3 || got[0].div != "SOLO" {
		t.Fatalf("maps userRW = %v", got)
	}
	if got, _ := maps("both", "JAKARTA", 200); len(got) != 1 || got[0].group != "ZLG4" {
		t.Fatalf("maps JAKARTA = %v", got)
	}
	if _, err := h.ListGLGroupMaps(rw, &payrollv1.ListGLGroupMapsRequest{CompanyId: 2}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("maps company 2: %v", err)
	}
	if _, err := h.ListGLGroupMaps(jkt, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Division: "SOLO"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("maps jkt asks SOLO: %v", err)
	}
	if _, err := h.ListGLGroupMaps(rw, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Cursor: "nosep"}); code(err) != apperr.CodeValidation {
		t.Fatalf("maps bad cursor: %v", err)
	}
}
