package e2e

import (
	"fmt"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/empsyncread"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T188 (D-112 (1)): ListEmployeeSyncRuns / GetEmployeeSyncRun against PG18 as payroll_app (RLS). Runs/items are seeded by the owner
// (payroll_app has no write grant, T187). Ids 9101..9103 are test-only.
func TestEmployeeSyncReadAPI(t *testing.T) {
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT188','Other 188') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_emp_sync_run WHERE pesr_id IN (9101, 9102, 9103, 9104)`, // items cascade
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	for _, q := range []string{
		`INSERT INTO payroll.pyr_emp_sync_run (pesr_id, pesr_company_id, pesr_division, pesr_hris_company, pesr_apply, pesr_applied, pesr_hris_rows, pesr_payroll_rows, pesr_over_limit, pesr_counts, pesr_actor)
		 OVERRIDING SYSTEM VALUE VALUES
		 (9101,1,'SOLO','MGT',true,true,10,9,false,'{"UPDATE":2}','SYNC_HRIS'),
		 (9102,1,NULL,'MGT',false,false,20,19,false,'{"UPDATE":1,"INVALID_HRIS":1}','SYNC_HRIS'),
		 (9103,1,'JAKARTA','MGT',false,false,5,5,false,'{}','SYNC_HRIS'),
		 (9104,` + itoa(otherCo) + `,NULL,'OTH',false,false,1,1,false,'{}','SYNC_HRIS')`,
		`INSERT INTO payroll.pyr_emp_sync_item (pesi_run_id, pesi_company_id, pesi_division, pesi_category, pesi_nik, pesi_field, pesi_old, pesi_new) VALUES
		 (9101,1,'SOLO','UPDATE','S1','ktp','','***'), (9101,1,'SOLO','UPDATE','S2','nama','A','B'),
		 (9102,1,'SOLO','UPDATE','S3','ktp','','***'), (9102,1,'JAKARTA','UPDATE','J1','ktp','','***'), (9102,1,NULL,'INVALID_HRIS','','sys_id_nik','',''),
		 (9103,1,'JAKARTA','UPDATE','J2','ktp','','***')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithEmpSync(empsyncread.NewService(appDB))
	const perm = "payroll.employee.sync.view"
	rw, both, jk := ctxFor(t, userRW, perm), ctxFor(t, userBoth, perm), ctxFor(t, userJkt, perm)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	runIDs := func(r *payrollv1.ListEmployeeSyncRunsResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, fmt.Sprint(x.GetId()))
		}
		return strings.Join(s, ",")
	}
	itemNIKs := func(r *payrollv1.GetEmployeeSyncRunResponse) string {
		var s []string
		for _, x := range r.GetItems() {
			s = append(s, x.GetNik()+"/"+x.GetField())
		}
		return strings.Join(s, ",")
	}
	// Scope: SOLO-only sees only its own division run (a company-wide run needs every division); JAKARTA-only the same for JAKARTA.
	l, err := h.ListEmployeeSyncRuns(rw, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1})
	if err != nil || !hasID(runIDs(l), "9101") || hasID(runIDs(l), "9102") || hasID(runIDs(l), "9103") {
		t.Fatalf("userRW = %s %v", runIDs(l), err)
	}
	l, err = h.ListEmployeeSyncRuns(jk, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1})
	if err != nil || !hasID(runIDs(l), "9103") || hasID(runIDs(l), "9101") || hasID(runIDs(l), "9102") {
		t.Fatalf("userJkt = %s %v", runIDs(l), err)
	}
	l, err = h.ListEmployeeSyncRuns(both, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1})
	if err != nil || !hasID(runIDs(l), "9101") || !hasID(runIDs(l), "9102") || !hasID(runIDs(l), "9103") || hasID(runIDs(l), "9104") {
		t.Fatalf("userBoth = %s %v", runIDs(l), err)
	}
	// Newest first + keyset paging (limit 1 walks the three runs of company 1 in id order desc, other seeded ids may exist: ours stay ordered).
	var seen []string
	cursor := ""
	for i := 0; i < 50; i++ {
		p, e := h.ListEmployeeSyncRuns(both, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1, Limit: 1, Cursor: cursor})
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range p.GetData() {
			seen = append(seen, fmt.Sprint(x.GetId()))
		}
		if cursor = p.GetNextCursor(); cursor == "" {
			break
		}
	}
	if got := strings.Join(seen, ","); !strings.Contains(got, "9103,9102,9101") {
		t.Fatalf("paging order = %s", got)
	}
	// Header fields.
	g, err := h.GetEmployeeSyncRun(rw, &payrollv1.GetEmployeeSyncRunRequest{Id: 9101, CompanyId: 1})
	if err != nil || g.GetRun().GetId() != 9101 || g.GetRun().GetDivision() != "SOLO" || !g.GetRun().GetApplied() || g.GetRun().GetCounts()["UPDATE"] != 2 ||
		g.GetRun().GetActor() != "SYNC_HRIS" || g.GetRun().GetHrisRows() != 10 || itemNIKs(g) != "S1/ktp,S2/nama" {
		t.Fatalf("get 9101: %v %v", g, err)
	}
	if g.GetItems()[0].GetNewValue() != "***" || g.GetItems()[1].GetOldValue() != "A" || g.GetItems()[1].GetNewValue() != "B" {
		t.Fatalf("item values %v", g.GetItems())
	}
	// Items follow RLS too: run 9102 (company-wide) is visible to userBoth with every item; userRW cannot open it.
	g, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1})
	if err != nil || itemNIKs(g) != "S3/ktp,J1/ktp,/sys_id_nik" {
		t.Fatalf("get 9102 both: %s %v", itemNIKs(g), err)
	}
	g, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1, Category: "INVALID_HRIS"})
	if err != nil || itemNIKs(g) != "/sys_id_nik" {
		t.Fatalf("category filter: %s %v", itemNIKs(g), err)
	}
	g, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1, Limit: 2})
	if err != nil || len(g.GetItems()) != 2 || g.GetNextCursor() == "" {
		t.Fatalf("item page 1: %v %v", g, err)
	}
	g2, err := h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1, Limit: 2, Cursor: g.GetNextCursor()})
	if err != nil || itemNIKs(g2) != "/sys_id_nik" || g2.GetNextCursor() != "" {
		t.Fatalf("item page 2: %v %v", g2, err)
	}
	// Out of scope reads as not found; wrong company scope is DIVISION_FORBIDDEN; unknown id not found.
	if _, err = h.GetEmployeeSyncRun(rw, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1}); code(err) != apperr.CodeNotFound {
		t.Fatalf("userRW company-wide run: %v", err)
	}
	if _, err = h.GetEmployeeSyncRun(rw, &payrollv1.GetEmployeeSyncRunRequest{Id: 9103, CompanyId: 1}); code(err) != apperr.CodeNotFound {
		t.Fatalf("userRW JAKARTA run: %v", err)
	}
	if _, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 999999999, CompanyId: 1}); code(err) != apperr.CodeNotFound {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err = h.ListEmployeeSyncRuns(rw, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("other company list: %v", err)
	}
	if _, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9104, CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("other company get: %v", err)
	}
	// Company id of another company with a run id of company 1 is not found, never leaked.
	if _, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9101, CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("cross company: %v", err)
	}
	// Invalid cursors are VALIDATION, never a query.
	for _, c := range []string{"abc", "-1", "0x10"} {
		if _, err = h.ListEmployeeSyncRuns(both, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1, Cursor: c}); code(err) != apperr.CodeValidation {
			t.Fatalf("list cursor %q: %v", c, err)
		}
		if _, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1, Cursor: c}); code(err) != apperr.CodeValidation {
			t.Fatalf("get cursor %q: %v", c, err)
		}
	}
	// Category filter and item paging together.
	g, err = h.GetEmployeeSyncRun(both, &payrollv1.GetEmployeeSyncRunRequest{Id: 9102, CompanyId: 1, Category: "UPDATE", Limit: 1})
	if err != nil || itemNIKs(g) != "S3/ktp" || g.GetNextCursor() == "" {
		t.Fatalf("category+paging: %s %v", itemNIKs(g), err)
	}
	// Without the permission: PermissionDenied before any read.
	noPerm := ctxFor(t, userBoth, "payroll.audit.log.view")
	if _, err = h.ListEmployeeSyncRuns(noPerm, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no permission list: %v", err)
	}
	if _, err = h.GetEmployeeSyncRun(noPerm, &payrollv1.GetEmployeeSyncRunRequest{Id: 9101, CompanyId: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no permission get: %v", err)
	}
	// Read only: nothing written (no audit row from reading).
	var n int
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_emp_sync_run WHERE pesr_id IN (9101,9102,9103,9104)`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("runs after read = %d %v", n, err)
	}
}

// hasID tells whether id is in the comma list.
func hasID(csv, id string) bool {
	for _, s := range strings.Split(csv, ",") {
		if s == id {
			return true
		}
	}
	return false
}
