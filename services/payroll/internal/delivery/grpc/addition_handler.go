package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/addition"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Addition read RPC (D-104 (2)(5), T157). Mapped to payroll.report.data.view. Amounts of the rows and the totals (and the free-text remarks, which may embed nominals) are "***"
// without payroll.salary.amount.view. Company, period and division are required; scope and RLS decide what is visible.

func init() {
	rpcPermissions["/payroll.v1.PayrollService/ListAdditions"] = permReportView
}

// AdditionReader reads additions (addition.Service).
type AdditionReader interface {
	List(ctx context.Context, f addition.Filter) ([]addition.Addition, []addition.Total, string, error)
}

// WithAddition wires the addition read RPC (T157); without it ListAdditions answers INTERNAL "not configured".
func (h *RunHandler) WithAddition(a AdditionReader) *RunHandler {
	h.addition = a
	return h
}

// ListAdditions lists the additions of a period and division: validation → service (scope).
func (h *RunHandler) ListAdditions(ctx context.Context, r *payrollv1.ListAdditionsRequest) (*payrollv1.ListAdditionsResponse, error) {
	if h.addition == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "addition read is not configured", nil))
	}
	if err := validateListAdditions(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, totals, next, err := h.addition.List(ctx, addition.Filter{CompanyID: i16(r.GetCompanyId()), YYMM: int(r.GetYymm()),
		Division: r.GetDivision(), NIK: r.GetNik(), Type: r.GetType(), ComponentID: int(r.GetComponentId()), Source: r.GetSource(),
		Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	see := canSeeAmounts(ctx)
	resp := &payrollv1.ListAdditionsResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, &payrollv1.Addition{Yymm: x.YYMM, Nik: x.NIK, Nama: x.Nama, Division: x.Division, Type: x.Type,
			ComponentId: x.ComponentID, ComponentName: x.ComponentName, Amount: mask(see, x.Amount), Remarks: maskText(see, x.Remarks),
			Source: x.Source, Generated: x.Generated, CreatedBy: x.CreatedBy, CreatedAt: x.CreatedAt})
	}
	for _, t := range totals {
		resp.Totals = append(resp.Totals, &payrollv1.AdditionTotal{Type: t.Type, ComponentId: t.ComponentID, ComponentName: t.ComponentName,
			Count: t.Count, Total: mask(see, t.Total)})
	}
	return resp, nil
}

// validateListAdditions repeats the proto rules.
func validateListAdditions(r *payrollv1.ListAdditionsRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return companyBad()
	case r.GetYymm() < 190001 || r.GetYymm() > 999912:
		return distBad("yymm")
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return distBad(keyDivision)
	case len(r.GetNik()) > 15:
		return distBad("nik")
	}
	return validateAdditionFilters(r)
}

func validateAdditionFilters(r *payrollv1.ListAdditionsRequest) error {
	switch {
	case r.GetType() != "" && r.GetType() != "T" && r.GetType() != "P":
		return distBad("type")
	case r.GetComponentId() < 0:
		return distBad("component_id")
	case !validAdditionSource(r.GetSource()):
		return distBad("source")
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return distBad("limit")
	case len(r.GetCursor()) > 100:
		return distBad("cursor")
	}
	return nil
}

func validAdditionSource(v string) bool {
	switch v {
	case "", "MANUAL", "UPLOAD", "LOAN", "MIGRASI":
		return true
	}
	return false
}
