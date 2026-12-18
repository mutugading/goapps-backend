package grpc

import (
	"context"
	"testing"
	"time"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeReportDiv struct {
	calls int
	in    report.DivisionText
}

func (f *fakeReportDiv) ListReportDivisions(context.Context, int16) ([]report.DivisionText, error) {
	f.calls++
	return []report.DivisionText{{CompanyID: 1, Division: "SOLO", BankBranch: "SOLO", UpdatedAt: time.Date(2041, 1, 2, 3, 4, 5, 0, time.UTC)}}, nil
}

func (f *fakeReportDiv) UpsertReportDivision(_ context.Context, in report.DivisionText, _ string) (report.DivisionText, error) {
	f.calls++
	f.in = in
	return in, nil
}

func TestReportDivision_Mapped(t *testing.T) {
	for m, want := range map[string]string{"ListReportDivisions": permCompanyView, "UpsertReportDivision": permCompanyUpdate} {
		if got := rpcPermissions["/payroll.v1.PayrollService/"+m]; got != want {
			t.Errorf("%s mapped to %q, want %q", m, got, want)
		}
	}
}

func TestReportDivision_PermissionValidationMapping(t *testing.T) {
	f := &fakeReportDiv{}
	h := (&RunHandler{}).WithReportDivisions(f)
	view, upd := glCtx(t, permCompanyView), glCtx(t, permCompanyView, permCompanyUpdate)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	req := &payrollv1.UpsertReportDivisionRequest{CompanyId: 1, Division: "SOLO", BankBranch: "SOLO", EscrowAccount: "9",
		Signer1Name: "A", Signer1Title: "a", Signer2Name: "B", Signer2Title: "b"}

	if _, err := h.UpsertReportDivision(view, req); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("upsert with view only: %v", err)
	}
	if _, err := h.ListReportDivisions(glCtx(t), &payrollv1.ListReportDivisionsRequest{CompanyId: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("list without view: %v", err)
	}
	if _, err := h.ListReportDivisions(view, &payrollv1.ListReportDivisionsRequest{}); code(err) != apperr.CodeValidation {
		t.Fatalf("list without company: %v", err)
	}
	if _, err := h.UpsertReportDivision(upd, &payrollv1.UpsertReportDivisionRequest{CompanyId: 40000}); code(err) != apperr.CodeValidation {
		t.Fatalf("upsert bad company: %v", err)
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	resp, err := h.UpsertReportDivision(upd, req)
	if err != nil || f.in.Signer2Title != "b" || f.in.CompanyID != 1 || resp.GetData().GetEscrowAccount() != "9" {
		t.Fatalf("upsert: %v %+v", err, f.in)
	}
	l, err := h.ListReportDivisions(view, &payrollv1.ListReportDivisionsRequest{CompanyId: 1})
	if err != nil || len(l.GetData()) != 1 || l.GetData()[0].GetUpdatedAt() != "2041-01-02T03:04:05Z" {
		t.Fatalf("list: %v %v", err, l)
	}
	if _, err := (&RunHandler{}).ListReportDivisions(view, &payrollv1.ListReportDivisionsRequest{CompanyId: 1}); code(err) != apperr.CodeInternal {
		t.Fatalf("not wired: %v", err)
	}
}
