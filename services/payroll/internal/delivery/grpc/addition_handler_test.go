package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/addition"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeAddition struct {
	calls  int
	f      addition.Filter
	rows   []addition.Addition
	totals []addition.Total
	next   string
}

func (f *fakeAddition) List(_ context.Context, x addition.Filter) ([]addition.Addition, []addition.Total, string, error) {
	f.calls++
	f.f = x
	return f.rows, f.totals, f.next, nil
}

func TestAddition_Mapped(t *testing.T) {
	if p := rpcPermissions["/payroll.v1.PayrollService/ListAdditions"]; p != permReportView {
		t.Fatalf("ListAdditions mapped to %q", p)
	}
}

func TestAddition_Rejects(t *testing.T) {
	f := &fakeAddition{}
	h := (&RunHandler{}).WithAddition(f)
	ctx := glCtx(t, permReportView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	ok := func() *payrollv1.ListAdditionsRequest {
		return &payrollv1.ListAdditionsRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO"}
	}
	for name, mod := range map[string]func(*payrollv1.ListAdditionsRequest){
		"no company":  func(r *payrollv1.ListAdditionsRequest) { r.CompanyId = 0 },
		"no yymm":     func(r *payrollv1.ListAdditionsRequest) { r.Yymm = 0 },
		"no division": func(r *payrollv1.ListAdditionsRequest) { r.Division = "" },
		"long nik":    func(r *payrollv1.ListAdditionsRequest) { r.Nik = string(make([]byte, 16)) },
		"bad type":    func(r *payrollv1.ListAdditionsRequest) { r.Type = "X" },
		"bad comp":    func(r *payrollv1.ListAdditionsRequest) { r.ComponentId = -1 },
		"bad source":  func(r *payrollv1.ListAdditionsRequest) { r.Source = "X" },
		"bad limit":   func(r *payrollv1.ListAdditionsRequest) { r.Limit = 201 },
		"long cursor": func(r *payrollv1.ListAdditionsRequest) { r.Cursor = string(make([]byte, 101)) },
	} {
		r := ok()
		mod(r)
		if _, err := h.ListAdditions(ctx, r); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	if _, err := (&RunHandler{}).ListAdditions(ctx, ok()); code(err) != apperr.CodeInternal {
		t.Fatalf("unwired: %v", err)
	}
}

func TestAddition_MapAndMask(t *testing.T) {
	f := &fakeAddition{next: "N1|T|3",
		rows: []addition.Addition{{YYMM: 202701, NIK: "N1", Nama: "A", Division: "SOLO", Type: "T", ComponentID: 3, ComponentName: "Bonus",
			Amount: "1500.00", Remarks: "potong 1500 koperasi", Source: "MANUAL", CreatedBy: "u", CreatedAt: "2027-01-02T03:04:05Z"}},
		totals: []addition.Total{{Type: "T", ComponentID: 3, ComponentName: "Bonus", Count: 1, Total: "1500.00"}}}
	h := (&RunHandler{}).WithAddition(f)
	for _, see := range []bool{true, false} {
		ctx := glCtx(t, permReportView)
		if see {
			ctx = glCtx(t, permReportView, permSalaryAmount)
		}
		r, err := h.ListAdditions(ctx, &payrollv1.ListAdditionsRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO", Type: "T", ComponentId: 3,
			Source: "MANUAL", Limit: 10, Nik: "N1"})
		if err != nil || len(r.GetData()) != 1 || len(r.GetTotals()) != 1 || r.GetNextCursor() != "N1|T|3" {
			t.Fatalf("see=%v: %v %v", see, r, err)
		}
		if f.f.CompanyID != 1 || f.f.Division != "SOLO" || f.f.Type != "T" || f.f.ComponentID != 3 || f.f.Source != "MANUAL" || f.f.Limit != 10 || f.f.NIK != "N1" {
			t.Fatalf("filter %+v", f.f)
		}
		want, wantRem := "1500.00", "potong 1500 koperasi"
		if !see {
			want, wantRem = "***", "***"
		}
		if r.GetData()[0].GetRemarks() != wantRem {
			t.Fatalf("see=%v remarks %q, want %q", see, r.GetData()[0].GetRemarks(), wantRem)
		}
		if r.GetData()[0].GetAmount() != want || r.GetTotals()[0].GetTotal() != want || r.GetData()[0].GetNama() != "A" || r.GetTotals()[0].GetComponentName() != "Bonus" {
			t.Fatalf("see=%v row=%v total=%v", see, r.GetData()[0], r.GetTotals()[0])
		}
	}
}
