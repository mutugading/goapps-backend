package grpc

import (
	"context"
	"errors"
	"regexp"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/period"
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
	permGLExport    = "payroll.gl.export.execute" // D-95 (4): seeded by IAM 000102
	permSlipExport  = "payroll.slip.file.export"  // D-125 (1): full NPWP in the A1 export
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
	PPHMonthlyFile(ctx context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error)
	PPHDecSettleFile(ctx context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error)
	PPHAnnualPDF(ctx context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error)
	GLFile(ctx context.Context, q report.Query) (report.File, error)
	GLCSVFile(ctx context.Context, q report.Query) (report.File, error)
	A1File(ctx context.Context, q report.Query, cfg report.A1Config) (report.File, error)
	A1PDFFile(ctx context.Context, q report.Query, cfg report.A1DocConfig) (report.File, error)
}

// WithReports wires the report export (T030d); without it ExportReport answers UNIMPLEMENTED.
func (h *RunHandler) WithReports(e ReportExporter, piiKey string, text report.TextLoader) *RunHandler {
	h.reports, h.piiKey, h.bankText = e, piiKey, text
	return h
}

// ExportReport returns the reco, bank, overtime, or master recon workbook of a period, the encrypted payslip PDF/zip (PAYSLIP, D-92), the
// PPHSLIP01 workbook of the year of the period (PPH_ANNUAL, D-92 (3)), or the encrypted PPh PDF/zip (PPH_MONTHLY, PPH_DEC_SETTLE,
// PPH_ANNUAL + nik, D-93 (4)), or the GAJI journal workbook (GL, PREVIEW only, D-95, needs gl.export.execute), or its Orion CSV (GL_CSV, D-96),
// or the 1721-A1 recap of the company and year (A1, D-124 (4a), D-125), or with nik the encrypted 1721-A1 PDF of that NIK's tax
// subject (A1 + nik, D-124 (4b), T229), or the division zip of those PDFs (A1_PDF, D-126 (6), T229a). Order: permission
// (interceptor: report.data.view) →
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
	if err := checkGLRequest(ctx, r); err != nil {
		return nil, fail(ctx, err)
	}
	cmd, err := h.exportCommand(ctx, r)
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
		f, err = h.pphAnnual(ctx, q, r.GetNik())
	case payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY:
		f, err = h.pphDocFile(ctx, q, r.GetNik(), h.reports.PPHMonthlyFile) // APPROVED/CLOSED + ENGINE only (D-93 (2))
	case payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE:
		f, err = h.pphDocFile(ctx, q, r.GetNik(), h.reports.PPHDecSettleFile)
	case payrollv1.ReportKind_REPORT_KIND_GL, payrollv1.ReportKind_REPORT_KIND_GL_CSV, payrollv1.ReportKind_REPORT_KIND_A1,
		payrollv1.ReportKind_REPORT_KIND_A1_PDF:
		f, err = h.companyFile(ctx, q, kind, r.GetNik())
	default:
		q.AllowOpen = true // the reco workbook is also a rehearsal tool (T028b); the audit row records allow_open and period_status
		f, err = h.reports.RecoFile(ctx, q, h.piiKey)
	}
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.ExportReportResponse{Base: ok("OK"), FileContent: f.Content, FileName: f.Name,
		RowCount: int32(f.Rows), SkippedCount: int32(f.Skipped + f.Mismatch), //nolint:gosec // bounded by employees
		SkippedNoHeadCount: int32(f.SkippedNoHead), //nolint:gosec // bounded by employees
		BankRejected:       bankRejectedProto(f.Rejected)}, nil
}

// exportCommand resolves company and period of the request; A1 falls back to an earlier month of the year (a1Command).
func (h *RunHandler) exportCommand(ctx context.Context, r *payrollv1.ExportReportRequest) (period.Command, error) {
	cmd, err := h.periodCommand(ctx, r.GetYymm(), r.GetDivision(), "")
	if isA1Kind(r.GetKind()) {
		return h.a1Command(ctx, r.GetYymm(), r.GetDivision(), cmd, err)
	}
	return cmd, err
}

