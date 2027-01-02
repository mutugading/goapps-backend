package grpc

import (
	"context"
	"time"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Bank report text per division RPCs (D-121, T216): ListReportDivisions needs payroll.master.company.view,
// UpsertReportDivision payroll.master.company.update (both existing, PAYROLL_ADMIN has them, D-119). The permission is
// mapped for the interceptor and checked again here. Order: permission → validation → service (scope, RLS, audit). No
// salary nominals, so no salary.amount.view.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	rpcPermissions[svc+"ListReportDivisions"] = permCompanyView
	rpcPermissions[svc+"UpsertReportDivision"] = permCompanyUpdate
}

// ReportDivisionService is the application side of the bank text RPCs (report.Service).
type ReportDivisionService interface {
	ListReportDivisions(ctx context.Context, companyID int16) ([]report.DivisionText, error)
	UpsertReportDivision(ctx context.Context, in report.DivisionText, ip string) (report.DivisionText, error)
}

// WithReportDivisions wires the bank text RPCs; without it they answer INTERNAL "not configured".
func (h *RunHandler) WithReportDivisions(s ReportDivisionService) *RunHandler {
	h.reportDiv = s
	return h
}

func (h *RunHandler) requireReportDivision(ctx context.Context, perm string) error {
	if h.reportDiv == nil {
		return apperr.New(apperr.CodeInternal, "report division is not configured", nil)
	}
	if !HasPermission(ctx, perm) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+perm, nil)
	}
	return nil
}

func reportDivisionPB(r report.DivisionText) *payrollv1.ReportDivision {
	return &payrollv1.ReportDivision{CompanyId: int32(r.CompanyID), Division: r.Division, BankBranch: r.BankBranch,
		EscrowAccount: r.EscrowAccount, Signer1Name: r.Signer1Name, Signer1Title: r.Signer1Title,
		Signer2Name: r.Signer2Name, Signer2Title: r.Signer2Title, UpdatedBy: r.UpdatedBy,
		UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339)}
}

// ListReportDivisions lists the bank text rows of a company for the divisions in the caller's scope.
func (h *RunHandler) ListReportDivisions(ctx context.Context, r *payrollv1.ListReportDivisionsRequest) (*payrollv1.ListReportDivisionsResponse, error) {
	if err := h.requireReportDivision(ctx, permCompanyView); err != nil {
		return nil, fail(ctx, err)
	}
	if err := badCalendarCompany(r.GetCompanyId()); err != nil {
		return nil, fail(ctx, err)
	}
	out, err := h.reportDiv.ListReportDivisions(ctx, i16(r.GetCompanyId()))
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	resp := &payrollv1.ListReportDivisionsResponse{Base: ok("OK")}
	for _, x := range out {
		resp.Data = append(resp.Data, reportDivisionPB(x))
	}
	return resp, nil
}

// UpsertReportDivision creates or replaces the bank text of (company, division); the same text again is a no-op.
func (h *RunHandler) UpsertReportDivision(ctx context.Context, r *payrollv1.UpsertReportDivisionRequest) (*payrollv1.UpsertReportDivisionResponse, error) {
	if err := h.requireReportDivision(ctx, permCompanyUpdate); err != nil {
		return nil, fail(ctx, err)
	}
	if err := badCalendarCompany(r.GetCompanyId()); err != nil {
		return nil, fail(ctx, err)
	}
	in := report.DivisionText{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(), BankBranch: r.GetBankBranch(),
		EscrowAccount: r.GetEscrowAccount(), Signer1Name: r.GetSigner1Name(), Signer1Title: r.GetSigner1Title(),
		Signer2Name: r.GetSigner2Name(), Signer2Title: r.GetSigner2Title()}
	out, err := h.reportDiv.UpsertReportDivision(ctx, in, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.UpsertReportDivisionResponse{Base: ok("teks laporan bank divisi disimpan"), Data: reportDivisionPB(out)}, nil
}
