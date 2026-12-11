package grpc

import (
	"context"
	"errors"
	"regexp"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// T030d: GET /reports/export (07§6, D-67 butir 1, D-62 butir 3/7). The workbooks are built by the same
// report.Service code as `cmd/report reco|bank`; this file only checks permission/scope/period, maps errors and
// hands the bytes out after the audit row (REPORT_EXPORT) committed. There is no masked variant (I23): the files hold
// nominals and bank accounts, so payroll.salary.amount.view is required next to payroll.report.data.view.

const (
	keyKind         = "kind"
	keyTransferDate = "transfer_date"
	kindReco        = "reco"
	kindBank        = "bank"
	keyYYMMBefore   = "yymm_before"
	keyNIK          = "nik"
)

// nikPattern is the proto pattern of ExportReportRequest.nik (non-empty case), 1 to 15 characters.
var nikPattern = regexp.MustCompile(`^[0-9A-Za-z]{1,15}$`)

// ReportExporter builds the report workbooks in memory (report.Service).
type ReportExporter interface {
	RecoFile(ctx context.Context, q report.Query, piiKey string) (report.File, error)
	BankFile(ctx context.Context, q report.Query, piiKey, bank string, transferDate time.Time, load report.TextLoader) (report.File, error)
	OvertimeFile(ctx context.Context, q report.Query, dept string) (report.File, error)
	SalaryReconFile(ctx context.Context, q report.Query, yymmBefore int) (report.File, error)
	SlipFile(ctx context.Context, q report.Query, cfg report.SlipConfig) (report.File, error)
	PPHAnnualFile(ctx context.Context, q report.Query) (report.File, error)
}

// WithReports wires the report export (T030d); without it ExportReport answers UNIMPLEMENTED.
func (h *RunHandler) WithReports(e ReportExporter, piiKey string, text report.TextLoader) *RunHandler {
	h.reports, h.piiKey, h.bankText = e, piiKey, text
	return h
}

// ExportReport returns the reco, bank, overtime, or master recon workbook of a period, the encrypted payslip PDF/zip (PAYSLIP, D-92), or
// the PPHSLIP01 workbook of the year of the period (PPH_ANNUAL, D-92 (3)). Order: permission (interceptor: report.data.view) →
// salary.amount.view → request validation → scope/period lookup → service (period status, audit).
func (h *RunHandler) ExportReport(ctx context.Context, r *payrollv1.ExportReportRequest) (*payrollv1.ExportReportResponse, error) {
	if h.reports == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "report export is not configured", nil))
	}
	if !canSeeAmounts(ctx) {
		return nil, fail(ctx, apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permSalaryAmount, nil))
	}
	kind := r.GetKind()
	tdate, err := validateExport(r)
	if err != nil {
		return nil, fail(ctx, err)
	}
	cmd, err := h.periodCommand(ctx, r.GetYymm(), r.GetDivision(), "")
	if err != nil {
		return nil, fail(ctx, err)
	}
	q := report.Query{CompanyID: cmd.CompanyID, YYMM: cmd.YYMM, Division: cmd.Division, IP: cmd.IP}
	var f report.File
	switch kind {
	case payrollv1.ReportKind_REPORT_KIND_BANK:
		f, err = h.reports.BankFile(ctx, q, h.piiKey, report.MandiriBank, tdate, h.bankText)
	case payrollv1.ReportKind_REPORT_KIND_OVERTIME:
		q.AllowOpen = true // D-87 (2): same rule as reco; period_status is in the audit row
		f, err = h.reports.OvertimeFile(ctx, q, r.GetDept())
	case payrollv1.ReportKind_REPORT_KIND_SALARY_RECON:
		q.AllowOpen = true // D-87 (2); both periods are loaded with it, their statuses are in the audit row
		f, err = h.reports.SalaryReconFile(ctx, q, int(r.GetYymmBefore()))
	case payrollv1.ReportKind_REPORT_KIND_PAYSLIP:
		f, err = h.slipFile(ctx, q, r.GetNik()) // APPROVED/CLOSED + ENGINE only: no AllowOpen (D-92 (2))
	case payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL:
		f, err = h.reports.PPHAnnualFile(ctx, q) // year = yymm/100, CLOSED months only, ENGINE or LEGACY (D-92 (3)(4))
	default:
		q.AllowOpen = true // the reco workbook is also a rehearsal tool (T028b); the audit row records allow_open and period_status
		f, err = h.reports.RecoFile(ctx, q, h.piiKey)
	}
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.ExportReportResponse{Base: ok("OK"), FileContent: f.Content, FileName: f.Name,
		RowCount: int32(f.Rows), SkippedCount: int32(f.Skipped), //nolint:gosec // bounded by employees
		SkippedNoHeadCount: int32(f.SkippedNoHead)}, nil //nolint:gosec // bounded by employees
}

