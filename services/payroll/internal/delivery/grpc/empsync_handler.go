package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/empsyncread"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Employee sync history read RPCs (D-112 (1), T188). Mapped to payroll.employee.sync.view (IAM seed 000106). Scope and RLS
// decide which runs/items are visible; nothing is written. Item values are already masked when stored: no NIK or name is
// logged here (I25).

const permEmployeeSyncView = "payroll.employee.sync.view"

func init() {
	rpcPermissions["/payroll.v1.PayrollService/ListEmployeeSyncRuns"] = permEmployeeSyncView
	rpcPermissions["/payroll.v1.PayrollService/GetEmployeeSyncRun"] = permEmployeeSyncView
}

// EmpSyncReader reads the sync history (empsyncread.Service).
type EmpSyncReader interface {
	ListRuns(ctx context.Context, f empsyncread.RunFilter) ([]empsyncread.Run, string, error)
	GetRun(ctx context.Context, f empsyncread.ItemFilter) (empsyncread.Run, []empsyncread.Item, string, error)
}

// WithEmpSync wires the sync history read RPCs (T188); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithEmpSync(r EmpSyncReader) *RunHandler {
	h.empsync = r
	return h
}

func (h *RunHandler) empSyncGuard(ctx context.Context) error {
	if h.empsync == nil {
		return fail(ctx, apperr.New(apperr.CodeInternal, "employee sync history read is not configured", nil))
	}
	if !HasPermission(ctx, permEmployeeSyncView) && !IsSuperAdmin(ctx) {
		return fail(ctx, apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permEmployeeSyncView, nil))
	}
	return nil
}

func protoSyncRun(x empsyncread.Run) *payrollv1.EmployeeSyncRun {
	return &payrollv1.EmployeeSyncRun{Id: x.ID, CompanyId: int32(x.CompanyID), Division: x.Division, HrisCompany: x.HRISCompany, RunAt: x.RunAt,
		Apply: x.Apply, Applied: x.Applied, HrisRows: x.HRISRows, PayrollRows: x.PayrollRows, OverLimit: x.OverLimit, Counts: x.Counts, Actor: x.Actor}
}

// ListEmployeeSyncRuns lists the runs of a company (newest first, keyset cursor): validation → service (scope).
func (h *RunHandler) ListEmployeeSyncRuns(ctx context.Context, r *payrollv1.ListEmployeeSyncRunsRequest) (*payrollv1.ListEmployeeSyncRunsResponse, error) {
	if err := h.empSyncGuard(ctx); err != nil {
		return nil, err
	}
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, companyBad())
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return nil, fail(ctx, distBad("limit"))
	case len(r.GetCursor()) > 100:
		return nil, fail(ctx, distBad("cursor"))
	}
	out, next, err := h.empsync.ListRuns(ctx, empsyncread.RunFilter{CompanyID: i16(r.GetCompanyId()), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListEmployeeSyncRunsResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, protoSyncRun(x))
	}
	return resp, nil
}

// GetEmployeeSyncRun returns one run with a page of its items: validation → service (scope).
func (h *RunHandler) GetEmployeeSyncRun(ctx context.Context, r *payrollv1.GetEmployeeSyncRunRequest) (*payrollv1.GetEmployeeSyncRunResponse, error) {
	if err := h.empSyncGuard(ctx); err != nil {
		return nil, err
	}
	switch {
	case r.GetId() <= 0:
		return nil, fail(ctx, distBad("id"))
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, companyBad())
	case len(r.GetCategory()) > 40:
		return nil, fail(ctx, distBad("category"))
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return nil, fail(ctx, distBad("limit"))
	case len(r.GetCursor()) > 100:
		return nil, fail(ctx, distBad("cursor"))
	}
	head, items, next, err := h.empsync.GetRun(ctx, empsyncread.ItemFilter{ID: r.GetId(), CompanyID: i16(r.GetCompanyId()),
		Category: r.GetCategory(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.GetEmployeeSyncRunResponse{Base: ok("OK"), Run: protoSyncRun(head), NextCursor: next}
	for _, x := range items {
		resp.Items = append(resp.Items, &payrollv1.EmployeeSyncItem{Id: x.ID, Division: x.Division, Category: x.Category, Nik: x.NIK,
			Field: x.Field, OldValue: x.Old, NewValue: x.New, Note: x.Note})
	}
	return resp, nil
}
