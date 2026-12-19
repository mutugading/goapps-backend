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

// glExportYYMM keeps the T127 runs apart from the other GL tests (period 2047-01, SOLO and JAKARTA).
const glExportYYMM = 204701

// T127 (D-97 (2)(5)): ListFxRates + ListGLExports against PG18 as payroll_app. Rates use the synthetic pair ZXA->ZXB so the
// rates of the other tests are untouched; exports are inserted for own runs with fixed generated_at values.
func TestGLListAPI_FxAndExports(t *testing.T) {
	seedReportRun(t, glExportYYMM, "APPROVED")
	y := itoa(glExportYYMM)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_fx_rate (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type, pfr_rate, pfr_source) VALUES
		 ('2047-01-01','ZXA','ZXB','BOOK',0.000055561729,'TEST'),('2047-01-02','ZXA','ZXB','BOOK',0.5,'TEST'),
		 ('2047-01-03','ZXA','ZXB','BOOK',123456789012.123456789012,'TEST'),('2047-01-03','ZXA','ZXB','TAX',0.000100000001,'TEST'),
		 ('2047-01-03','ZXA','ZXC','BOOK',2,'TEST') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
		 VALUES (1,` + y + `,'JAKARTA','2046-12-26','2047-01-25','APPROVED')`,
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 VALUES (1,` + y + `,'JAKARTA','{1}','gle-jkt-` + y + `',true)`,
		`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 SELECT 1,` + y + `,'JAKARTA','2047-01-26',1,pas_snapshot_id,'ACTIVE','ENGINE' FROM payroll.pyr_att_snapshot WHERE pas_checksum='gle-jkt-` + y + `'`,
		// SOLO: PREVIEW (oldest), FINAL, PREVIEW (newest). JAKARTA: one PREVIEW in between. Same generated_at on two rows
		// exercises the (generated_at, id) tie-break.
		`INSERT INTO payroll.pyr_gl_export (pge_run_id, pge_journal_type, pge_status, pge_row_count, pge_total_debit, pge_total_credit, pge_file_sha256,
		   pge_generated_by, pge_generated_at)
		 SELECT pr_id,'GAJI','PREVIEW',10,1000.5,1000.5,'sha-solo-1','zuser',TIMESTAMPTZ '2047-01-10 01:00:00+00' FROM payroll.pyr_run WHERE pr_yymm=` + y + ` AND pr_division='SOLO'
		 UNION ALL SELECT pr_id,'GAJI','FINAL',12,2000,2000,'sha-solo-2','zuser',TIMESTAMPTZ '2047-01-11 01:00:00.123456+00' FROM payroll.pyr_run WHERE pr_yymm=` + y + ` AND pr_division='SOLO'
		 UNION ALL SELECT pr_id,'GAJI','PREVIEW',14,3000.25,3000.25,'sha-jkt-1','zuser',TIMESTAMPTZ '2047-01-11 01:00:00.123456+00' FROM payroll.pyr_run WHERE pr_yymm=` + y + ` AND pr_division='JAKARTA'
		 UNION ALL SELECT pr_id,'GAJI','PREVIEW',16,4000,4000,'sha-solo-3','zuser',TIMESTAMPTZ '2047-01-12 01:00:00+00' FROM payroll.pyr_run WHERE pr_yymm=` + y + ` AND pr_division='SOLO'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(report.NewService(appDB, auditinfra.NewWriter()))
	const permGL, permAmt = "payroll.gl.export.execute", "payroll.salary.amount.view"
	rw, both, jkt := ctxFor(t, userRW, permGL, permAmt), ctxFor(t, userBoth, permGL, permAmt), ctxFor(t, userJkt, permGL, permAmt)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }

	// FX: global, newest date first, full precision (no rounding to 2 or 8 decimals), filters.
	fx := func(r *payrollv1.ListFxRatesRequest) *payrollv1.ListFxRatesResponse {
		t.Helper()
		r.FromCcy, r.ToCcy = "ZXA", "ZXB"
		resp, err := h.ListFxRates(rw, r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	all := fx(&payrollv1.ListFxRatesRequest{})
	var got []string
	for _, d := range all.GetData() {
		got = append(got, d.GetRateDate()+" "+d.GetRateType()+" "+d.GetRate())
	}
	if strings.Join(got, ";") != "2047-01-03 TAX 0.000100000001;2047-01-03 BOOK 123456789012.123456789012;2047-01-02 BOOK 0.5;2047-01-01 BOOK 0.000055561729" {
		t.Fatalf("fx order/precision = %v", got)
	}
	if d := all.GetData()[3]; d.GetFromCcy() != "ZXA" || d.GetToCcy() != "ZXB" || d.GetSource() != "TEST" {
		t.Fatalf("fx row %v", d)
	}
	if r := fx(&payrollv1.ListFxRatesRequest{RateType: "BOOK"}); len(r.GetData()) != 3 {
		t.Fatalf("fx BOOK = %d", len(r.GetData()))
	}
	if r := fx(&payrollv1.ListFxRatesRequest{DateFrom: "2047-01-02", DateTo: "2047-01-02"}); len(r.GetData()) != 1 || r.GetData()[0].GetRate() != "0.5" {
		t.Fatalf("fx date range = %v", r)
	}
	if r, err := h.ListFxRates(rw, &payrollv1.ListFxRatesRequest{FromCcy: "ZXA", DateFrom: "2047-01-03", DateTo: "2047-01-03"}); err != nil || len(r.GetData()) != 3 {
		t.Fatalf("fx any to_ccy: %v %v", r, err)
	}
	// Pages of 1 follow the (date, from, to, type) keyset without gap or duplicate; the last page has no cursor.
	var paged []string
	cursor := ""
	for page := 1; ; page++ {
		r := fx(&payrollv1.ListFxRatesRequest{Limit: 1, Cursor: cursor})
		for _, d := range r.GetData() {
			paged = append(paged, d.GetRateDate()+" "+d.GetRateType())
		}
		if cursor = r.GetNextCursor(); cursor == "" {
			break
		}
		if page > 10 {
			t.Fatal("fx cursor does not advance")
		}
	}
	if strings.Join(paged, ";") != "2047-01-03 TAX;2047-01-03 BOOK;2047-01-02 BOOK;2047-01-01 BOOK" {
		t.Fatalf("fx pages = %v", paged)
	}
	if _, err := h.ListFxRates(rw, &payrollv1.ListFxRatesRequest{Cursor: "garbage"}); code(err) != apperr.CodeValidation {
		t.Fatalf("fx bad cursor: %v", err)
	}
	if _, err := h.ListFxRates(rw, &payrollv1.ListFxRatesRequest{DateFrom: "2047-02-30"}); code(err) != apperr.CodeValidation {
		t.Fatalf("fx bad date: %v", err)
	}
	if _, err := h.ListFxRates(ctxFor(t, userRW), &payrollv1.ListFxRatesRequest{}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("fx no gl permission: %v", err)
	}

	// Exports: only the own runs (yymm filter), newest generated_at first, PREVIEW + FINAL both listed, join columns.
	ex := func(ctx context.Context, r *payrollv1.ListGLExportsRequest) *payrollv1.ListGLExportsResponse {
		t.Helper()
		r.Yymm = glExportYYMM
		resp, err := h.ListGLExports(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	sha := func(r *payrollv1.ListGLExportsResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, x.GetFileSha256())
		}
		return strings.Join(s, ",")
	}
	if s := sha(ex(rw, &payrollv1.ListGLExportsRequest{})); s != "sha-solo-3,sha-solo-2,sha-solo-1" {
		t.Fatalf("userRW exports = %s", s)
	}
	r := ex(both, &payrollv1.ListGLExportsRequest{})
	if s := sha(r); s != "sha-solo-3,sha-jkt-1,sha-solo-2,sha-solo-1" && s != "sha-solo-3,sha-solo-2,sha-jkt-1,sha-solo-1" {
		t.Fatalf("userBoth exports = %s", s)
	}
	last := r.GetData()[3]
	if last.GetCompanyId() != 1 || last.GetYymm() != glExportYYMM || last.GetDivision() != "SOLO" || last.GetJournalType() != "GAJI" || last.GetStatus() != "PREVIEW" ||
		last.GetRowCount() != 10 || last.GetTotalDebit() != "1000.50" || last.GetTotalCredit() != "1000.50" || last.GetGeneratedBy() != "zuser" ||
		last.GetGeneratedAt() != "2047-01-10T01:00:00Z" || last.GetRunId() == 0 || last.GetId() == 0 {
		t.Fatalf("export row %v", last)
	}
	if s := sha(ex(both, &payrollv1.ListGLExportsRequest{Status: "FINAL"})); s != "sha-solo-2" {
		t.Fatalf("FINAL = %s", s)
	}
	if s := sha(ex(both, &payrollv1.ListGLExportsRequest{CompanyId: 1, Division: "JAKARTA"})); s != "sha-jkt-1" {
		t.Fatalf("JAKARTA = %s", s)
	}
	if s := sha(ex(jkt, &payrollv1.ListGLExportsRequest{})); s != "sha-jkt-1" {
		t.Fatalf("userJkt company-wide = %s", s)
	}
	// Pages of 1 across both divisions (tie on generated_at broken by id): four distinct rows, no gap.
	seen := map[string]bool{}
	cursor = ""
	for page := 1; ; page++ {
		p := ex(both, &payrollv1.ListGLExportsRequest{Limit: 1, Cursor: cursor})
		for _, x := range p.GetData() {
			if seen[x.GetFileSha256()] {
				t.Fatalf("duplicate %s", x.GetFileSha256())
			}
			seen[x.GetFileSha256()] = true
		}
		if cursor = p.GetNextCursor(); cursor == "" {
			break
		}
		if page > 10 {
			t.Fatal("export cursor does not advance")
		}
	}
	if len(seen) != 4 {
		t.Fatalf("paged %d rows, want 4", len(seen))
	}
	// Scope and permissions: outside company/division = DIVISION_FORBIDDEN; amount permission is required.
	if _, err := h.ListGLExports(rw, &payrollv1.ListGLExportsRequest{CompanyId: 2}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("company 2: %v", err)
	}
	if _, err := h.ListGLExports(jkt, &payrollv1.ListGLExportsRequest{CompanyId: 1, Division: "SOLO"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	if _, err := h.ListGLExports(ctxFor(t, userRW, permGL), &payrollv1.ListGLExportsRequest{}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no amount permission: %v", err)
	}
	if _, err := h.ListGLExports(ctxFor(t, userRW, permAmt), &payrollv1.ListGLExportsRequest{}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no gl permission: %v", err)
	}
	if _, err := h.ListGLExports(rw, &payrollv1.ListGLExportsRequest{Cursor: "abc"}); code(err) != apperr.CodeValidation {
		t.Fatalf("export bad cursor: %v", err)
	}
}
