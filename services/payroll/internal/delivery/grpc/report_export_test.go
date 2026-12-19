package grpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

type fakeExporter struct {
	a1Cfg   report.A1Config
	a1Doc   report.A1DocConfig
	slipCfg report.SlipConfig
	pphCfg  report.PPHDocConfig
	calls   int
	err     error
	q       report.Query
	dept    string
	before  int
}

func (f *fakeExporter) SalaryReconFile(_ context.Context, q report.Query, yymmBefore int) (report.File, error) {
	f.calls++
	f.q = q
	f.before = yymmBefore
	return report.File{Name: "salary_recon.xlsx", Content: []byte("x"), Rows: 5}, f.err
}

func (f *fakeExporter) SlipFile(_ context.Context, q report.Query, cfg report.SlipConfig) (report.File, error) {
	f.calls++
	f.q = q
	f.slipCfg = cfg
	return report.File{Name: "slip.zip", Content: []byte("x"), Rows: 6, Skipped: 1}, f.err
}

func (f *fakeExporter) PPHAnnualFile(_ context.Context, q report.Query) (report.File, error) {
	f.calls++
	f.q = q
	return report.File{Name: "pph_annual_SOLO_2027.xlsx", Content: []byte("x"), Rows: 7}, f.err
}

func (f *fakeExporter) PPHMonthlyFile(_ context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error) {
	f.calls++
	f.q = q
	f.pphCfg = cfg
	return report.File{Name: "pph_monthly.zip", Content: []byte("x"), Rows: 5, Skipped: 1, Mismatch: 2}, f.err
}

func (f *fakeExporter) PPHDecSettleFile(_ context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error) {
	f.calls++
	f.q = q
	f.pphCfg = cfg
	return report.File{Name: "pph_dec.zip", Content: []byte("x"), Rows: 4}, f.err
}

func (f *fakeExporter) PPHAnnualPDF(_ context.Context, q report.Query, cfg report.PPHDocConfig) (report.File, error) {
	f.calls++
	f.q = q
	f.pphCfg = cfg
	return report.File{Name: "2027S1001.pdf", Content: []byte("x"), Rows: 1}, f.err
}

func (f *fakeExporter) GLFile(_ context.Context, q report.Query) (report.File, error) {
	f.calls++
	f.q = q
	return report.File{Name: "gl_SOLO_202701.xlsx", Content: []byte("x"), Rows: 3}, f.err
}

func (f *fakeExporter) GLCSVFile(_ context.Context, q report.Query) (report.File, error) {
	f.calls++
	f.q = q
	return report.File{Name: "gl_SOLO_202701.csv", Content: []byte("x"), Rows: 3}, f.err
}

func (f *fakeExporter) A1File(_ context.Context, q report.Query, cfg report.A1Config) (report.File, error) {
	f.calls++
	f.q = q
	f.a1Cfg = cfg
	return report.File{Name: "a1_1_2027.xlsx", Content: []byte("x"), Rows: 8, Skipped: 2}, f.err
}

func (f *fakeExporter) A1PDFFile(_ context.Context, q report.Query, cfg report.A1DocConfig) (report.File, error) {
	f.calls++
	f.q = q
	f.a1Doc = cfg
	return report.File{Name: "2027A1001.pdf", Content: []byte("x"), Rows: 1}, f.err
}

func (f *fakeExporter) RecoFile(_ context.Context, q report.Query, _ string) (report.File, error) {
	f.calls++
	f.q = q
	return report.File{Name: "reco.xlsx", Content: []byte("x"), Rows: 3, Skipped: 2, SkippedNoHead: 9}, f.err
}

func (f *fakeExporter) OvertimeFile(_ context.Context, q report.Query, dept string) (report.File, error) {
	f.calls++
	f.q = q
	f.dept = dept
	return report.File{Name: "overtime.xlsx", Content: []byte("x"), Rows: 4}, f.err
}

func (f *fakeExporter) BankFile(_ context.Context, q report.Query, _, _ string, _ time.Time, _ report.TextLoader) (report.File, error) {
	f.calls++
	f.q = q
	return report.File{Name: "bank.xlsx", Content: []byte("x"), Rows: 2, Skipped: 1, SkippedNoHead: 9,
		Rejected: []report.BankIssue{{NIK: "S0002", Nama: "Budi", Reason: "rekening kosong; bank bukan MANDIRI"}}}, f.err
}

