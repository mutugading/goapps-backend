package grpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
	"github.com/shopspring/decimal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

type fakeGL struct {
	calls int
	q     report.Query
	p     report.GLPreview
	err   error
	sf    report.GLSetupFilter
	setup []report.GLSetup
	mf    report.GLGroupMapFilter
	maps  []report.GLGroupMap
	next  string
	ff    report.FxRateFilter
	fx    []report.FxRate
	ef    report.GLExportFilter
	exps  []report.GLExport
}

func (f *fakeGL) ListFxRates(_ context.Context, fl report.FxRateFilter) ([]report.FxRate, string, error) {
	f.calls++
	f.ff = fl
	return f.fx, f.next, f.err
}

func (f *fakeGL) ListGLExports(_ context.Context, fl report.GLExportFilter) ([]report.GLExport, string, error) {
	f.calls++
	f.ef = fl
	return f.exps, f.next, f.err
}

func (f *fakeGL) ListGLSetups(_ context.Context, fl report.GLSetupFilter) ([]report.GLSetup, string, error) {
	f.calls++
	f.sf = fl
	return f.setup, f.next, f.err
}

func (f *fakeGL) ListGLGroupMaps(_ context.Context, fl report.GLGroupMapFilter) ([]report.GLGroupMap, string, error) {
	f.calls++
	f.mf = fl
	return f.maps, f.next, f.err
}

func (f *fakeGL) PreviewGL(_ context.Context, q report.Query) (report.GLPreview, error) {
	f.calls++
	f.q = q
	return f.p, f.err
}

func glCode(err error) apperr.Code { c, _ := CodeFromError(err); return c }

func TestPreviewGLJournal_Mapped(t *testing.T) {
	if p := rpcPermissions["/payroll.v1.PayrollService/PreviewGLJournal"]; p != permReportView {
		t.Fatalf("PreviewGLJournal mapped to %q", p)
	}
}

// Permissions first, then validation, then scope: nothing reaches the service for a refused request.
func TestPreviewGLJournal_Rejects(t *testing.T) {
	f := &fakeGL{}
	h := (&RunHandler{}).WithGL(f)
	all := []string{permReportView, permSalaryAmount, permGLExport}
	req := &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO"}
	for name, c := range map[string]struct {
		ctx  context.Context
		req  *payrollv1.PreviewGLJournalRequest
		want apperr.Code
	}{
		"no gl.export.execute":  {glCtx(t, permReportView, permSalaryAmount), req, apperr.CodePermissionDenied},
		"no salary.amount.view": {glCtx(t, permReportView, permGLExport), req, apperr.CodePermissionDenied},
		"no company":            {glCtx(t, all...), &payrollv1.PreviewGLJournalRequest{Yymm: 202701, Division: "SOLO"}, apperr.CodeValidation},
		"bad month":             {glCtx(t, all...), &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202713, Division: "SOLO"}, apperr.CodeValidation},
		"no division":           {glCtx(t, all...), &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202701}, apperr.CodeValidation},
		"division out of scope": {glCtx(t, all...), &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202701, Division: "JAKARTA"}, apperr.CodeDivisionForbidden},
		"company out of scope":  {glCtx(t, all...), &payrollv1.PreviewGLJournalRequest{CompanyId: 2, Yymm: 202701, Division: "SOLO"}, apperr.CodeDivisionForbidden},
	} {
		if _, err := h.PreviewGLJournal(c.ctx, c.req); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	if _, err := (&RunHandler{}).PreviewGLJournal(glCtx(t, all...), req); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
}

