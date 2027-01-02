package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/empsyncread"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeEmpSync struct {
	calls int
	rf    empsyncread.RunFilter
	itf   empsyncread.ItemFilter
	runs  []empsyncread.Run
	items []empsyncread.Item
	next  string
	err   error
}

func (f *fakeEmpSync) ListRuns(_ context.Context, rf empsyncread.RunFilter) ([]empsyncread.Run, string, error) {
	f.calls++
	f.rf = rf
	return f.runs, f.next, f.err
}

func (f *fakeEmpSync) GetRun(_ context.Context, itf empsyncread.ItemFilter) (empsyncread.Run, []empsyncread.Item, string, error) {
	f.calls++
	f.itf = itf
	var r empsyncread.Run
	if len(f.runs) > 0 {
		r = f.runs[0]
	}
	return r, f.items, f.next, f.err
}

func TestEmployeeSync_Mapped(t *testing.T) {
	for _, m := range []string{"ListEmployeeSyncRuns", "GetEmployeeSyncRun"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != "payroll.employee.sync.view" {
			t.Fatalf("%s mapped to %q", m, p)
		}
	}
}

func TestEmployeeSync_Rejects(t *testing.T) {
	f := &fakeEmpSync{}
	h := (&RunHandler{}).WithEmpSync(f)
	ctx := glCtx(t, permEmployeeSyncView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	long := func(n int) string { return string(make([]byte, n)) }
	_, e1 := h.ListEmployeeSyncRuns(glCtx(t, permReportView), &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1})
	_, e2 := h.ListEmployeeSyncRuns(ctx, &payrollv1.ListEmployeeSyncRunsRequest{})
	_, e3 := h.ListEmployeeSyncRuns(ctx, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1, Limit: 201})
	_, e4 := h.ListEmployeeSyncRuns(ctx, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1, Cursor: long(101)})
	_, e5 := h.GetEmployeeSyncRun(glCtx(t, permReportView), &payrollv1.GetEmployeeSyncRunRequest{Id: 1, CompanyId: 1})
	_, e6 := h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{CompanyId: 1})
	_, e7 := h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{Id: 1})
	_, e8 := h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{Id: 1, CompanyId: 1, Category: long(41)})
	_, e9 := h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{Id: 1, CompanyId: 1, Limit: -1})
	for name, c := range map[string]struct {
		err  error
		want apperr.Code
	}{
		"list no permission": {e1, apperr.CodePermissionDenied}, "list no company": {e2, apperr.CodeValidation},
		"list bad limit": {e3, apperr.CodeValidation}, "list long cursor": {e4, apperr.CodeValidation},
		"get no permission": {e5, apperr.CodePermissionDenied}, "get no id": {e6, apperr.CodeValidation},
		"get no company": {e7, apperr.CodeValidation}, "get long category": {e8, apperr.CodeValidation}, "get bad limit": {e9, apperr.CodeValidation},
	} {
		if code(c.err) != c.want {
			t.Errorf("%s: %v", name, c.err)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	if _, err := (&RunHandler{}).ListEmployeeSyncRuns(ctx, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1}); code(err) != apperr.CodeInternal {
		t.Fatalf("not configured: %v", err)
	}
}

func TestEmployeeSync_Map(t *testing.T) {
	run := empsyncread.Run{ID: 7, CompanyID: 1, Division: "SOLO", HRISCompany: "MGT", RunAt: "2027-01-02T03:04:05Z", Apply: true, Applied: true,
		HRISRows: 10, PayrollRows: 9, OverLimit: false, Counts: map[string]int32{"UPDATE": 2}, Actor: "SYNC_HRIS"}
	f := &fakeEmpSync{next: "5", runs: []empsyncread.Run{run}, items: []empsyncread.Item{{ID: 3, Division: "SOLO", Category: "UPDATE", NIK: "S1", Field: "ktp", Old: "", New: "***", Note: "n"}}}
	h := (&RunHandler{}).WithEmpSync(f)
	ctx := glCtx(t, permEmployeeSyncView)
	l, err := h.ListEmployeeSyncRuns(ctx, &payrollv1.ListEmployeeSyncRunsRequest{CompanyId: 1, Limit: 5, Cursor: "20"})
	if err != nil || len(l.GetData()) != 1 || l.GetNextCursor() != "5" {
		t.Fatalf("list: %v %v", l, err)
	}
	if f.rf.CompanyID != 1 || f.rf.Limit != 5 || f.rf.Cursor != "20" {
		t.Fatalf("filter %+v", f.rf)
	}
	if x := l.GetData()[0]; x.GetId() != 7 || x.GetCompanyId() != 1 || x.GetDivision() != "SOLO" || x.GetHrisCompany() != "MGT" || !x.GetApply() ||
		!x.GetApplied() || x.GetHrisRows() != 10 || x.GetPayrollRows() != 9 || x.GetCounts()["UPDATE"] != 2 || x.GetActor() != "SYNC_HRIS" || x.GetRunAt() == "" {
		t.Fatalf("run %v", x)
	}
	g, err := h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{Id: 7, CompanyId: 1, Category: "UPDATE", Limit: 3, Cursor: "2"})
	if err != nil || g.GetRun().GetId() != 7 || len(g.GetItems()) != 1 || g.GetNextCursor() != "5" {
		t.Fatalf("get: %v %v", g, err)
	}
	if f.itf.ID != 7 || f.itf.CompanyID != 1 || f.itf.Category != "UPDATE" || f.itf.Limit != 3 || f.itf.Cursor != "2" {
		t.Fatalf("item filter %+v", f.itf)
	}
	if x := g.GetItems()[0]; x.GetId() != 3 || x.GetNik() != "S1" || x.GetField() != "ktp" || x.GetNewValue() != "***" || x.GetCategory() != "UPDATE" || x.GetNote() != "n" {
		t.Fatalf("item %v", x)
	}
	// a service error surfaces.
	f.err = apperr.New(apperr.CodeNotFound, "x", nil)
	if _, err = h.GetEmployeeSyncRun(ctx, &payrollv1.GetEmployeeSyncRunRequest{Id: 9, CompanyId: 1}); err == nil {
		t.Fatal("service error must surface")
	}
}