func TestExportReport_RejectsBeforeBuilding(t *testing.T) {
	ex := &fakeExporter{}
	text := func(time.Time) (report.BankText, error) { return report.BankText{}, nil }
	h := (&RunHandler{}).WithReports(ex, "k", text)
	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	_, err := h.ExportReport(only, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_RECO})
	if c, _ := CodeFromError(err); c != apperr.CodePermissionDenied {
		t.Fatalf("without salary.amount.view: %v", err)
	}
	both := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	for name, r := range map[string]*payrollv1.ExportReportRequest{
		"no kind":              {Yymm: 202701, Division: "SOLO"},
		"recon, no before":     {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_SALARY_RECON},
		"recon, same period":   {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_SALARY_RECON, YymmBefore: 202701},
		"recon, later before":  {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_SALARY_RECON, YymmBefore: 202702},
		"bank, no date":        {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_BANK},
		"payslip, bad nik":     {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: "../x"},
		"payslip, long nik":    {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: "1234567890123456"},
		"pph monthly, bad nik": {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY, Nik: "../x"},
		"pph dec, bad nik":     {Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE, Nik: "1001 OR 1=1"},
		"pph annual, long nik": {Yymm: 202705, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL, Nik: "1234567890123456"},
		"bank, bad date":       {Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_BANK, TransferDate: "26-01-2027"},
	} {
		if _, err := h.ExportReport(both, r); func() apperr.Code { c, _ := CodeFromError(err); return c }() != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if ex.calls != 0 {
		t.Fatalf("exporter called %d times for refused requests", ex.calls)
	}
	if _, err := (&RunHandler{}).ExportReport(both, &payrollv1.ExportReportRequest{}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
}

func TestReportErr(t *testing.T) {
	for _, c := range []struct {
		in   error
		want apperr.Code
	}{
		{report.ErrPeriodNotApproved, apperr.CodeBusinessRule},
		{report.ErrNoPayableRows, apperr.CodeBusinessRule},
		{report.ErrNoRun, apperr.CodeNotFound},
		{fmt.Errorf("%w: dept X", report.ErrNoRows), apperr.CodeNotFound},
		{report.ErrNoPIIKey, apperr.CodeBusinessRule},
		{report.ErrNoBirthDate, apperr.CodeBusinessRule},
		{fmt.Errorf("%w (tidak cocok: 2)", report.ErrPPHMismatch), apperr.CodeBusinessRule},
		{&report.GLError{Problems: []report.GLProblem{{Code: "GL_UNMAPPED", NIK: "ZNIK0001"}}}, apperr.CodeBusinessRule},
		{fmt.Errorf("%w (periode 202701: 0 baris)", report.ErrNoBookRate), apperr.CodeBusinessRule},
		{report.ErrNoActor, apperr.CodeUnauthenticated},
		{fmt.Errorf("%w (tahun 2027, divisi SOLO)", report.ErrA1NotClosed), apperr.CodeBusinessRule},
		{fmt.Errorf("%w (tahun 2027)", report.ErrA1NoMap), apperr.CodeBusinessRule},
		{report.ErrPasswordPolicy, apperr.CodeBusinessRule},
		{report.ErrA1Rejected, apperr.CodeBusinessRule},
		{fmt.Errorf("%w: %w", report.ErrBankConfig, errors.New("config: wajib diisi: X")), apperr.CodeBusinessRule},
	} {
		var ae *apperr.Error
		if got := reportErr(c.in); !errors.As(got, &ae) || ae.Code != c.want {
			t.Errorf("%v -> %v, want %s", c.in, got, c.want)
		}
	}
	if got := reportErr(report.ErrTooLarge); status.Code(got) != codes.ResourceExhausted {
		t.Errorf("ErrTooLarge -> %v, want RESOURCE_EXHAUSTED", got)
	}
	other := errors.New("boom")
	if reportErr(other) != other {
		t.Fatal("unknown errors must pass through")
	}
}

type stubReader struct{ run.Reader }

func (stubReader) GetPeriod(context.Context, int16, int, string) (run.PeriodInfo, error) {
	return run.PeriodInfo{Status: "APPROVED"}, nil
}

// An exporter failure (audit write, period check, config) hands out no file and no partial response, and the audit
// IP of the caller is passed on in the query.
func TestExportReport_ErrorYieldsNoFile(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	ctx = peer.NewContext(ctx, &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 5555}})
	text := func(time.Time) (report.BankText, error) { return report.BankText{}, nil }
	for _, kind := range []payrollv1.ReportKind{payrollv1.ReportKind_REPORT_KIND_RECO, payrollv1.ReportKind_REPORT_KIND_BANK} {
		ex := &fakeExporter{err: errors.New("audit: failed to write audit log")}
		h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", text)
		resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: kind, TransferDate: "2027-01-26"})
		if err == nil || resp != nil {
			t.Fatalf("kind %v: resp=%v err=%v, want error and no response", kind, resp, err)
		}
		if status.Code(err) != codes.Internal || strings.Contains(err.Error(), "audit") {
			t.Fatalf("kind %v: unknown errors must be INTERNAL without details, got %v", kind, err)
		}
		if ex.q.IP != "10.1.2.3" || ex.q.CompanyID != 1 {
			t.Fatalf("kind %v: query = %+v, want IP and company passed on", kind, ex.q)
		}
	}
}