// slipFile builds the payslip download (D-92): the layout settings and the PII key come from the server, never from the
// request; no key means FAILED_PRECONDITION (reportErr).
func (h *RunHandler) slipFile(ctx context.Context, q report.Query, nik string) (report.File, error) {
	cfg, err := report.SlipConfigFromEnv(h.piiKey)
	if err != nil {
		return report.File{}, err
	}
	cfg.OnlyNIK = nik
	return h.reports.SlipFile(ctx, q, cfg)
}

// validateExport checks the kind and its kind-specific fields before any lookup; it returns the BANK transfer date.
func validateExport(r *payrollv1.ExportReportRequest) (time.Time, error) {
	switch r.GetKind() {
	case payrollv1.ReportKind_REPORT_KIND_RECO, payrollv1.ReportKind_REPORT_KIND_OVERTIME:
		return time.Time{}, nil
	case payrollv1.ReportKind_REPORT_KIND_BANK:
		tdate, err := time.Parse(dateLayout, r.GetTransferDate())
		if err != nil {
			return time.Time{}, apperr.New(apperr.CodeValidation, "transfer_date wajib (YYYY-MM-DD) untuk BANK", map[string]string{keyField: keyTransferDate})
		}
		return tdate, nil
	case payrollv1.ReportKind_REPORT_KIND_PAYSLIP:
		if n := r.GetNik(); n != "" && !nikPattern.MatchString(n) {
			return time.Time{}, apperr.New(apperr.CodeValidation, "nik hanya huruf/angka (maks 15)", map[string]string{keyField: keyNIK})
		}
		return time.Time{}, nil
	case payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL:
		if r.GetNik() != "" { // D-93 (4): the per-NIK PDF arrives with T111
			return time.Time{}, apperr.New(apperr.CodeValidation, "PPH_ANNUAL dengan nik belum didukung", map[string]string{keyField: keyNIK})
		}
		return time.Time{}, nil
	case payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY, payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE:
		// D-93 (4): added to the proto by T108, built by T109 to T111; refused until the wiring exists.
		return time.Time{}, apperr.New(apperr.CodeValidation, "kind belum didukung", map[string]string{keyField: keyKind})
	case payrollv1.ReportKind_REPORT_KIND_SALARY_RECON:
		if b := r.GetYymmBefore(); b <= 0 || b >= r.GetYymm() {
			return time.Time{}, apperr.New(apperr.CodeValidation, "yymm_before wajib diisi dan lebih awal dari yymm untuk SALARY_RECON", map[string]string{keyField: keyYYMMBefore})
		}
		return time.Time{}, nil
	default:
		return time.Time{}, apperr.New(apperr.CodeValidation, "kind wajib RECO, BANK, OVERTIME, SALARY_RECON, PAYSLIP, atau PPH_ANNUAL", map[string]string{keyField: keyKind})
	}
}

// reportErr maps the report errors to the API codes (07§1.3). Unknown errors stay internal (logged by fail).
func reportErr(err error) error {
	switch {
	case errors.Is(err, report.ErrReconBefore):
		return apperr.New(apperr.CodeValidation, err.Error(), map[string]string{keyField: keyYYMMBefore})
	case errors.Is(err, report.ErrPeriodNotApproved):
		return apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
	case errors.Is(err, report.ErrNoRun), errors.Is(err, report.ErrNoRows):
		return apperr.New(apperr.CodeNotFound, err.Error(), nil)
	case errors.Is(err, report.ErrNoPayableRows), errors.Is(err, report.ErrBankConfig), errors.Is(err, report.ErrNoPIIKey),
		errors.Is(err, report.ErrNoBirthDate):
		return apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
	case errors.Is(err, report.ErrTooLarge): // D-92 (6b): no apperr code for it, so a plain gRPC status (fail passes it on)
		return status.Error(codes.ResourceExhausted, err.Error())
	default:
		return err
	}
}
