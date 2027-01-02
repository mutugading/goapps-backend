package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/subsidy"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeSubsidy struct {
	calls int
	rf    subsidy.RuleFilter
	of    subsidy.OverrideFilter
	rules []subsidy.Rule
	ovr   []subsidy.Override
	next  string
	err   error
}

func (f *fakeSubsidy) ListRules(_ context.Context, rf subsidy.RuleFilter) ([]subsidy.Rule, error) {
	f.calls++
	f.rf = rf
	return f.rules, f.err
}

func (f *fakeSubsidy) ListOverrides(_ context.Context, of subsidy.OverrideFilter) ([]subsidy.Override, string, error) {
	f.calls++
	f.of = of
	return f.ovr, f.next, f.err
}

func TestSubsidy_Mapped(t *testing.T) {
	for _, m := range []string{"ListSubsidyRules", "ListSubsidyOverrides"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Fatalf("%s mapped to %q", m, p)
		}
	}
}

func TestSubsidy_Rejects(t *testing.T) {
	f := &fakeSubsidy{}
	h := (&RunHandler{}).WithSubsidy(f)
	ctx := glCtx(t, permReportView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	for name, c := range map[string]func() error{
		"rules no company": func() error { _, e := h.ListSubsidyRules(ctx, &payrollv1.ListSubsidyRulesRequest{}); return e },
		"rules bad yymm": func() error {
			_, e := h.ListSubsidyRules(ctx, &payrollv1.ListSubsidyRulesRequest{CompanyId: 1, Yymm: -1})
			return e
		},
		"ovr no company": func() error {
			_, e := h.ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{Yymm: 202701})
			return e
		},
		"ovr no yymm": func() error {
			_, e := h.ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1})
			return e
		},
		"ovr bad limit": func() error {
			_, e := h.ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1, Yymm: 202701, Limit: 201})
			return e
		},
		"ovr long nik": func() error {
			_, e := h.ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1, Yymm: 202701, Nik: string(make([]byte, 16))})
			return e
		},
	} {
		if err := c(); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	if _, err := (&RunHandler{}).ListSubsidyRules(ctx, &payrollv1.ListSubsidyRulesRequest{CompanyId: 1}); code(err) != apperr.CodeInternal {
		t.Fatalf("rules unwired: %v", err)
	}
	if _, err := (&RunHandler{}).ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1, Yymm: 202701}); code(err) != apperr.CodeInternal {
		t.Fatalf("overrides unwired: %v", err)
	}
}

func TestSubsidy_MapAndMask(t *testing.T) {
	f := &fakeSubsidy{next: "SOLO|N9",
		rules: []subsidy.Rule{{ID: 7, CompanyID: 1, Name: "R", ValidFrom: 202601, Priority: 10, Divisions: []string{"SOLO"}, ConditionExpr: "EMP.x > 1",
			BasisKind: "GROSS_TAX", BasisFallback: "NONE", BasisTag: "t", LimitAmount: "10000000.00", SubsidyKind: "FIXED", SubsidyValue: "5.5",
			SubsidyExpr: "", TargetComponentID: 3, TargetComponentName: "P000", Status: "ACTIVE", AppliesTo: "SALARY"}},
		ovr: []subsidy.Override{{YYMM: 202701, CompanyID: 1, Division: "SOLO", NIK: "N1", RuleID: 7, RuleName: "R", Action: "AMOUNT", Amount: "1500.00", Reason: "x"},
			{YYMM: 202701, CompanyID: 1, Division: "SOLO", NIK: "N2", Action: "EXCLUDE", Reason: "y"}}}
	h := (&RunHandler{}).WithSubsidy(f)
	for _, see := range []bool{true, false} {
		ctx := glCtx(t, permReportView)
		if see {
			ctx = glCtx(t, permReportView, permSalaryAmount)
		}
		rr, err := h.ListSubsidyRules(ctx, &payrollv1.ListSubsidyRulesRequest{CompanyId: 1, Status: "ACTIVE", AppliesTo: "SALARY", Yymm: 202701})
		if err != nil || len(rr.GetData()) != 1 {
			t.Fatalf("rules: %v %v", rr, err)
		}
		if f.rf.CompanyID != 1 || f.rf.Status != "ACTIVE" || f.rf.AppliesTo != "SALARY" || f.rf.YYMM != 202701 {
			t.Fatalf("filter %+v", f.rf)
		}
		x := rr.GetData()[0]
		wantLimit, wantVal := "10000000.00", "5.5"
		if !see {
			wantLimit, wantVal = "***", "***"
		}
		if x.GetLimitAmount() != wantLimit || x.GetSubsidyValue() != wantVal || x.GetTargetComponentName() != "P000" || x.GetConditionExpr() != "EMP.x > 1" ||
			len(x.GetDivisions()) != 1 || x.GetSubsidyExpr() != "" {
			t.Fatalf("see=%v rule %v", see, x)
		}
		or, err := h.ListSubsidyOverrides(ctx, &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1, Yymm: 202701, Division: "SOLO", Limit: 2})
		if err != nil || len(or.GetData()) != 2 || or.GetNextCursor() != "SOLO|N9" || f.of.Division != "SOLO" || f.of.Limit != 2 {
			t.Fatalf("overrides: %v %v", or, err)
		}
		wantAmt := "1500.00"
		if !see {
			wantAmt = "***"
		}
		if or.GetData()[0].GetAmount() != wantAmt || or.GetData()[1].GetAmount() != "" {
			t.Fatalf("see=%v amounts %q %q", see, or.GetData()[0].GetAmount(), or.GetData()[1].GetAmount())
		}
	}
}