// The count of NIKs without a head (D-70) travels in its own field, apart from skipped_count (BANK: pre-check, RECO:
// components without GL).
func TestExportReport_SkippedNoHeadCount(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	text := func(time.Time) (report.BankText, error) { return report.BankText{}, nil }
	for kind, wantSkipped := range map[payrollv1.ReportKind]int32{payrollv1.ReportKind_REPORT_KIND_RECO: 2, payrollv1.ReportKind_REPORT_KIND_BANK: 1} {
		h := (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{}, "k", text)
		resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: kind, TransferDate: "2027-01-26"})
		if err != nil {
			t.Fatalf("kind %v: %v", kind, err)
		}
		if resp.GetSkippedNoHeadCount() != 9 || resp.GetSkippedCount() != wantSkipped {
			t.Errorf("kind %v: no_head=%d skipped=%d, want 9 and %d", kind, resp.GetSkippedNoHeadCount(), resp.GetSkippedCount(), wantSkipped)
		}
		if kind == payrollv1.ReportKind_REPORT_KIND_RECO && len(resp.GetBankRejected()) != 0 {
			t.Errorf("reco: bank_rejected = %v, want empty", resp.GetBankRejected())
		}
	}
}

// BANK (D-117): the pre-check rejections reach the response as NIK, name and reason, matching skipped_count.
func TestExportReport_BankRejected(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	text := func(time.Time) (report.BankText, error) { return report.BankText{}, nil }
	h := (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{}, "k", text)
	resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO",
		Kind: payrollv1.ReportKind_REPORT_KIND_BANK, TransferDate: "2027-01-26"})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.GetBankRejected()
	if len(got) != int(resp.GetSkippedCount()) || len(got) != 1 {
		t.Fatalf("bank_rejected = %d rows, skipped_count = %d, want 1 and 1", len(got), resp.GetSkippedCount())
	}
	if got[0].GetNik() != "S0002" || got[0].GetName() != "Budi" || got[0].GetReason() != "rekening kosong; bank bukan MANDIRI" {
		t.Errorf("bank_rejected[0] = %v", got[0])
	}
}

// OVERTIME (T071, D-87): the dept filter and the open-period rule reach the exporter, the response carries the NIK
// count, and an empty result (period without overtime, unknown dept) is NOT_FOUND without a file.
func TestExportReport_Overtime(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_OVERTIME, Dept: "PROD"})
	if err != nil {
		t.Fatal(err)
	}
	if ex.dept != "PROD" || !ex.q.AllowOpen || resp.GetRowCount() != 4 || resp.GetFileName() != "overtime.xlsx" {
		t.Fatalf("dept=%q q=%+v resp=%v", ex.dept, ex.q, resp)
	}

	ex = &fakeExporter{err: fmt.Errorf("%w: dept X", report.ErrNoRows)}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	resp, err = h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_OVERTIME, Dept: "X"})
	if c, _ := CodeFromError(err); c != apperr.CodeNotFound || resp != nil {
		t.Fatalf("empty overtime: resp=%v err=%v, want NOT_FOUND and no file", resp, err)
	}

	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err = h.ExportReport(only, &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_OVERTIME}); func() apperr.Code { c, _ := CodeFromError(err); return c }() != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
}