// A valid journal: rows in order, totals as decimal strings, rate in full; the query reaches the service.
func TestPreviewGLJournal_Journal(t *testing.T) {
	d := decimal.RequireFromString
	j := report.GLJournal{YYMM: 202701, Rate: d("0.000055561729"), NIKCount: 2, NetPay: d("1350"),
		Debit: d("1500"), Credit: d("1500"), LCDebit: d("0.08"), LCCredit: d("0.08"),
		Rows: []report.GLRow{
			{Dept: "ZGA", Group: "G", CostGroup: "CONTRACT", Main: "403000", Sub: "403001", DrCr: "D", Desc: "Gaji Solo Jan 2027", FC: d("1500"), LC: d("0.08")},
			{Dept: "ZGA", Group: "G", CostGroup: "CONTRACT", Main: "205012", DrCr: "C", Desc: "Salary Payables Jan 2027", FC: d("1500"), LC: d("0.08")},
		}}
	f := &fakeGL{p: report.GLPreview{Journal: j}}
	h := (&RunHandler{}).WithGL(f)
	resp, err := h.PreviewGLJournal(glCtx(t, permReportView, permSalaryAmount, permGLExport),
		&payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO"})
	if err != nil {
		t.Fatal(err)
	}
	if f.q.CompanyID != 1 || f.q.YYMM != 202701 || f.q.Division != "SOLO" || f.q.AllowOpen {
		t.Fatalf("query %+v", f.q)
	}
	if len(resp.GetRows()) != 2 || resp.GetRows()[0].GetCostGroup() != "Contract" || resp.GetRows()[1].GetSub() != "" {
		t.Fatalf("rows %v", resp.GetRows())
	}
	if resp.GetDebit() != "1500.00" || resp.GetCredit() != "1500.00" || resp.GetLcDebit() != "0.08" || resp.GetNetPay() != "1350.00" ||
		resp.GetNikCount() != 2 || resp.GetRate() != "0.000055561729" || len(resp.GetAccountTotals()) != 2 || len(resp.GetProblems()) != 0 {
		t.Fatalf("totals %v", resp)
	}
	if !resp.GetBase().GetIsSuccess() {
		t.Fatal("base not OK")
	}
}

// Problems are an OK response with their NIK for the caller, and never reach the log.
func TestPreviewGLJournal_ProblemsNotLogged(t *testing.T) {
	var logs bytes.Buffer
	prev := zlog.Logger
	zlog.Logger = zerolog.New(&logs).Level(zerolog.DebugLevel)
	t.Cleanup(func() { zlog.Logger = prev })

	f := &fakeGL{p: report.GLPreview{Problems: []report.GLProblem{{Code: report.GLUnmapped, NIK: "ZNIK0001", Detail: "Potongan 9"}}}}
	h := (&RunHandler{}).WithGL(f)
	ctx := glCtx(t, permReportView, permSalaryAmount, permGLExport)
	req := &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO"}
	resp, err := h.PreviewGLJournal(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if p := resp.GetProblems(); len(p) != 1 || p[0].GetNik() != "ZNIK0001" || p[0].GetCode() != report.GLUnmapped || len(resp.GetRows()) != 0 {
		t.Fatalf("problems %v rows %v", p, resp.GetRows())
	}
	// Service errors: business rules mapped by reportErr, unknown errors INTERNAL; the NIK never reaches the log.
	for _, c := range []struct {
		err  error
		want apperr.Code
	}{
		{fmt.Errorf("%w (periode 202701: 0 baris)", report.ErrNoBookRate), apperr.CodeBusinessRule},
		{report.ErrPeriodNotApproved, apperr.CodeBusinessRule},
		{report.ErrNoRun, apperr.CodeNotFound},
		{report.ErrNoActor, apperr.CodeUnauthenticated},
	} {
		f.err = c.err
		if _, err := h.PreviewGLJournal(ctx, req); glCode(err) != c.want {
			t.Errorf("%v -> %v, want %s", c.err, err, c.want)
		}
	}
	f.err = errors.New("scan gl line: boom")
	if _, err := h.PreviewGLJournal(ctx, req); status.Code(err) != codes.Internal || strings.Contains(err.Error(), "boom") {
		t.Errorf("unknown error -> %v, want INTERNAL without details", err)
	}
	if !strings.Contains(logs.String(), "boom") || strings.Contains(logs.String(), "ZNIK0001") {
		t.Fatalf("log: %s", logs.String())
	}
}

func TestListGL_Mapped(t *testing.T) {
	for _, m := range []string{"ListGLSetups", "ListGLGroupMaps"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Fatalf("%s mapped to %q", m, p)
		}
	}
}

// Lists need payroll.gl.export.execute (no amounts), validate the request, and refuse an unwired handler; nothing
// reaches the service for a refused request. A company outside the caller's scope is the service's call (scope).
func TestListGL_Rejects(t *testing.T) {
	f := &fakeGL{}
	h := (&RunHandler{}).WithGL(f)
	noGL := glCtx(t, permReportView)
	ok := glCtx(t, permReportView, permGLExport)
	for name, c := range map[string]struct {
		ctx  context.Context
		call func(context.Context) error
		want apperr.Code
	}{
		"setups no gl perm": {noGL, func(c context.Context) error {
			_, err := h.ListGLSetups(c, &payrollv1.ListGLSetupsRequest{CompanyId: 1})
			return err
		}, apperr.CodePermissionDenied},
		"maps no gl perm": {noGL, func(c context.Context) error {
			_, err := h.ListGLGroupMaps(c, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1})
			return err
		}, apperr.CodePermissionDenied},
		"setups no company": {ok, func(c context.Context) error {
			_, err := h.ListGLSetups(c, &payrollv1.ListGLSetupsRequest{})
			return err
		}, apperr.CodeValidation},
		"setups limit 201": {ok, func(c context.Context) error {
			_, err := h.ListGLSetups(c, &payrollv1.ListGLSetupsRequest{CompanyId: 1, Limit: 201})
			return err
		}, apperr.CodeValidation},
		"setups bad journal": {ok, func(c context.Context) error {
			_, err := h.ListGLSetups(c, &payrollv1.ListGLSetupsRequest{CompanyId: 1, JournalType: "X"})
			return err
		}, apperr.CodeValidation},
		"setups bad line kind": {ok, func(c context.Context) error {
			_, err := h.ListGLSetups(c, &payrollv1.ListGLSetupsRequest{CompanyId: 1, LineKind: "X"})
			return err
		}, apperr.CodeValidation},
		"maps limit 201": {ok, func(c context.Context) error {
			_, err := h.ListGLGroupMaps(c, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Limit: 201})
			return err
		}, apperr.CodeValidation},
		"maps no company": {ok, func(c context.Context) error {
			_, err := h.ListGLGroupMaps(c, &payrollv1.ListGLGroupMapsRequest{})
			return err
		}, apperr.CodeValidation},
	} {
		if err := c.call(c.ctx); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	if _, err := (&RunHandler{}).ListGLSetups(ok, &payrollv1.ListGLSetupsRequest{CompanyId: 1}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
	if _, err := (&RunHandler{}).ListGLGroupMaps(ok, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
	// limit 200 is the maximum and passes; a scope error from the service is PERMISSION_DENIED.
	if _, err := h.ListGLSetups(ok, &payrollv1.ListGLSetupsRequest{CompanyId: 1, Limit: 200}); err != nil {
		t.Fatalf("limit 200: %v", err)
	}
	f.err = apperr.DivisionForbidden(2, "")
	if _, err := h.ListGLSetups(ok, &payrollv1.ListGLSetupsRequest{CompanyId: 2}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("scope: %v", err)
	}
}

// The filters reach the service and rows map without pgs_legacy_row; next_cursor passes through.
func TestListGL_Map(t *testing.T) {
	f := &fakeGL{next: "42",
		setup: []report.GLSetup{{ID: 7, CompanyID: 1, Division: "SOLO", JournalType: "GAJI", GLGroup: "G", CostGroup: "MGT", ComponentSysid: 9,
			LineKind: "COMPONENT", AccountMain: "403000", AccountSub: "403001", SubFromEmployee: true, DrCr: "D", Description: "Gaji", ValidFrom: 202601, ValidTo: 0}},
		maps: []report.GLGroupMap{{CompanyID: 1, Division: "SOLO", Level: "Exec", GLGroup: "G", DeptCode: "HRMC"}}}
	h := (&RunHandler{}).WithGL(f)
	ctx := glCtx(t, permReportView, permGLExport)
	resp, err := h.ListGLSetups(ctx, &payrollv1.ListGLSetupsRequest{CompanyId: 1, Division: "SOLO", JournalType: "GAJI", GlGroup: "G",
		LineKind: "COMPONENT", Yymm: 202701, Limit: 10, Cursor: "3"})
	if err != nil {
		t.Fatal(err)
	}
	if f.sf != (report.GLSetupFilter{CompanyID: 1, Division: "SOLO", JournalType: "GAJI", GLGroup: "G", LineKind: "COMPONENT", YYMM: 202701, Limit: 10, Cursor: "3"}) {
		t.Fatalf("filter %+v", f.sf)
	}
	g := resp.GetData()[0]
	if resp.GetNextCursor() != "42" || g.GetId() != 7 || g.GetAccountSub() != "403001" || !g.GetSubFromEmployee() || g.GetValidTo() != 0 || g.GetComponentSysid() != 9 {
		t.Fatalf("setup resp %v", resp)
	}
	mresp, err := h.ListGLGroupMaps(ctx, &payrollv1.ListGLGroupMapsRequest{CompanyId: 1, Division: "SOLO", Limit: 5, Cursor: "SOLO|Exec|"})
	if err != nil {
		t.Fatal(err)
	}
	if f.mf != (report.GLGroupMapFilter{CompanyID: 1, Division: "SOLO", Limit: 5, Cursor: "SOLO|Exec|"}) {
		t.Fatalf("filter %+v", f.mf)
	}
	m := mresp.GetData()[0]
	if mresp.GetNextCursor() != "42" || m.GetLevel() != "Exec" || m.GetDeptCode() != "HRMC" || m.GetGlGroup() != "G" {
		t.Fatalf("map resp %v", mresp)
	}
}

func TestListFxExports_Mapped(t *testing.T) {
	for _, m := range []string{"ListFxRates", "ListGLExports"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Fatalf("%s mapped to %q", m, p)
		}
	}
}

// ListFxRates needs payroll.gl.export.execute only; ListGLExports (nominals) also needs salary.amount.view. Nothing
// reaches the service for a refused request.
func TestListFxExports_Rejects(t *testing.T) {
	f := &fakeGL{}
	h := (&RunHandler{}).WithGL(f)
	noGL := glCtx(t, permReportView, permSalaryAmount)
	noAmt := glCtx(t, permReportView, permGLExport)
	full := glCtx(t, permReportView, permGLExport, permSalaryAmount)
	for name, c := range map[string]struct {
		ctx  context.Context
		call func(context.Context) error
		want apperr.Code
	}{
		"fx no gl perm": {noGL, func(c context.Context) error { _, err := h.ListFxRates(c, &payrollv1.ListFxRatesRequest{}); return err }, apperr.CodePermissionDenied},
		"exports no gl perm": {noGL, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{})
			return err
		}, apperr.CodePermissionDenied},
		"exports no amount perm": {noAmt, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{})
			return err
		}, apperr.CodePermissionDenied},
		"exports bad status": {full, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{Status: "X"})
			return err
		}, apperr.CodeValidation},
		"exports limit 201": {full, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{Limit: 201})
			return err
		}, apperr.CodeValidation},
		"exports negative company": {full, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{CompanyId: -1})
			return err
		}, apperr.CodeValidation},
		"exports yymm": {full, func(c context.Context) error {
			_, err := h.ListGLExports(c, &payrollv1.ListGLExportsRequest{Yymm: 1000000})
			return err
		}, apperr.CodeValidation},
		"fx long cursor": {noAmt, func(c context.Context) error {
			_, err := h.ListFxRates(c, &payrollv1.ListFxRatesRequest{Cursor: strings.Repeat("x", 101)})
			return err
		}, apperr.CodeValidation},
	} {
		if err := c.call(c.ctx); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	if _, err := (&RunHandler{}).ListFxRates(full, &payrollv1.ListFxRatesRequest{}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
	if _, err := (&RunHandler{}).ListGLExports(full, &payrollv1.ListGLExportsRequest{}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
	// A fx list without amount permission is allowed (global rates, no employee amount).
	if _, err := h.ListFxRates(noAmt, &payrollv1.ListFxRatesRequest{}); err != nil {
		t.Fatalf("fx without amount perm: %v", err)
	}
	f.err = apperr.DivisionForbidden(2, "")
	if _, err := h.ListGLExports(full, &payrollv1.ListGLExportsRequest{CompanyId: 2}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("scope: %v", err)
	}
}

// Filters reach the service and rows map as-is (rate = full precision string); next_cursor passes through.
func TestListFxExports_Map(t *testing.T) {
	f := &fakeGL{next: "n1",
		fx: []report.FxRate{{RateDate: "2026-10-01", FromCCY: "IDR", ToCCY: "USD", RateType: "BOOK", Rate: "0.000055561729", Source: "MANUAL"}},
		exps: []report.GLExport{{ID: 5, RunID: 9, CompanyID: 1, YYMM: 202610, Division: "SOLO", JournalType: "GAJI", Status: "PREVIEW", RowCount: 12,
			TotalDebit: "100.00", TotalCredit: "100.00", FileSHA256: "abc", GeneratedBy: "u1", GeneratedAt: "2026-10-26T01:02:03Z"}}}
	h := (&RunHandler{}).WithGL(f)
	ctx := glCtx(t, permReportView, permGLExport, permSalaryAmount)
	fr, err := h.ListFxRates(ctx, &payrollv1.ListFxRatesRequest{FromCcy: "IDR", ToCcy: "USD", RateType: "BOOK", DateFrom: "2026-01-01", DateTo: "2026-12-31", Limit: 5, Cursor: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if f.ff != (report.FxRateFilter{FromCCY: "IDR", ToCCY: "USD", RateType: "BOOK", DateFrom: "2026-01-01", DateTo: "2026-12-31", Limit: 5, Cursor: "c"}) {
		t.Fatalf("fx filter %+v", f.ff)
	}
	if d := fr.GetData()[0]; fr.GetNextCursor() != "n1" || d.GetRate() != "0.000055561729" || d.GetRateDate() != "2026-10-01" || d.GetSource() != "MANUAL" {
		t.Fatalf("fx resp %v", fr)
	}
	er, err := h.ListGLExports(ctx, &payrollv1.ListGLExportsRequest{CompanyId: 1, Division: "SOLO", Yymm: 202610, Status: "PREVIEW", Limit: 7, Cursor: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if f.ef != (report.GLExportFilter{CompanyID: 1, Division: "SOLO", YYMM: 202610, Status: "PREVIEW", Limit: 7, Cursor: "k"}) {
		t.Fatalf("export filter %+v", f.ef)
	}
	if x := er.GetData()[0]; er.GetNextCursor() != "n1" || x.GetId() != 5 || x.GetRunId() != 9 || x.GetYymm() != 202610 || x.GetRowCount() != 12 ||
		x.GetTotalDebit() != "100.00" || x.GetFileSha256() != "abc" || x.GetGeneratedBy() != "u1" || x.GetGeneratedAt() != "2026-10-26T01:02:03Z" {
		t.Fatalf("export resp %v", er)
	}
}

type fakeGLW struct {
	calls int
	mk    report.GLGroupMapKey
	mg    string
	fx    report.FxRate
	mout  report.GLGroupMap
	fxout report.FxRate
	in    report.GLSetupInput
	u     report.GLSetupUpdate
	cl    report.GLSetupClose
	id    int64
	note  string
	ip    string
	out   report.GLSetupProposal
	ch    glsetup.Change
	list  []glsetup.Change
	err   error
}

func (f *fakeGLW) CreateGLSetup(_ context.Context, in report.GLSetupInput, ip string) (report.GLSetupProposal, error) {
	f.calls++
	f.in, f.ip = in, ip
	return f.out, f.err
}

func (f *fakeGLW) UpdateGLSetup(_ context.Context, u report.GLSetupUpdate, ip string) (report.GLSetupProposal, error) {
	f.calls++
	f.u, f.ip = u, ip
	return f.out, f.err
}

func (f *fakeGLW) CloseGLSetup(_ context.Context, c report.GLSetupClose, ip string) (report.GLSetupProposal, error) {
	f.calls++
	f.cl, f.ip = c, ip
	return f.out, f.err
}

func (f *fakeGLW) ListGLSetupChanges(_ context.Context, _ int16, _, _ string) ([]glsetup.Change, error) {
	f.calls++
	return f.list, f.err
}

func (f *fakeGLW) ApproveGLSetupChange(_ context.Context, id int64, note string) (glsetup.Change, error) {
	f.calls++
	f.id, f.note = id, note
	return f.ch, f.err
}

func (f *fakeGLW) RejectGLSetupChange(_ context.Context, id int64, note string) (glsetup.Change, error) {
	f.calls++
	f.id, f.note = id, note
	return f.ch, f.err
}

func (f *fakeGLW) PutGLGroupMap(_ context.Context, in report.GLGroupMapInput, ip string) (report.GLGroupMap, error) {
	f.calls++
	f.mk, f.mg, f.ip = in.GLGroupMapKey, in.GLGroup, ip
	return f.mout, f.err
}

func (f *fakeGLW) DeleteGLGroupMap(_ context.Context, k report.GLGroupMapKey, ip string) (report.GLGroupMap, error) {
	f.calls++
	f.mk, f.ip = k, ip
	return f.mout, f.err
}

func (f *fakeGLW) UpsertFxRate(_ context.Context, in report.FxRate, ip string) (report.FxRate, error) {
	f.calls++
	f.fx, f.ip = in, ip
	return f.fxout, f.err
}

func TestGLSetupWrite_Mapped(t *testing.T) {
	for _, m := range []string{"CreateGLSetup", "UpdateGLSetup", "CloseGLSetup", "PutGLGroupMap", "DeleteGLGroupMap", "UpsertFxRate",
		"ApproveGLSetupChange", "RejectGLSetupChange"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permGLSetup {
			t.Fatalf("%s mapped to %q", m, p)
		}
	}
	if p := rpcPermissions["/payroll.v1.PayrollService/ListGLSetupChanges"]; p != permReportView {
		t.Fatalf("ListGLSetupChanges mapped to %q", p)
	}
}

// Without payroll.gl.setup.update (even with the read permissions) and with an invalid or out-of-scope request nothing
// reaches the service; an unwired handler fails closed.
func TestGLSetupWrite_Rejects(t *testing.T) {
	f := &fakeGLW{}
	h := (&RunHandler{}).WithGLWriter(f)
	reader := glCtx(t, permReportView, permGLExport, permSalaryAmount)
	w := glCtx(t, permGLSetup)
	create := &payrollv1.CreateGLSetupRequest{CompanyId: 1, Division: "SOLO", JournalType: "GAJI", GlGroup: "G", LineKind: "PAYABLE",
		AccountMain: "205012", Drcr: "C", ValidFrom: 202601, Reason: "r"}
	cp := func(mut func(*payrollv1.CreateGLSetupRequest)) *payrollv1.CreateGLSetupRequest {
		c := &payrollv1.CreateGLSetupRequest{}
		*c = payrollv1.CreateGLSetupRequest{CompanyId: create.CompanyId, Division: create.Division, JournalType: create.JournalType,
			GlGroup: create.GlGroup, LineKind: create.LineKind, AccountMain: create.AccountMain, Drcr: create.Drcr, ValidFrom: create.ValidFrom,
			Reason: create.Reason}
		mut(c)
		return c
	}
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"create no perm": {func() error { _, e := h.CreateGLSetup(reader, create); return e }, apperr.CodePermissionDenied},
		"update no perm": {func() error {
			_, e := h.UpdateGLSetup(reader, &payrollv1.UpdateGLSetupRequest{Id: 1, AccountMain: "1", Drcr: "D"})
			return e
		}, apperr.CodePermissionDenied},
		"close no perm": {func() error {
			_, e := h.CloseGLSetup(reader, &payrollv1.CloseGLSetupRequest{Id: 1, ValidTo: 202601})
			return e
		}, apperr.CodePermissionDenied},
		"create no company": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.CompanyId = 0 }))
			return e
		}, apperr.CodeValidation},
		"create bad drcr": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.Drcr = "X" }))
			return e
		}, apperr.CodeValidation},
		"create with valid_to": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.ValidTo = 202612 }))
			return e
		}, apperr.CodeValidation},
		"create no reason": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.Reason = " " }))
			return e
		}, apperr.CodeValidation},
		"create loan kind": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.LineKind = "LOAN_PRINCIPAL" }))
			return e
		}, apperr.CodeValidation},
		"update no reason": {func() error {
			_, e := h.UpdateGLSetup(w, &payrollv1.UpdateGLSetupRequest{Id: 1, AccountMain: "1", Drcr: "D"})
			return e
		}, apperr.CodeValidation},
		"update bad effective": {func() error {
			_, e := h.UpdateGLSetup(w, &payrollv1.UpdateGLSetupRequest{Id: 1, AccountMain: "1", Drcr: "D", Reason: "r", EffectiveYymm: 202613})
			return e
		}, apperr.CodeValidation},
		"close no reason": {func() error {
			_, e := h.CloseGLSetup(w, &payrollv1.CloseGLSetupRequest{Id: 1, ValidTo: 202601})
			return e
		}, apperr.CodeValidation},
		"approve no perm": {func() error {
			_, e := h.ApproveGLSetupChange(reader, &payrollv1.ApproveGLSetupChangeRequest{Id: 1})
			return e
		}, apperr.CodePermissionDenied},
		"reject no perm": {func() error {
			_, e := h.RejectGLSetupChange(reader, &payrollv1.RejectGLSetupChangeRequest{Id: 1, Note: "n"})
			return e
		}, apperr.CodePermissionDenied},
		"approve no id": {func() error {
			_, e := h.ApproveGLSetupChange(w, &payrollv1.ApproveGLSetupChangeRequest{})
			return e
		}, apperr.CodeValidation},
		"reject no note": {func() error {
			_, e := h.RejectGLSetupChange(w, &payrollv1.RejectGLSetupChangeRequest{Id: 1, Note: " "})
			return e
		}, apperr.CodeValidation},
		"list no gl perm": {func() error {
			_, e := h.ListGLSetupChanges(glCtx(t, permReportView), &payrollv1.ListGLSetupChangesRequest{CompanyId: 1, Division: "SOLO"})
			return e
		}, apperr.CodePermissionDenied},
		"list no division": {func() error {
			_, e := h.ListGLSetupChanges(reader, &payrollv1.ListGLSetupChangesRequest{CompanyId: 1})
			return e
		}, apperr.CodeValidation},
		"create division out": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.Division = "JAKARTA" }))
			return e
		}, apperr.CodeDivisionForbidden},
		"create company out": {func() error {
			_, e := h.CreateGLSetup(w, cp(func(c *payrollv1.CreateGLSetupRequest) { c.CompanyId = 2 }))
			return e
		}, apperr.CodeDivisionForbidden},
		"update no id": {func() error {
			_, e := h.UpdateGLSetup(w, &payrollv1.UpdateGLSetupRequest{AccountMain: "1", Drcr: "D"})
			return e
		}, apperr.CodeValidation},
		"close no id": {func() error { _, e := h.CloseGLSetup(w, &payrollv1.CloseGLSetupRequest{ValidTo: 202601}); return e }, apperr.CodeValidation},
	} {
		if err := c.call(); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	if _, err := (&RunHandler{}).CreateGLSetup(w, create); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
}

