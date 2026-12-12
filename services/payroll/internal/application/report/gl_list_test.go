package report

import (
	"context"
	"errors"
	"testing"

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
