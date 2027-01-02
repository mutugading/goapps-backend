package ruleset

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
		"list no company":    {func() error { _, e := s.ListRuleSets(ctx, 0); return e }, apperr.CodeValidation},
		"list other company": {func() error { _, e := s.ListRuleSets(ctx, 2); return e }, apperr.CodeDivisionForbidden},
		"list no identity":   {func() error { _, e := s.ListRuleSets(context.Background(), 1); return e }, ""},
		"get no id":          {func() error { _, e := s.GetRuleSet(ctx, 0, 1, ""); return e }, apperr.CodeValidation},
		"get no company":     {func() error { _, e := s.GetRuleSet(ctx, 1, 0, ""); return e }, apperr.CodeValidation},
		"get long division":  {func() error { _, e := s.GetRuleSet(ctx, 1, 1, "ABCDEFGHIJKLMNOPQRSTUVWXYZABCDE"); return e }, apperr.CodeValidation},
		"get other company":  {func() error { _, e := s.GetRuleSet(ctx, 1, 2, ""); return e }, apperr.CodeDivisionForbidden},
		"get other division": {func() error { _, e := s.GetRuleSet(ctx, 1, 1, "JAKARTA"); return e }, apperr.CodeDivisionForbidden},
	} {
		err := c.call()
		if name == "list no identity" {
			if !errors.Is(err, scope.ErrNoIdentity) {
				t.Errorf("%s = %v, want ErrNoIdentity", name, err)
			}
			continue
		}
		if codeOf(err) != c.want {
			t.Errorf("%s = %v, want %q", name, err, c.want)
		}
	}
}

// The division row wins over the all-divisions row of the same key (loader order); other keys and other divisions stay.
func TestMarkEffective(t *testing.T) {
	cs := []Constant{
		{Key: "A", Value: "1"},
		{Key: "A", Value: "2", Division: "SOLO"},
		{Key: "B", Value: "3"},
		{Key: "C", Value: "4", Division: "SOLO"},
	}
	ps := []Component{
		{Type: "Tunjangan", ID: 1, Division: ""},
		{Type: "Tunjangan", ID: 1, Division: "SOLO"},
		{Type: "Potongan", ID: 1, Division: ""},
		{Type: "Tunjangan", ID: 2, Division: ""},
	}
	MarkEffective(cs, ps, "SOLO")
	wantC := []bool{false, true, true, true}
	wantP := []bool{false, true, true, true}
	for i, w := range wantC {
		if cs[i].Effective != w {
			t.Errorf("constant %d (%s/%s) effective = %v, want %v", i, cs[i].Key, cs[i].Division, cs[i].Effective, w)
		}
	}
	for i, w := range wantP {
		if ps[i].Effective != w {
			t.Errorf("component %d effective = %v, want %v", i, ps[i].Effective, w)
		}
	}
	MarkEffective(cs, ps, "")
	for i := range cs {
		if !cs[i].Effective {
			t.Errorf("no division: constant %d must be effective", i)
		}
	}
	for i := range ps {
		if !ps[i].Effective {
			t.Errorf("no division: component %d must be effective", i)
		}
	}
}

func TestCanonicalJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{}`:                 `{}`,
		`{"b": 2, "a": "x"}`: `{"a":"x","b":2}`,
		`{"rate": 0.500000, "cap": 12345678901234567890.123456789}`: `{"cap":12345678901234567890.123456789,"rate":0.500000}`,
		`{"k": {"z": 1, "y": [1, 2]}}`:                              `{"k":{"y":[1,2],"z":1}}`,
	} {
		got, err := CanonicalJSON(in)
		if err != nil || got != want {
			t.Errorf("CanonicalJSON(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{``, `{`, `{} {}`} {
		if _, err := CanonicalJSON(bad); err == nil {
			t.Errorf("CanonicalJSON(%q) must fail", bad)
		}
	}
}