// A valid call reaches the service with the mapped fields; the PENDING change (and the current row) come back.
func TestGLSetupWrite_Mapped_Calls(t *testing.T) {
	ch := &glsetup.Change{ID: 11, Status: glsetup.StatusPending, RequestedBy: "u1", Proposal: glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert,
		Key:     glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "G", CostGroup: "MGT", ComponentCode: "T01", Kind: "COMPONENT"},
		Account: glsetup.Account{Main: "205012", Sub: "S", DrCr: "C", SubFromEmployee: true}, Effective: 202601, Reason: "r"}}
	f := &fakeGLW{out: report.GLSetupProposal{Change: ch}}
	h := (&RunHandler{}).WithGLWriter(f)
	w := glCtx(t, permGLSetup)
	resp, err := h.CreateGLSetup(w, &payrollv1.CreateGLSetupRequest{CompanyId: 1, Division: "SOLO", JournalType: "GAJI", GlGroup: "G",
		CostGroup: "MGT", ComponentSysid: 5, LineKind: "COMPONENT", AccountMain: "205012", AccountSub: "S", SubFromEmployee: true,
		Drcr: "C", Description: "d", ValidFrom: 202601, Reason: "r"})
	c := resp.GetChange()
	if err != nil || resp.GetData() != nil || c.GetId() != 11 || c.GetStatus() != "PENDING" || c.GetComponentCode() != "T01" ||
		c.GetDrcr() != "C" || c.GetEffectiveYymm() != 202601 || c.GetRequestedBy() != "u1" || !c.GetSubFromEmployee() {
		t.Fatalf("create: %v %+v", err, resp)
	}
	if in := f.in; in.CompanyID != 1 || in.CostGroup != "MGT" || in.ComponentSysid != 5 || !in.SubFromEmployee || in.Reason != "r" || in.AccountSub != "S" {
		t.Fatalf("input %+v", in)
	}
	f.out.Row = report.GLSetup{ID: 7, ValidFrom: 202601}
	if u, err := h.UpdateGLSetup(w, &payrollv1.UpdateGLSetupRequest{Id: 7, AccountMain: "9", Drcr: "D", Description: "x", EffectiveYymm: 202605, Reason: "r"}); err != nil ||
		f.u.ID != 7 || f.u.AccountMain != "9" || f.u.Effective != 202605 || u.GetData().GetId() != 7 || u.GetChange().GetId() != 11 {
		t.Fatalf("update: %v %+v", err, f.u)
	}
	if _, err = h.CloseGLSetup(w, &payrollv1.CloseGLSetupRequest{Id: 7, ValidTo: 202606, Reason: "r"}); err != nil || f.cl != (report.GLSetupClose{ID: 7, ValidTo: 202606, Reason: "r"}) {
		t.Fatalf("close: %v %+v", err, f.cl)
	}
	f.out.Change = nil // same valid_to again: no change
	if cl, err := h.CloseGLSetup(w, &payrollv1.CloseGLSetupRequest{Id: 7, ValidTo: 202606, Reason: "r"}); err != nil || cl.GetChange() != nil || cl.GetData().GetId() != 7 {
		t.Fatalf("close no-op: %v %+v", err, cl)
	}
	f.ch = *ch
	f.ch.Status, f.ch.DecidedBy = glsetup.StatusApplied, "u2"
	if a, err := h.ApproveGLSetupChange(w, &payrollv1.ApproveGLSetupChangeRequest{Id: 11, Note: "ok"}); err != nil || f.id != 11 || f.note != "ok" ||
		a.GetData().GetStatus() != "APPLIED" || a.GetData().GetDecidedBy() != "u2" {
		t.Fatalf("approve: %v %+v", err, a)
	}
	if _, err = h.RejectGLSetupChange(w, &payrollv1.RejectGLSetupChangeRequest{Id: 12, Note: "tidak"}); err != nil || f.id != 12 || f.note != "tidak" {
		t.Fatalf("reject: %v", err)
	}
	f.list = []glsetup.Change{*ch}
	if l, err := h.ListGLSetupChanges(glCtx(t, permReportView, permGLExport), &payrollv1.ListGLSetupChangesRequest{CompanyId: 1, Division: "SOLO"}); err != nil ||
		len(l.GetData()) != 1 || l.GetData()[0].GetId() != 11 {
		t.Fatalf("list: %v %+v", err, l)
	}
	f.err = apperr.New(apperr.CodePermissionDenied, "4-eyes", nil)
	if _, err = h.ApproveGLSetupChange(w, &payrollv1.ApproveGLSetupChangeRequest{Id: 11}); glCode(err) != apperr.CodePermissionDenied {
		t.Fatalf("4-eyes: %v", err)
	}
	f.err = apperr.New(apperr.CodeConflict, "tumpang tindih", nil)
	if _, err = h.CloseGLSetup(w, &payrollv1.CloseGLSetupRequest{Id: 7, ValidTo: 202606, Reason: "r"}); glCode(err) != apperr.CodeConflict {
		t.Fatalf("conflict: %v", err)
	}
}