// SALARY_RECON (T072, D-87): yymm_before and the open-period rule reach the exporter; an old period without a run is
// NOT_FOUND, an invalid yymm_before from the service is VALIDATION, and salary.amount.view is required.
func TestExportReport_SalaryRecon(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	req := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_SALARY_RECON, YymmBefore: 202612}
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	resp, err := h.ExportReport(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// AllowLegacy is set by report.ExportSalaryRecon itself (T074), never by the handler.
	if ex.before != 202612 || !ex.q.AllowOpen || ex.q.AllowLegacy || ex.q.YYMM != 202701 || resp.GetRowCount() != 5 || resp.GetFileName() != "salary_recon.xlsx" {
		t.Fatalf("before=%d q=%+v resp=%v", ex.before, ex.q, resp)
	}
	for in, want := range map[error]apperr.Code{
		fmt.Errorf("%w: 202612 SOLO", report.ErrNoRun): apperr.CodeNotFound,
		report.ErrReconBefore:                          apperr.CodeValidation,
	} {
		h = (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{err: in}, "k", nil)
		resp, err = h.ExportReport(ctx, req)
		if c, _ := CodeFromError(err); c != want || resp != nil {
			t.Errorf("%v: resp=%v err=%v, want %s and no file", in, resp, err, want)
		}
	}
	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err = h.ExportReport(only, req); func() apperr.Code { c, _ := CodeFromError(err); return c }() != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
}

// PAYSLIP (T105, D-92): the nik and the server-side PII key reach the exporter, the period must be APPROVED/CLOSED
// (no AllowOpen, no AllowLegacy), a missing key is FAILED_PRECONDITION, errors map to the API codes, and
// salary.amount.view is required.
func TestExportReport_Payslip(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	req := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: "0012345"}
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, " pii-key \n", nil)
	resp, err := h.ExportReport(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if ex.slipCfg.OnlyNIK != "0012345" || ex.slipCfg.PIIKey != "pii-key" || ex.q.AllowOpen || ex.q.AllowLegacy ||
		resp.GetFileName() != "slip.zip" || resp.GetRowCount() != 6 || resp.GetSkippedCount() != 1 {
		t.Fatalf("cfg=%+v q=%+v resp=%v", ex.slipCfg, ex.q, resp)
	}
	req.Nik = "" // whole division
	if _, err = h.ExportReport(ctx, req); err != nil || ex.slipCfg.OnlyNIK != "" {
		t.Fatalf("division zip: %v cfg=%+v", err, ex.slipCfg)
	}

	// no key on the server: refused before the exporter is called
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "  ", nil)
	if _, err = h.ExportReport(ctx, req); status.Code(err) != codes.FailedPrecondition || ex.calls != 0 {
		t.Fatalf("no key: %v calls=%d", err, ex.calls)
	}

	for in, want := range map[error]codes.Code{
		fmt.Errorf("%w: NIK tidak ada di run", report.ErrNoRows): codes.NotFound,
		report.ErrNoBirthDate:                          codes.FailedPrecondition,
		report.ErrPeriodNotApproved:                    codes.FailedPrecondition,
		report.ErrTooLarge:                             codes.ResourceExhausted,
		fmt.Errorf("%w: 202701 SOLO", report.ErrNoRun): codes.NotFound,
	} {
		h = (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{err: in}, "k", nil)
		resp, err = h.ExportReport(ctx, req)
		if status.Code(err) != want || resp != nil {
			t.Errorf("%v: resp=%v err=%v, want %v and no file", in, resp, err, want)
		}
	}
	if _, err = h.ExportReport(ctx, req); err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(fmt.Sprint(reportErr(report.ErrNoBirthDate)), "0012345") {
		t.Fatal("NIK in the error text")
	}

	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err = h.ExportReport(only, req); status.Code(err) != codes.PermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
}

