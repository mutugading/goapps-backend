package report

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

func glScopeCtx(t *testing.T) context.Context {
	t.Helper()
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	return scope.WithIdentity(context.Background(), scope.Identity{UserID: "u", Scopes: []scope.Scope{sc}})
}

// Scope, limit and cursor are checked before any transaction is opened.
func TestGLList_RefusedBeforeTx(t *testing.T) {
	s := NewService(failTx{t}, nil)
	ctx := glScopeCtx(t)
	var ae *apperr.Error
	for name, call := range map[string]func() error{
		"setup company out of scope": func() error { _, _, err := s.ListGLSetups(ctx, GLSetupFilter{CompanyID: 2}); return err },
		"setup division out": func() error {
			_, _, err := s.ListGLSetups(ctx, GLSetupFilter{CompanyID: 1, Division: "JAKARTA"})
			return err
		},
		"setup limit":     func() error { _, _, err := s.ListGLSetups(ctx, GLSetupFilter{CompanyID: 1, Limit: 201}); return err },
		"setup cursor":    func() error { _, _, err := s.ListGLSetups(ctx, GLSetupFilter{CompanyID: 1, Cursor: "x"}); return err },
		"map company out": func() error { _, _, err := s.ListGLGroupMaps(ctx, GLGroupMapFilter{CompanyID: 2}); return err },
		"map cursor": func() error {
			_, _, err := s.ListGLGroupMaps(ctx, GLGroupMapFilter{CompanyID: 1, Cursor: "SOLO|x"})
			return err
		},
		"fx bad ccy":  func() error { _, _, err := s.ListFxRates(ctx, FxRateFilter{FromCCY: "idr"}); return err },
		"fx bad type": func() error { _, _, err := s.ListFxRates(ctx, FxRateFilter{RateType: "X"}); return err },
		"fx bad date": func() error { _, _, err := s.ListFxRates(ctx, FxRateFilter{DateFrom: "2026-13-01"}); return err },
		"fx date order": func() error {
			_, _, err := s.ListFxRates(ctx, FxRateFilter{DateFrom: "2026-02-01", DateTo: "2026-01-01"})
			return err
		},
		"fx limit":        func() error { _, _, err := s.ListFxRates(ctx, FxRateFilter{Limit: 201}); return err },
		"fx cursor":       func() error { _, _, err := s.ListFxRates(ctx, FxRateFilter{Cursor: "2026-01-01|IDR"}); return err },
		"exp company out": func() error { _, _, err := s.ListGLExports(ctx, GLExportFilter{CompanyID: 2}); return err },
		"exp division out": func() error {
			_, _, err := s.ListGLExports(ctx, GLExportFilter{CompanyID: 1, Division: "JAKARTA"})
			return err
		},
		"exp status": func() error { _, _, err := s.ListGLExports(ctx, GLExportFilter{Status: "X"}); return err },
		"exp cursor": func() error { _, _, err := s.ListGLExports(ctx, GLExportFilter{Cursor: "abc"}); return err },
		"exp limit":  func() error { _, _, err := s.ListGLExports(ctx, GLExportFilter{Limit: -1}); return err },
		"no identity": func() error {
			_, _, err := s.ListGLSetups(context.Background(), GLSetupFilter{CompanyID: 1})
			return err
		},
	} {
		if err := call(); err == nil || (name != "no identity" && !errors.As(err, &ae)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGLMapCursor(t *testing.T) {
	g := GLGroupMap{Division: "SOLO", Level: "A|B", DeptCode: ""}
	d, l, p, err := parseGLMapCursor(glMapCursor(g))
	if err != nil || d != "SOLO" || l != "A|B" || p != "" {
		t.Fatalf("roundtrip %q %q %q %v", d, l, p, err)
	}
	if _, _, _, err := parseGLMapCursor("nosep"); err == nil {
		t.Fatal("cursor without separators accepted")
	}
}

func TestGLExportCursor(t *testing.T) {
	at := time.Date(2026, 10, 26, 1, 2, 3, 456789000, time.UTC)
	got, id, err := parseGLExportCursor(glExportCursor(GLExport{ID: 42}, at))
	if err != nil || !got.Equal(at) || id != 42 {
		t.Fatalf("roundtrip %v %d %v", got, id, err)
	}
	for _, c := range []string{"", "1", "x|1", "1|y", "1|-2"} {
		if _, _, err := parseGLExportCursor(c); err == nil {
			t.Errorf("cursor %q accepted", c)
		}
	}
}

func TestFxCursor(t *testing.T) {
	r := FxRate{RateDate: "2026-10-01", FromCCY: "IDR", ToCCY: "USD", RateType: "BOOK"}
	d, f, to, ty, err := parseFxCursor(fxCursor(r))
	if err != nil || d != r.RateDate || f != "IDR" || to != "USD" || ty != "BOOK" {
		t.Fatalf("roundtrip %v", err)
	}
	for _, c := range []string{"", "2026-10-01|IDR|USD", "x|IDR|USD|BOOK", "2026-10-01|ID|USD|BOOK", "2026-10-01|IDR|USD|X"} {
		if _, _, _, _, err := parseFxCursor(c); err == nil {
			t.Errorf("cursor %q accepted", c)
		}
	}
}
