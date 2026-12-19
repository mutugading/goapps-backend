package distribution

import (
	"context"
	"errors"
	"strings"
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

func TestMaskEmail_Read(t *testing.T) {
	for in, want := range map[string]string{"satu@example.test": "s***@example.test", "a@b.co": "a***@b.co", "noat": "***", "@x.y": "***"} {
		if got := MaskEmail(in); got != want {
			t.Errorf("MaskEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

// last_error holds addresses (SMTP replies echo the recipient): every one is masked, also several in one text.
func TestScrub_LastErrorPatterns(t *testing.T) {
	for _, in := range []string{
		"550 5.1.1 <satu@example.test>: Recipient address rejected",
		"rcpt satu@example.test and dua.x+tag@mail.example.co.id refused",
		"SATU@EXAMPLE.TEST unknown",
	} {
		got := scrub(in)
		if l := strings.ToLower(got); strings.Contains(l, "satu@") || strings.Contains(l, "dua.x+tag@") {
			t.Errorf("address left in %q -> %q", in, got)
		}
		if !strings.Contains(got, "***@") {
			t.Errorf("no masked address in %q -> %q", in, got)
		}
	}
	if got := scrub("connection refused"); got != "connection refused" {
		t.Fatalf("plain text altered: %q", got)
	}
}

func TestReadLimit(t *testing.T) {
	for in, want := range map[int]int{0: 50, 1: 1, 50: 50, 200: 200} {
		if got, err := readLimit(in); err != nil || got != want {
			t.Errorf("readLimit(%d) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []int{-1, 201} {
		if _, err := readLimit(in); codeOf(err) != apperr.CodeValidation {
			t.Errorf("readLimit(%d) = %v, want VALIDATION", in, err)
		}
	}
}

func TestReadCursor(t *testing.T) {
	if v, err := readCursor(""); err != nil || v != 0 {
		t.Fatalf("empty: %d %v", v, err)
	}
	if v, err := readCursor("42"); err != nil || v != 42 {
		t.Fatalf("42: %d %v", v, err)
	}
	for _, in := range []string{"abc", "0", "-3", "1.5", "9999999999999999999"} {
		if _, err := readCursor(in); codeOf(err) != apperr.CodeValidation {
			t.Errorf("cursor %q = %v, want VALIDATION", in, err)
		}
	}
}

// Validation and scope are checked before the database is touched (DB is nil here: any query would panic).
func TestListBatches_RefusedBeforeDB(t *testing.T) {
	s := &Service{}
	ctx := readCtx(t)
	for name, c := range map[string]struct {
		ctx  context.Context
		f    BatchFilter
		want apperr.Code
	}{
		"no company":     {ctx, BatchFilter{}, apperr.CodeValidation},
		"bad status":     {ctx, BatchFilter{CompanyID: 1, Status: "NOPE"}, apperr.CodeValidation},
		"bad yymm":       {ctx, BatchFilter{CompanyID: 1, YYMM: -1}, apperr.CodeValidation},
		"limit too big":  {ctx, BatchFilter{CompanyID: 1, Limit: 201}, apperr.CodeValidation},
		"bad cursor":     {ctx, BatchFilter{CompanyID: 1, Cursor: "x"}, apperr.CodeValidation},
		"long division":  {ctx, BatchFilter{CompanyID: 1, Division: strings.Repeat("A", 31)}, apperr.CodeValidation},
		"company scope":  {ctx, BatchFilter{CompanyID: 2}, apperr.CodeDivisionForbidden},
		"division scope": {ctx, BatchFilter{CompanyID: 1, Division: "JAKARTA"}, apperr.CodeDivisionForbidden},
		"no identity":    {context.Background(), BatchFilter{CompanyID: 1}, ""},
	} {
		_, _, err := s.ListBatches(c.ctx, c.f)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if c.want != "" && codeOf(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}

func TestGetBatchAndItems_RefusedBeforeDB(t *testing.T) {
	s := &Service{}
	ctx := readCtx(t)
	if _, err := s.GetBatch(ctx, 0); codeOf(err) != apperr.CodeValidation {
		t.Fatalf("GetBatch(0) = %v", err)
	}
	for name, f := range map[string]ItemFilter{
		"no batch":   {},
		"bad status": {BatchID: 1, Status: "NOPE"},
		"limit":      {BatchID: 1, Limit: 500},
		"bad cursor": {BatchID: 1, Cursor: "-1"},
	} {
		if _, _, err := s.ListItems(ctx, f); codeOf(err) != apperr.CodeValidation {
			t.Errorf("%s: %v, want VALIDATION", name, err)
		}
	}
}