// PPH_ANNUAL (T106, D-92 (3)(4)): the period query reaches the exporter without AllowOpen/AllowLegacy (the service sets
// its own policy), a year without a CLOSED month is NOT_FOUND, and salary.amount.view is required.
func TestExportReport_PPHAnnual(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	req := &payrollv1.ExportReportRequest{Yymm: 202705, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL}
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	resp, err := h.ExportReport(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if ex.q.YYMM != 202705 || ex.q.AllowOpen || ex.q.AllowLegacy || resp.GetFileName() != "pph_annual_SOLO_2027.xlsx" || resp.GetRowCount() != 7 {
		t.Fatalf("q=%+v resp=%v", ex.q, resp)
	}
	h = (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{err: fmt.Errorf("%w: tidak ada bulan CLOSED", report.ErrNoRun)}, "k", nil)
	if resp, err = h.ExportReport(ctx, req); status.Code(err) != codes.NotFound || resp != nil {
		t.Fatalf("no CLOSED month: resp=%v err=%v", resp, err)
	}
	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err = h.ExportReport(only, req); status.Code(err) != codes.PermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
}

// PPH_MONTHLY, PPH_DEC_SETTLE and PPH_ANNUAL + nik (T111, D-93 (4)): the PII key and the NIK reach the service from the
// server/request, the query never carries AllowOpen/AllowLegacy, mismatches are added to skipped_count, and
// salary.amount.view is required.
func TestExportReport_PPHDocs(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	ctx = context.WithValue(ctx, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	for _, c := range []struct {
		name          string
		kind          payrollv1.ReportKind
		nik, file     string
		rows, skipped int32
	}{
		{"monthly zip", payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY, "", "pph_monthly.zip", 5, 3},
		{"monthly nik", payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY, "1001", "pph_monthly.zip", 5, 3},
		{"dec settle zip", payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE, "", "pph_dec.zip", 4, 0},
		{"annual pdf", payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL, "1001", "2027S1001.pdf", 1, 0},
	} {
		ex := &fakeExporter{}
		h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "pii-key", nil)
		resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: c.kind, Nik: c.nik})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if ex.pphCfg.PIIKey != "pii-key" || ex.pphCfg.OnlyNIK != c.nik || ex.q.AllowOpen || ex.q.AllowLegacy ||
			resp.GetFileName() != c.file || resp.GetRowCount() != c.rows || resp.GetSkippedCount() != c.skipped {
			t.Errorf("%s: cfg=%+v q=%+v resp=%v", c.name, ex.pphCfg, ex.q, resp)
		}
	}
	// PPH_ANNUAL without nik stays the workbook, not the PDF
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if resp, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL}); err != nil ||
		resp.GetFileName() != "pph_annual_SOLO_2027.xlsx" || ex.pphCfg.PIIKey != "" {
		t.Fatalf("annual workbook: %v %v", resp, err)
	}
	// no salary.amount.view: nothing built
	only := context.WithValue(context.Background(), AuthPermissionsKey, []string{permReportView})
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err := h.ExportReport(only, &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY}); status.Code(err) != codes.PermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
}

func glCtx(t *testing.T, perms ...string) context.Context {
	t.Helper()
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	return context.WithValue(ctx, AuthPermissionsKey, perms)
}

