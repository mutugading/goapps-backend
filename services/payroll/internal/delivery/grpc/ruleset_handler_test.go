package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/ruleset"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeRules struct {
	calls    int
	company  int16
	id       int
	division string
	list     []ruleset.RuleSet
	detail   ruleset.Detail
	err      error
}

func (f *fakeRules) ListRuleSets(_ context.Context, c int16) ([]ruleset.RuleSet, error) {
	f.calls++
	f.company = c
	return f.list, f.err
}

func (f *fakeRules) GetRuleSet(_ context.Context, id int, c int16, div string) (ruleset.Detail, error) {
	f.calls++
	f.id, f.company, f.division = id, c, div
	return f.detail, f.err
}

func TestRuleSetRPCs_Mapped(t *testing.T) {
	for _, m := range []string{"ListRuleSets", "GetRuleSet"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Errorf("%s mapped to %q", m, p)
		}
	}
}

// Validation happens before the service; nothing reaches it for a refused request; not wired = INTERNAL.
func TestRuleSetRPCs_Rejects(t *testing.T) {
	f := &fakeRules{}
	h := (&RunHandler{}).WithRuleSets(f)
	ctx := glCtx(t, permReportView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"list no company": {func() error { _, e := h.ListRuleSets(ctx, &payrollv1.ListRuleSetsRequest{}); return e }, apperr.CodeValidation},
		"list company hi": {func() error { _, e := h.ListRuleSets(ctx, &payrollv1.ListRuleSetsRequest{CompanyId: 40000}); return e }, apperr.CodeValidation},
		"get no id":       {func() error { _, e := h.GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{CompanyId: 1}); return e }, apperr.CodeValidation},
		"get no company":  {func() error { _, e := h.GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{Id: 1}); return e }, apperr.CodeValidation},
		"get long div": {func() error {
			_, e := h.GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{Id: 1, CompanyId: 1, Division: "ABCDEFGHIJKLMNOPQRSTUVWXYZABCDE"})
			return e
		}, apperr.CodeValidation},
		"list unwired": {func() error {
			_, e := (&RunHandler{}).ListRuleSets(ctx, &payrollv1.ListRuleSetsRequest{CompanyId: 1})
			return e
		}, apperr.CodeInternal},
		"get unwired": {func() error {
			_, e := (&RunHandler{}).GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{Id: 1, CompanyId: 1})
			return e
		}, apperr.CodeInternal},
	} {
		if err := c.call(); code(err) != c.want {
			t.Errorf("%s = %v, want %q", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service reached %d times by refused requests", f.calls)
	}
}

func TestRuleSetRPCs_Map(t *testing.T) {
	f := &fakeRules{
		list: []ruleset.RuleSet{{ID: 2, Name: "v2", EffectiveFrom: 202701, Status: "DRAFT"},
			{ID: 1, Name: "v1", EffectiveFrom: 200001, LegacyCompat: true, Status: "ACTIVE", ApprovedBy: "x", ApprovedAt: "2026-01-02T03:04:05Z"}},
		detail: ruleset.Detail{
			RuleSet:    ruleset.RuleSet{ID: 1, Name: "v1", Status: "ACTIVE"},
			Constants:  []ruleset.Constant{{Key: "KES_MAX", Value: "12000000.000000", Division: "SOLO", Effective: true}, {Key: "PEN_MAX", Value: "9000000.000000"}},
			Components: []ruleset.Component{{Type: "Tunjangan", ID: 7, Name: "Gaji", Formula: "F", ParamsJSON: `{"a":"1"}`, RemarkTpl: "r", Effective: true}},
		},
	}
	h := (&RunHandler{}).WithRuleSets(f)
	ctx := glCtx(t, permReportView)
	l, err := h.ListRuleSets(ctx, &payrollv1.ListRuleSetsRequest{CompanyId: 1})
	if err != nil || len(l.GetData()) != 2 || f.company != 1 {
		t.Fatalf("list: %v %v", l, err)
	}
	if x := l.GetData()[1]; x.GetId() != 1 || !x.GetLegacyCompat() || x.GetApprovedBy() != "x" || x.GetApprovedAt() != "2026-01-02T03:04:05Z" || x.GetEffectiveFrom() != 200001 {
		t.Fatalf("rule set fields %v", x)
	}
	g, err := h.GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{Id: 1, CompanyId: 1, Division: "SOLO"})
	if err != nil || f.id != 1 || f.division != "SOLO" {
		t.Fatalf("get: %v %v (id %d div %q)", g, err, f.id, f.division)
	}
	if len(g.GetConstants()) != 2 || g.GetConstants()[0].GetValue() != "12000000.000000" || !g.GetConstants()[0].GetEffective() || g.GetConstants()[1].GetEffective() {
		t.Fatalf("constants %v", g.GetConstants())
	}
	if c := g.GetComponents(); len(c) != 1 || c[0].GetName() != "Gaji" || c[0].GetParamsJson() != `{"a":"1"}` || c[0].GetId() != 7 || !c[0].GetEffective() {
		t.Fatalf("components %v", c)
	}
	f.err = apperr.New(apperr.CodeNotFound, "rule set tidak ditemukan", nil)
	if _, err = h.GetRuleSet(ctx, &payrollv1.GetRuleSetRequest{Id: 9, CompanyId: 1}); (func() apperr.Code { c, _ := CodeFromError(err); return c })() != apperr.CodeNotFound {
		t.Fatalf("not found: %v", err)
	}
}
