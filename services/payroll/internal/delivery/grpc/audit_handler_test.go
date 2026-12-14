package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/auditlog"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeAudit struct {
	calls int
	f     auditlog.Filter
	out   []auditlog.Entry
	next  string
	err   error
}

func (f *fakeAudit) List(_ context.Context, af auditlog.Filter) ([]auditlog.Entry, string, error) {
	f.calls++
	f.f = af
	return f.out, f.next, f.err
}

func TestListAuditLogs_Mapped(t *testing.T) {
	if p := rpcPermissions["/payroll.v1.PayrollService/ListAuditLogs"]; p != "payroll.audit.log.view" {
		t.Fatalf("mapped to %q", p)
	}
}

func TestListAuditLogs_Rejects(t *testing.T) {
	f := &fakeAudit{}
	h := (&RunHandler{}).WithAuditLog(f)
	ctx := glCtx(t, permAuditLogView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	for name, c := range map[string]struct {
		ctx  context.Context
		req  *payrollv1.ListAuditLogsRequest
		want apperr.Code
	}{
		"no permission": {glCtx(t, permReportView), &payrollv1.ListAuditLogsRequest{CompanyId: 1}, apperr.CodePermissionDenied},
		"no company":    {ctx, &payrollv1.ListAuditLogsRequest{}, apperr.CodeValidation},
		"bad limit":     {ctx, &payrollv1.ListAuditLogsRequest{CompanyId: 1, Limit: 201}, apperr.CodeValidation},
		"long actor":    {ctx, &payrollv1.ListAuditLogsRequest{CompanyId: 1, Actor: string(make([]byte, 65))}, apperr.CodeValidation},
		"long cursor":   {ctx, &payrollv1.ListAuditLogsRequest{CompanyId: 1, Cursor: string(make([]byte, 101))}, apperr.CodeValidation},
	} {
		if _, err := h.ListAuditLogs(c.ctx, c.req); code(err) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	if _, err := (&RunHandler{}).ListAuditLogs(ctx, &payrollv1.ListAuditLogsRequest{CompanyId: 1}); code(err) != apperr.CodeInternal {
		t.Fatalf("not configured: %v", err)
	}
}

func TestListAuditLogs_Map(t *testing.T) {
	f := &fakeAudit{next: "5", out: []auditlog.Entry{{ID: 9, At: "2027-03-10T01:02:03Z", Actor: "u", Action: "RUN_COMMIT", Entity: "pyr_run", EntityKey: "3",
		Division: "SOLO", Before: `{"a":1}`, After: `{"a":2}`, IP: "10.0.0.1"}}}
	h := (&RunHandler{}).WithAuditLog(f)
	r, err := h.ListAuditLogs(glCtx(t, permAuditLogView), &payrollv1.ListAuditLogsRequest{CompanyId: 1, Division: "SOLO", Entity: "pyr_run",
		EntityKey: "3", Action: "RUN_COMMIT", Actor: "u", From: "2027-03-01T00:00:00Z", To: "2027-03-10T00:00:00Z", Limit: 5, Cursor: "20"})
	if err != nil || len(r.GetData()) != 1 || r.GetNextCursor() != "5" {
		t.Fatalf("list: %v %v", r, err)
	}
	if f.f.CompanyID != 1 || f.f.Division != "SOLO" || f.f.Entity != "pyr_run" || f.f.EntityKey != "3" || f.f.Action != "RUN_COMMIT" ||
		f.f.Actor != "u" || f.f.From != "2027-03-01T00:00:00Z" || f.f.Limit != 5 || f.f.Cursor != "20" {
		t.Fatalf("filter %+v", f.f)
	}
	x := r.GetData()[0]
	if x.GetId() != 9 || x.GetAt() == "" || x.GetBeforeJson() != `{"a":1}` || x.GetAfterJson() != `{"a":2}` || x.GetIp() != "10.0.0.1" || x.GetDivision() != "SOLO" {
		t.Fatalf("fields %v", x)
	}
}