// GL (T119, D-95): payroll.gl.export.execute is required on top of report.data.view + salary.amount.view, checked before
// any lookup or service call; a NIK filter is refused; the service gets no AllowOpen; NIKs of a GLError never reach the
// client.
func TestExportReport_GL(t *testing.T) {
	req := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL}
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }

	noGL := glCtx(t, permReportView, permSalaryAmount)
	if _, err := h.ExportReport(noGL, req); code(err) != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("without gl.export.execute: %v calls=%d", err, ex.calls)
	}
	noAmt := glCtx(t, permReportView, permGLExport)
	if _, err := h.ExportReport(noAmt, req); code(err) != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
	all := glCtx(t, permReportView, permSalaryAmount, permGLExport)
	withNIK := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL, Nik: "1001"}
	if _, err := h.ExportReport(all, withNIK); code(err) != apperr.CodeValidation || ex.calls != 0 {
		t.Fatalf("gl with nik: %v calls=%d", err, ex.calls)
	}
	resp, err := h.ExportReport(all, req)
	if err != nil {
		t.Fatal(err)
	}
	if ex.calls != 1 || ex.q.AllowOpen || ex.q.PreviewOnly || resp.GetFileName() != "gl_SOLO_202701.xlsx" || resp.GetRowCount() != 3 {
		t.Fatalf("calls=%d q=%+v resp=%v", ex.calls, ex.q, resp)
	}

	// GL_CSV (T122, D-96 (2)): the same permission and NIK rules, answered with the .csv file.
	csvReq := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL_CSV}
	ex = &fakeExporter{}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if _, err := h.ExportReport(noGL, csvReq); code(err) != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("gl_csv without gl.export.execute: %v calls=%d", err, ex.calls)
	}
	if _, err := h.ExportReport(noAmt, csvReq); code(err) != apperr.CodePermissionDenied || ex.calls != 0 {
		t.Fatalf("gl_csv without salary.amount.view: %v calls=%d", err, ex.calls)
	}
	csvNIK := &payrollv1.ExportReportRequest{Yymm: 202701, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL_CSV, Nik: "1001"}
	if _, err := h.ExportReport(all, csvNIK); code(err) != apperr.CodeValidation || ex.calls != 0 {
		t.Fatalf("gl_csv with nik: %v calls=%d", err, ex.calls)
	}
	resp, err = h.ExportReport(all, csvReq)
	if err != nil {
		t.Fatal(err)
	}
	if ex.calls != 1 || ex.q.AllowOpen || ex.q.PreviewOnly || resp.GetFileName() != "gl_SOLO_202701.csv" || resp.GetRowCount() != 3 {
		t.Fatalf("gl_csv: calls=%d q=%+v resp=%v", ex.calls, ex.q, resp)
	}
	ex = &fakeExporter{err: &report.GLError{Problems: []report.GLProblem{{Code: "GL_UNMAPPED", NIK: "ZNIK0001"}}}}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	if resp, err = h.ExportReport(all, csvReq); code(err) != apperr.CodeBusinessRule || resp != nil || strings.Contains(err.Error(), "ZNIK0001") {
		t.Fatalf("gl_csv error: resp=%v err=%v", resp, err)
	}

	// A journal error reaches the client as BUSINESS_RULE with the per-code count only, never the NIK.
	ex = &fakeExporter{err: &report.GLError{Problems: []report.GLProblem{{Code: "GL_UNMAPPED", NIK: "ZNIK0001", Detail: "ZNIK0001 T9"}}}}
	h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	resp, err = h.ExportReport(all, req)
	if code(err) != apperr.CodeBusinessRule || resp != nil || !strings.Contains(err.Error(), "GL_UNMAPPED=1") || strings.Contains(err.Error(), "ZNIK0001") {
		t.Fatalf("gl error: resp=%v err=%v", resp, err)
	}
}

