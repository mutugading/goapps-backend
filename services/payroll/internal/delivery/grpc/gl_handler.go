package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// GL read RPCs (D-97, T124–T127). Every RPC is mapped to payroll.report.data.view (interceptor) and additionally needs
// payroll.gl.export.execute in the handler; the ones carrying nominals also need payroll.salary.amount.view. There is
// no masked variant: a missing permission is PERMISSION_DENIED.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"PreviewGLJournal"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// GLReader reads the GL journal and setup (report.Service).
type GLReader interface {
	PreviewGL(ctx context.Context, q report.Query) (report.GLPreview, error)
}

// WithGL wires the GL read RPCs (T125); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithGL(r GLReader) *RunHandler {
	h.gl = r
	return h
}

// requireGL checks payroll.gl.export.execute and, with amounts, payroll.salary.amount.view (D-97 (2)).
func requireGL(ctx context.Context, amounts bool) error {
	if amounts && !canSeeAmounts(ctx) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permSalaryAmount, nil)
	}
	if !HasPermission(ctx, permGLExport) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permGLExport, nil)
	}
	return nil
}

// validatePreviewGL repeats the proto rules (ValidationInterceptor) so the handler is safe on its own.
func validatePreviewGL(r *payrollv1.PreviewGLJournalRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: "company_id"})
	case r.GetYymm() < 190001 || r.GetYymm() > 999912 || r.GetYymm()%100 < 1 || r.GetYymm()%100 > 12:
		return apperr.New(apperr.CodeValidation, "yymm tidak valid (YYYYMM)", map[string]string{keyField: "yymm"})
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return apperr.New(apperr.CodeValidation, "division wajib diisi (maks 30)", map[string]string{keyField: keyDivision})
	}
	return nil
}

// PreviewGLJournal returns the GAJI journal of an APPROVED/CLOSED period as JSON (D-97 (3)(4)): rows and totals, or the
// problems with their NIK when the journal cannot be built (still OK). Nothing is stored except the audit row; the
// problems are never logged. Order: permissions → validation → scope → service.
func (h *RunHandler) PreviewGLJournal(ctx context.Context, r *payrollv1.PreviewGLJournalRequest) (*payrollv1.PreviewGLJournalResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, true); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validatePreviewGL(r); err != nil {
		return nil, fail(ctx, err)
	}
	company := i16(r.GetCompanyId())
	if err := run.InScope(ctx, company, r.GetDivision()); err != nil {
		return nil, fail(ctx, err)
	}
	q := report.Query{CompanyID: company, YYMM: int(r.GetYymm()), Division: r.GetDivision(), IP: caller(ctx).IP}
	p, err := h.gl.PreviewGL(ctx, q)
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return previewResponse(p), nil
}

func previewResponse(p report.GLPreview) *payrollv1.PreviewGLJournalResponse {
	resp := &payrollv1.PreviewGLJournalResponse{Base: ok("OK")}
	for _, pr := range p.Problems {
		resp.Problems = append(resp.Problems, &payrollv1.GLProblem{Code: pr.Code, Nik: pr.NIK, Detail: pr.Detail})
	}
	if len(p.Problems) > 0 {
		resp.Base = ok("jurnal GL tidak valid")
		return resp
	}
	j := p.Journal
	resp.Rows = make([]*payrollv1.GLJournalRow, 0, len(j.Rows))
	for _, r := range j.Rows {
		resp.Rows = append(resp.Rows, &payrollv1.GLJournalRow{Dept: r.Dept, Status: r.Group, Group: r.Group, CostGroup: r.MGTMB(),
			Main: r.Main, Sub: r.Sub, Drcr: r.DrCr, Desc: r.Desc, Fc: r.FC.StringFixed(2), Lc: r.LC.StringFixed(2)})
	}
	for _, a := range j.AccountTotals() {
		resp.AccountTotals = append(resp.AccountTotals, &payrollv1.GLAccountTotal{Main: a.Main, Sub: a.Sub, Drcr: a.DrCr,
			Fc: a.FC.StringFixed(2), Rows: int32(a.Rows)}) //nolint:gosec // bounded by journal rows
	}
	resp.Debit, resp.Credit = j.Debit.StringFixed(2), j.Credit.StringFixed(2)
	resp.LcDebit, resp.LcCredit = j.LCDebit.StringFixed(2), j.LCCredit.StringFixed(2)
	resp.NetPay = j.NetPay.StringFixed(2)
	resp.NikCount = int32(j.NIKCount) //nolint:gosec // bounded by employees
	resp.Rate = j.Rate.String()
	return resp
}