func isA1Kind(k payrollv1.ReportKind) bool {
	return k == payrollv1.ReportKind_REPORT_KIND_A1 || k == payrollv1.ReportKind_REPORT_KIND_A1_PDF
}

// a1Command resolves the company of an A1 request whose division has no period in the month asked (a division that stopped
// mid-year has no December, D-127 (4)): it tries the earlier months of the same year. The query keeps the December yymm (the
// report reads the whole year). Other errors, and a found period, pass through unchanged.
func (h *RunHandler) a1Command(ctx context.Context, yymm int32, division string, cmd period.Command, err error) (period.Command, error) {
	if ae := new(apperr.Error); !errors.As(err, &ae) || ae.Code != apperr.CodeNotFound {
		return cmd, err
	}
	for m := yymm - 1; m > yymm/100*100; m-- {
		c, e := h.periodCommand(ctx, m, division, "")
		if ae := new(apperr.Error); errors.As(e, &ae) && ae.Code == apperr.CodeNotFound {
			continue
		}
		if e != nil {
			return c, e
		}
		c.YYMM = int(yymm)
		return c, nil
	}
	return cmd, err
}

// bankRejectedProto maps the BANK pre-check rejections (NIK order) to the response (D-117): NIK, name and reason only.
func bankRejectedProto(issues []report.BankIssue) []*payrollv1.BankRejectedEmployee {
	if len(issues) == 0 {
		return nil
	}
	out := make([]*payrollv1.BankRejectedEmployee, 0, len(issues))
	for _, i := range issues {
		out = append(out, &payrollv1.BankRejectedEmployee{Nik: i.NIK, Name: i.Nama, Reason: i.Reason})
	}
	return out
}

// checkGLRequest applies the GL-only rules before any lookup or service call (D-95 (4)): payroll.gl.export.execute on top
// of the export permissions, and no NIK filter (the journal is per division). Other kinds pass.
func checkGLRequest(ctx context.Context, r *payrollv1.ExportReportRequest) error {
	if k := r.GetKind(); k != payrollv1.ReportKind_REPORT_KIND_GL && k != payrollv1.ReportKind_REPORT_KIND_GL_CSV {
		return nil
	}
	if !HasPermission(ctx, permGLExport) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permGLExport, nil)
	}
	if r.GetNik() != "" {
		return apperr.New(apperr.CodeValidation, "nik tidak berlaku untuk GL", map[string]string{keyField: keyNIK})
	}
	return nil
}

// companyFile builds the GL journal (APPROVED/CLOSED only, no AllowOpen, always PREVIEW: D-95 (2)(5a), D-96 (2)) or the
// 1721-A1 recap of the company of the division (year of yymm, December CLOSED; full NPWP only for payroll.slip.file.export,
// D-125 (1)), or, with a NIK, the encrypted bukti potong PDF of that NIK's subject (D-124 (4b)). Without a NIK the answer stays
// the xlsx recap of T228 (D-124 (4a)). A1_PDF is the PDF kind (D-126 (6), T229a): with a NIK the same single PDF as A1 + nik,
// without it the zip of the division (report.A1PDFFile without OnlyNIK). Gates, NPWP mask, and audit are the same for both.
func (h *RunHandler) companyFile(ctx context.Context, q report.Query, kind payrollv1.ReportKind, nik string) (report.File, error) {
	if isA1Kind(kind) {
		unmasked := HasPermission(ctx, permSlipExport)
		if nik != "" || kind == payrollv1.ReportKind_REPORT_KIND_A1_PDF {
			return h.reports.A1PDFFile(ctx, q, report.A1DocConfig{PIIKey: h.piiKey, Unmasked: unmasked, OnlyNIK: nik})
		}
		return h.reports.A1File(ctx, q, report.A1Config{PIIKey: h.piiKey, Unmasked: unmasked})
	}
	return h.glFile(ctx, q, kind)
}