// A1 (T228, D-125 (1)): the PII key comes from the server, NPWP is unmasked only with payroll.slip.file.export,
// salary.amount.view stays required, rejected subjects are the skipped count. Without nik the recap workbook, with nik the
// PDF of that NIK's subject (T229, D-124 (4b)).
func TestExportReport_A1(t *testing.T) {
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	base := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
	req := &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1}
	for _, c := range []struct {
		perms    []string
		unmasked bool
	}{
		{[]string{permReportView, permSalaryAmount}, false},
		{[]string{permReportView, permSalaryAmount, permSlipExport}, true},
	} {
		ex := &fakeExporter{}
		h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
		resp, err := h.ExportReport(context.WithValue(base, AuthPermissionsKey, c.perms), req)
		if err != nil {
			t.Fatal(err)
		}
		if ex.a1Cfg.PIIKey != "k" || ex.a1Cfg.Unmasked != c.unmasked || ex.q.CompanyID != 1 || ex.q.YYMM != 202712 ||
			resp.GetFileName() != "a1_1_2027.xlsx" || resp.GetRowCount() != 8 || resp.GetSkippedCount() != 2 {
			t.Fatalf("perms %v: cfg=%+v q=%+v resp=%v", c.perms, ex.a1Cfg, ex.q, resp)
		}
		// with a NIK: the PDF path, same key and mask rule, NIK passed on
		ex = &fakeExporter{}
		h = (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
		pdfReq := &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1, Nik: "1001"}
		resp, err = h.ExportReport(context.WithValue(base, AuthPermissionsKey, c.perms), pdfReq)
		if err != nil {
			t.Fatal(err)
		}
		if ex.a1Doc.PIIKey != "k" || ex.a1Doc.Unmasked != c.unmasked || ex.a1Doc.OnlyNIK != "1001" || ex.a1Cfg.PIIKey != "" ||
			resp.GetFileName() != "2027A1001.pdf" || resp.GetRowCount() != 1 {
			t.Fatalf("perms %v pdf: doc=%+v resp=%v", c.perms, ex.a1Doc, resp)
		}
	}
	// A1_PDF (T229a, D-126 (6)): no nik = division zip (OnlyNIK empty), with nik = single PDF; same key and mask rule; A1 without nik stays xlsx
	for _, c := range []struct {
		perms    []string
		unmasked bool
		nik      string
	}{
		{[]string{permReportView, permSalaryAmount}, false, ""},
		{[]string{permReportView, permSalaryAmount, permSlipExport}, true, ""},
		{[]string{permReportView, permSalaryAmount}, false, "1001"},
	} {
		ex := &fakeExporter{}
		h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
		zipReq := &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1_PDF, Nik: c.nik}
		if _, err = h.ExportReport(context.WithValue(base, AuthPermissionsKey, c.perms), zipReq); err != nil {
			t.Fatal(err)
		}
		if ex.a1Doc.PIIKey != "k" || ex.a1Doc.Unmasked != c.unmasked || ex.a1Doc.OnlyNIK != c.nik || ex.a1Cfg.PIIKey != "" ||
			ex.q.CompanyID != 1 || ex.q.YYMM != 202712 || ex.calls != 1 {
			t.Fatalf("A1_PDF perms %v nik %q: doc=%+v q=%+v", c.perms, c.nik, ex.a1Doc, ex.q)
		}
	}
	ex := &fakeExporter{}
	h := (&RunHandler{reader: stubReader{}}).WithReports(ex, "k", nil)
	zipReq := &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1_PDF}
	if _, err = h.ExportReport(context.WithValue(base, AuthPermissionsKey, []string{permReportView, permSlipExport}), zipReq); status.Code(err) != codes.PermissionDenied || ex.calls != 0 {
		t.Fatalf("A1_PDF without salary.amount.view: %v calls=%d", err, ex.calls)
	}
	slipOnly := context.WithValue(base, AuthPermissionsKey, []string{permReportView, permSlipExport})
	if _, err = h.ExportReport(slipOnly, req); status.Code(err) != codes.PermissionDenied || ex.calls != 0 {
		t.Fatalf("without salary.amount.view: %v calls=%d", err, ex.calls)
	}
	bad := &payrollv1.ExportReportRequest{Yymm: 202712, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1, Nik: "../x"}
	if _, err = h.ExportReport(context.WithValue(base, AuthPermissionsKey, []string{permReportView, permSalaryAmount}), bad); status.Code(err) != codes.InvalidArgument || ex.calls != 0 {
		t.Fatalf("bad nik: %v calls=%d", err, ex.calls)
	}
	ctx := context.WithValue(base, AuthPermissionsKey, []string{permReportView, permSalaryAmount})
	for _, e := range []error{report.ErrA1NotClosed, report.ErrA1Rejected, report.ErrNoBirthDate, report.ErrPasswordPolicy} {
		h = (&RunHandler{reader: stubReader{}}).WithReports(&fakeExporter{err: e}, "k", nil)
		if resp, err := h.ExportReport(ctx, req); status.Code(err) != codes.FailedPrecondition || resp != nil {
			t.Fatalf("%v: resp=%v err=%v", e, resp, err)
		}
	}
}
