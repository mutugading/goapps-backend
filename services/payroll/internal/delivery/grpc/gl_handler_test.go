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
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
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
