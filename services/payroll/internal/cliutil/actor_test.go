package cliutil

import (
	"context"
	"errors"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

type fakeResolver map[string][]scope.Scope

func (f fakeResolver) Resolve(_ context.Context, userID string) ([]scope.Scope, error) {
	if userID == "boom" {
		return nil, errors.New("db down")
	}
	return f[userID], nil
}

func TestResolveActor(t *testing.T) {
	solo, _ := scope.New(1, "SOLO")
	jkt, _ := scope.New(1, "JAKARTA")
	r := fakeResolver{"alice": {solo}, "carol": {jkt}}
	ctx := context.Background()
	for _, tc := range []struct {
		name, actor string
		code        apperr.Code
		wantUser    string
	}{
		{"dikenal", "alice", "", "alice"},
		{"spasi dipangkas", "  alice ", "", "alice"},
		{"huruf beda = tidak dikenal", "Alice", apperr.CodePermissionDenied, ""},
		{"tak dikenal", "mallory", apperr.CodePermissionDenied, ""},
		{"kosong", " ", apperr.CodeValidation, ""},
		{"divisi lain", "carol", apperr.CodeDivisionForbidden, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := ResolveActor(ctx, r, tc.actor, 1, "SOLO")
			if tc.code == "" {
				if err != nil || id.UserID != tc.wantUser || len(id.Scopes) != 1 {
					t.Fatalf("id=%+v err=%v", id, err)
				}
				return
			}
			var ae *apperr.Error
			if !errors.As(err, &ae) || ae.Code != tc.code {
				t.Fatalf("err = %v, mau kode %s", err, tc.code)
			}
		})
	}
	if _, err := ResolveActor(ctx, r, "boom", 1, "SOLO"); err == nil {
		t.Fatal("galat resolver harus diteruskan")
	}
}
