package addition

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
	base := Filter{CompanyID: 1, YYMM: 202701, Division: "SOLO"}
	with := func(mod func(*Filter)) Filter { f := base; mod(&f); return f }
	for name, c := range map[string]struct {
		f    Filter
		want apperr.Code
	}{
		"no company":     {with(func(f *Filter) { f.CompanyID = 0 }), apperr.CodeValidation},
		"bad yymm":       {with(func(f *Filter) { f.YYMM = 202713 }), apperr.CodeValidation},
		"no division":    {with(func(f *Filter) { f.Division = "" }), apperr.CodeValidation},
		"long nik":       {with(func(f *Filter) { f.NIK = "0123456789abcdef" }), apperr.CodeValidation},
		"bad type":       {with(func(f *Filter) { f.Type = "X" }), apperr.CodeValidation},
		"bad component":  {with(func(f *Filter) { f.ComponentID = -1 }), apperr.CodeValidation},
		"bad source":     {with(func(f *Filter) { f.Source = "X" }), apperr.CodeValidation},
		"bad limit":      {with(func(f *Filter) { f.Limit = 201 }), apperr.CodeValidation},
		"bad cursor":     {with(func(f *Filter) { f.Cursor = "zz" }), apperr.CodeValidation},
		"other company":  {with(func(f *Filter) { f.CompanyID = 2 }), apperr.CodeDivisionForbidden},
		"other division": {with(func(f *Filter) { f.Division = "JAKARTA" }), apperr.CodeDivisionForbidden},
	} {
		_, _, _, err := s.List(ctx, c.f)
		if got := codeOf(err); got != c.want {
			t.Errorf("%s: code %q, want %q", name, got, c.want)
		}
	}
}

func TestSplitCursor(t *testing.T) {
	if n, ty, id, err := splitCursor("N1|P|12"); err != nil || n != "N1" || ty != "Potongan" || id != 12 {
		t.Fatalf("%q %q %d %v", n, ty, id, err)
	}
	if n, ty, id, err := splitCursor(""); err != nil || n != "" || ty != "" || id != 0 {
		t.Fatalf("empty: %q %q %d %v", n, ty, id, err)
	}
	if _, _, id, err := splitCursor("N1|T|0"); err != nil || id != 0 {
		t.Fatalf("zero id: %d %v", id, err)
	}
	if _, _, id, err := splitCursor("N1|T|2147483647"); err != nil || id != 2147483647 {
		t.Fatalf("max int32: %d %v", id, err)
	}
	for _, bad := range []string{"N1", "N1|T", "|T|1", "N1|X|1", "N1|T|x", "N1|T|-1", "N1|T|2147483648", "N1|T|99999999999", "N1|T|1|2"} {
		if _, _, _, err := splitCursor(bad); codeOf(err) != apperr.CodeValidation {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
