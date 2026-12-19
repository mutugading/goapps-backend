package attendance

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
		"list no company":    {func() error { _, _, e := s.ListSnapshots(ctx, SnapshotFilter{}); return e }, apperr.CodeValidation},
		"list bad yymm":      {func() error { _, _, e := s.ListSnapshots(ctx, SnapshotFilter{CompanyID: 1, YYMM: -1}); return e }, apperr.CodeValidation},
		"list bad limit":     {func() error { _, _, e := s.ListSnapshots(ctx, SnapshotFilter{CompanyID: 1, Limit: 201}); return e }, apperr.CodeValidation},
		"list bad cursor":    {func() error { _, _, e := s.ListSnapshots(ctx, SnapshotFilter{CompanyID: 1, Cursor: "x"}); return e }, apperr.CodeValidation},
		"list other company": {func() error { _, _, e := s.ListSnapshots(ctx, SnapshotFilter{CompanyID: 2}); return e }, apperr.CodeDivisionForbidden},
		"list other division": {func() error {
			_, _, e := s.ListSnapshots(ctx, SnapshotFilter{CompanyID: 1, Division: "JAKARTA"})
			return e
		}, apperr.CodeDivisionForbidden},
		"get no id":        {func() error { _, e := s.GetSnapshot(ctx, 0); return e }, apperr.CodeValidation},
		"rows no id":       {func() error { _, _, e := s.ListRows(ctx, RowFilter{}); return e }, apperr.CodeValidation},
		"rows bad kind":    {func() error { _, _, e := s.ListRows(ctx, RowFilter{ID: 1, Kind: "X"}); return e }, apperr.CodeValidation},
		"rows long nik":    {func() error { _, _, e := s.ListRows(ctx, RowFilter{ID: 1, NIK: "1234567890123456"}); return e }, apperr.CodeValidation},
		"rows bad cursor":  {func() error { _, _, e := s.ListRows(ctx, RowFilter{ID: 1, Cursor: "REKAP"}); return e }, apperr.CodeValidation},
		"rows cursor kind": {func() error { _, _, e := s.ListRows(ctx, RowFilter{ID: 1, Cursor: "ZZ:1"}); return e }, apperr.CodeValidation},
		"rows bad limit":   {func() error { _, _, e := s.ListRows(ctx, RowFilter{ID: 1, Limit: -1}); return e }, apperr.CodeValidation},
	} {
		if err := c.call(); codeOf(err) != c.want {
			t.Errorf("%s = %v, want %q", name, err, c.want)
		}
	}
	if _, _, err := s.ListSnapshots(context.Background(), SnapshotFilter{CompanyID: 1}); !errors.Is(err, scope.ErrNoIdentity) {
		t.Errorf("no identity = %v", err)
	}
}

func TestCursors(t *testing.T) {
	if k, n, err := rowCursor("ADD:0001"); err != nil || k != "ADD" || n != "0001" {
		t.Fatalf("row cursor: %q %q %v", k, n, err)
	}
	if k, n, err := rowCursor(""); err != nil || k != "" || n != "" {
		t.Fatalf("empty row cursor: %q %q %v", k, n, err)
	}
	if v, err := idCursor("42"); err != nil || v != 42 {
		t.Fatalf("id cursor: %d %v", v, err)
	}
	if _, err := idCursor("0"); err == nil {
		t.Fatal("id cursor 0 accepted")
	}
}

// Numbers stay literal text (never a float), null = "", nested objects = canonical JSON.
func TestDataMap(t *testing.T) {
	m, err := DataMap(`{"MPAR_DAY_WORK": 25.50, "MPAR_BIG": 12345678901234567890.123456789, "MPAR_NULL": null, "MPAR_TXT": "a", "MPAR_B": true,
		"SCHEDULES": {"z": 1, "a": 2.0}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"MPAR_DAY_WORK": "25.50", "MPAR_BIG": "12345678901234567890.123456789", "MPAR_NULL": "", "MPAR_TXT": "a",
		"MPAR_B": "true", "SCHEDULES": `{"a":2.0,"z":1}`}
	if len(m) != len(want) {
		t.Fatalf("got %v", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
	if _, err = DataMap(`[1]`); err == nil {
		t.Error("non-object accepted")
	}
}