// T133 (D-98 (4)(5), D-100): without payroll.gl.setup.update, with an invalid or out-of-scope request nothing reaches the
// service (the FX rate is global: only the permission applies in the handler); an unwired handler fails closed.
func TestGLMapFxWrite_Rejects(t *testing.T) {
	f := &fakeGLW{}
	h := (&RunHandler{}).WithGLWriter(f)
	reader := glCtx(t, permReportView, permGLExport, permSalaryAmount)
	w := glCtx(t, permGLSetup)
	put := &payrollv1.PutGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: "L1", GlGroup: "G"}
	del := &payrollv1.DeleteGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: "L1"}
	fx := &payrollv1.UpsertFxRateRequest{RateDate: "2026-10-01", FromCcy: "IDR", ToCcy: "USD", RateType: "BOOK", Rate: "0.000055561729", Source: "MANUAL"}
	cp := func(mut func(*payrollv1.PutGLGroupMapRequest)) *payrollv1.PutGLGroupMapRequest {
		c := &payrollv1.PutGLGroupMapRequest{CompanyId: put.CompanyId, Division: put.Division, Level: put.Level, GlGroup: put.GlGroup}
		mut(c)
		return c
	}
	cd := func(mut func(*payrollv1.DeleteGLGroupMapRequest)) *payrollv1.DeleteGLGroupMapRequest {
		c := &payrollv1.DeleteGLGroupMapRequest{CompanyId: del.CompanyId, Division: del.Division, Level: del.Level}
		mut(c)
		return c
	}
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"put no perm":    {func() error { _, e := h.PutGLGroupMap(reader, put); return e }, apperr.CodePermissionDenied},
		"delete no perm": {func() error { _, e := h.DeleteGLGroupMap(reader, del); return e }, apperr.CodePermissionDenied},
		"fx no perm":     {func() error { _, e := h.UpsertFxRate(reader, fx); return e }, apperr.CodePermissionDenied},
		"put no company": {func() error {
			_, e := h.PutGLGroupMap(w, cp(func(c *payrollv1.PutGLGroupMapRequest) { c.CompanyId = 0 }))
			return e
		}, apperr.CodeValidation},
		"put empty level": {func() error {
			_, e := h.PutGLGroupMap(w, cp(func(c *payrollv1.PutGLGroupMapRequest) { c.Level = "" }))
			return e
		}, apperr.CodeValidation},
		"put dept star": {func() error {
			_, e := h.PutGLGroupMap(w, cp(func(c *payrollv1.PutGLGroupMapRequest) { c.DeptCode = "*" }))
			return e
		}, apperr.CodeValidation},
		"put division out": {func() error {
			_, e := h.PutGLGroupMap(w, cp(func(c *payrollv1.PutGLGroupMapRequest) { c.Division = "JAKARTA" }))
			return e
		}, apperr.CodeDivisionForbidden},
		"put company out": {func() error {
			_, e := h.PutGLGroupMap(w, cp(func(c *payrollv1.PutGLGroupMapRequest) { c.CompanyId = 2 }))
			return e
		}, apperr.CodeDivisionForbidden},
		"delete no company": {func() error {
			_, e := h.DeleteGLGroupMap(w, cd(func(c *payrollv1.DeleteGLGroupMapRequest) { c.CompanyId = 0 }))
			return e
		}, apperr.CodeValidation},
		"delete empty level": {func() error {
			_, e := h.DeleteGLGroupMap(w, cd(func(c *payrollv1.DeleteGLGroupMapRequest) { c.Level = "" }))
			return e
		}, apperr.CodeValidation},
		"delete dept long": {func() error {
			_, e := h.DeleteGLGroupMap(w, cd(func(c *payrollv1.DeleteGLGroupMapRequest) { c.DeptCode = "01234567890" }))
			return e
		}, apperr.CodeValidation},
		"delete division out": {func() error {
			_, e := h.DeleteGLGroupMap(w, cd(func(c *payrollv1.DeleteGLGroupMapRequest) { c.Division = "JAKARTA" }))
			return e
		}, apperr.CodeDivisionForbidden},
		"delete company out": {func() error {
			_, e := h.DeleteGLGroupMap(w, cd(func(c *payrollv1.DeleteGLGroupMapRequest) { c.CompanyId = 2 }))
			return e
		}, apperr.CodeDivisionForbidden},
	} {
		if err := c.call(); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	un := &RunHandler{}
	for name, call := range map[string]func() error{
		"put":    func() error { _, e := un.PutGLGroupMap(w, put); return e },
		"delete": func() error { _, e := un.DeleteGLGroupMap(w, del); return e },
		"fx":     func() error { _, e := un.UpsertFxRate(w, fx); return e },
	} {
		if call() == nil {
			t.Errorf("unconfigured %s must fail", name)
		}
	}
}

