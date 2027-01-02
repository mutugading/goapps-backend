package subsidy

import (
	"context"
	"errors"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

func readCtx(t *testing.T) context.Context {
	t.Helper()
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	return scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
}

func codeOf(err error) apperr.Code {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// Validation and scope are checked before the database is touched (DB is nil: any query would panic).
func TestRefusedBeforeDB(t *testing.T) {
	s := &Service{}
	ctx := readCtx(t)
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"rules no company":    {func() error { _, e := s.ListRules(ctx, RuleFilter{}); return e }, apperr.CodeValidation},
		"rules bad status":    {func() error { _, e := s.ListRules(ctx, RuleFilter{CompanyID: 1, Status: "X"}); return e }, apperr.CodeValidation},
		"rules bad applies":   {func() error { _, e := s.ListRules(ctx, RuleFilter{CompanyID: 1, AppliesTo: "X"}); return e }, apperr.CodeValidation},
		"rules bad yymm":      {func() error { _, e := s.ListRules(ctx, RuleFilter{CompanyID: 1, YYMM: 202713}); return e }, apperr.CodeValidation},
		"rules other company": {func() error { _, e := s.ListRules(ctx, RuleFilter{CompanyID: 2}); return e }, apperr.CodeDivisionForbidden},
		"ovr no yymm":         {func() error { _, _, e := s.ListOverrides(ctx, OverrideFilter{CompanyID: 1}); return e }, apperr.CodeValidation},
		"ovr bad limit": {func() error {
			_, _, e := s.ListOverrides(ctx, OverrideFilter{CompanyID: 1, YYMM: 202701, Limit: 201})
			return e
		}, apperr.CodeValidation},
		"ovr bad cursor": {func() error {
			_, _, e := s.ListOverrides(ctx, OverrideFilter{CompanyID: 1, YYMM: 202701, Cursor: "zz"})
			return e
		}, apperr.CodeValidation},
		"ovr other company": {func() error { _, _, e := s.ListOverrides(ctx, OverrideFilter{CompanyID: 2, YYMM: 202701}); return e }, apperr.CodeDivisionForbidden},
		"ovr other division": {func() error {
			_, _, e := s.ListOverrides(ctx, OverrideFilter{CompanyID: 1, YYMM: 202701, Division: "JAKARTA"})
			return e
		}, apperr.CodeDivisionForbidden},
	} {
		if got := codeOf(c.call()); got != c.want {
			t.Errorf("%s: code %q, want %q", name, got, c.want)
		}
	}
}

func TestSplitCursor(t *testing.T) {
	if d, n, err := splitCursor("SOLO|N1"); err != nil || d != "SOLO" || n != "N1" {
		t.Fatalf("%q %q %v", d, n, err)
	}
	if d, n, err := splitCursor(""); err != nil || d != "" || n != "" {
		t.Fatalf("empty: %q %q %v", d, n, err)
	}
	for _, bad := range []string{"SOLO", "|N1", "SOLO|"} {
		if _, _, err := splitCursor(bad); codeOf(err) != apperr.CodeValidation {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestStrList(t *testing.T) {
	if v, err := strList("null"); err != nil || v != nil {
		t.Fatalf("null: %v %v", v, err)
	}
	if v, err := strList(`["A","B"]`); err != nil || len(v) != 2 || v[1] != "B" {
		t.Fatalf("list: %v %v", v, err)
	}
}