// glFile is the GAJI journal as xlsx (GL) or as the Orion CSV (GL_CSV, D-96).
func (h *RunHandler) glFile(ctx context.Context, q report.Query, kind payrollv1.ReportKind) (report.File, error) {
	if kind == payrollv1.ReportKind_REPORT_KIND_GL_CSV {
		return h.reports.GLCSVFile(ctx, q)
	}
	return h.reports.GLFile(ctx, q)
}

// pphAnnual: one NIK = the PPHSLIP01 PDF, none = the division workbook (D-93 (4)).
func (h *RunHandler) pphAnnual(ctx context.Context, q report.Query, nik string) (report.File, error) {
	if nik != "" {
		return h.pphDocFile(ctx, q, nik, h.reports.PPHAnnualPDF)
	}
	return h.reports.PPHAnnualFile(ctx, q) // year = yymm/100, CLOSED months only, ENGINE or LEGACY (D-92 (3)(4))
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

// pphDocFile builds a PPh document download (D-93): like slipFile, the PII key comes from the server and a missing key
// is FAILED_PRECONDITION (reportErr). nik "" = zip of the division (not for PPH_ANNUAL, which only gets here with a nik).
func (h *RunHandler) pphDocFile(ctx context.Context, q report.Query, nik string,
	build func(context.Context, report.Query, report.PPHDocConfig) (report.File, error)) (report.File, error) {
	return build(ctx, q, report.PPHDocConfig{PIIKey: h.piiKey, OnlyNIK: nik})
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
	case payrollv1.ReportKind_REPORT_KIND_PAYSLIP, payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY,
		payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE, payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL, payrollv1.ReportKind_REPORT_KIND_A1,
		payrollv1.ReportKind_REPORT_KIND_A1_PDF:
		if n := r.GetNik(); n != "" && !nikPattern.MatchString(n) {
			return time.Time{}, apperr.New(apperr.CodeValidation, "nik hanya huruf/angka (maks 15)", map[string]string{keyField: keyNIK})
		}
		return time.Time{}, nil
	case payrollv1.ReportKind_REPORT_KIND_SALARY_RECON:
		if b := r.GetYymmBefore(); b <= 0 || b >= r.GetYymm() {
			return time.Time{}, apperr.New(apperr.CodeValidation, "yymm_before wajib diisi dan lebih awal dari yymm untuk SALARY_RECON", map[string]string{keyField: keyYYMMBefore})
		}
		return time.Time{}, nil
	case payrollv1.ReportKind_REPORT_KIND_GL, payrollv1.ReportKind_REPORT_KIND_GL_CSV:
		return time.Time{}, nil // permission and the nik rule are checked in ExportReport
	default:
		return time.Time{}, apperr.New(apperr.CodeValidation, "kind wajib RECO, BANK, OVERTIME, SALARY_RECON, PAYSLIP, PPH_MONTHLY, PPH_DEC_SETTLE, PPH_ANNUAL, GL, GL_CSV, A1, atau A1_PDF", map[string]string{keyField: keyKind})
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
		errors.Is(err, report.ErrNoBirthDate), errors.Is(err, report.ErrPPHMismatch),
		errors.Is(err, report.ErrA1NotClosed), errors.Is(err, report.ErrA1NoMap), errors.Is(err, report.ErrA1Rejected),
		errors.Is(err, report.ErrPasswordPolicy):
		return apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
	case errors.Is(err, report.ErrGL), errors.Is(err, report.ErrNoBookRate):
		// D-95 (5b): Error() only counts problems per code; GLError.Details() (with NIKs) is never read here
		return apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
	case errors.Is(err, report.ErrNoActor):
		return apperr.New(apperr.CodeUnauthenticated, err.Error(), nil)
	case errors.Is(err, report.ErrTooLarge): // D-92 (6b): no apperr code for it, so a plain gRPC status (fail passes it on)
		return status.Error(codes.ResourceExhausted, err.Error())
	default:
		return err
	}
}