// T133 (D-100): dept_code travels from the request to the service key for Put and Delete (empty = all departments), the
// FX rate stays a string, and the row comes back in the message.
func TestGLMapFxWrite_Mapped_Calls(t *testing.T) {
	f := &fakeGLW{
		mout:  report.GLGroupMap{CompanyID: 1, Division: "SOLO", Level: "L1", GLGroup: "G", DeptCode: "HRMC"},
		fxout: report.FxRate{RateDate: "2026-10-01", FromCCY: "IDR", ToCCY: "USD", RateType: "BOOK", Rate: "0.000055561729", Source: "MANUAL"},
	}
	h := (&RunHandler{}).WithGLWriter(f)
	w := glCtx(t, permGLSetup)
	pr, err := h.PutGLGroupMap(w, &payrollv1.PutGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: "L1", GlGroup: "G", DeptCode: "HRMC"})
	if err != nil || pr.GetData().GetDeptCode() != "HRMC" || pr.GetData().GetGlGroup() != "G" {
		t.Fatalf("put: %v %+v", err, pr)
	}
	if k := f.mk; k != (report.GLGroupMapKey{CompanyID: 1, Division: "SOLO", Level: "L1", DeptCode: "HRMC"}) || f.mg != "G" {
		t.Fatalf("put key %+v %q", k, f.mg)
	}
	for dept := range map[string]bool{"": true, "HRMC": true} {
		dr, err := h.DeleteGLGroupMap(w, &payrollv1.DeleteGLGroupMapRequest{CompanyId: 1, Division: "SOLO", Level: "L1", DeptCode: dept})
		if err != nil || dr.GetData().GetLevel() != "L1" {
			t.Fatalf("delete %q: %v %+v", dept, err, dr)
		}
		if f.mk != (report.GLGroupMapKey{CompanyID: 1, Division: "SOLO", Level: "L1", DeptCode: dept}) {
			t.Fatalf("delete key %+v for dept %q", f.mk, dept)
		}
	}
	xr, err := h.UpsertFxRate(w, &payrollv1.UpsertFxRateRequest{RateDate: "2026-10-01", FromCcy: "IDR", ToCcy: "USD", RateType: "BOOK",
		Rate: "0.000055561729", Source: "MANUAL"})
	if err != nil || xr.GetData().GetRate() != "0.000055561729" || f.fx.Rate != "0.000055561729" || f.fx.RateType != "BOOK" {
		t.Fatalf("fx: %v %+v %+v", err, xr, f.fx)
	}
	f.err = apperr.New(apperr.CodeConflict, "final", nil)
	if _, err = h.UpsertFxRate(w, &payrollv1.UpsertFxRateRequest{}); glCode(err) != apperr.CodeConflict {
		t.Fatalf("service error not propagated: %v", err)
	}
}

// T133 review: a missing actor/identity from the FX upsert is UNAUTHENTICATED, not INTERNAL.
func TestUpsertFxRate_NoActorUnauthenticated(t *testing.T) {
	for _, e := range []error{report.ErrNoActor, scope.ErrNoIdentity} {
		f := &fakeGLW{err: e}
		h := (&RunHandler{}).WithGLWriter(f)
		_, err := h.UpsertFxRate(glCtx(t, permGLSetup), &payrollv1.UpsertFxRateRequest{RateDate: "2026-10-01", FromCcy: "IDR", ToCcy: "USD", RateType: "BOOK", Rate: "1", Source: "M"})
		if glCode(err) != apperr.CodeUnauthenticated {
			t.Errorf("%v: got %v", e, err)
		}
	}
}

// T256 review: the note limit counts characters, not bytes.
func TestGLDecideValid_Runes(t *testing.T) {
	if err := glDecideValid(1, strings.Repeat("é", 500), true); err != nil {
		t.Fatalf("500 characters: %v", err)
	}
	if glCode(fail(context.Background(), glDecideValid(1, strings.Repeat("é", 501), false))) != apperr.CodeValidation {
		t.Fatal("501 characters must be VALIDATION")
	}
}
