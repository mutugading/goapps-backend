package report

import (
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func TestGLGroupMapInput_Validate(t *testing.T) {
	ok := GLGroupMapInput{GLGroupMapKey: GLGroupMapKey{CompanyID: 1, Division: "SOLO", Level: "L1"}, GLGroup: "G"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	ok.DeptCode = "HRMC" // a dept-specific row is valid too
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*GLGroupMapInput){
		"company":       func(i *GLGroupMapInput) { i.CompanyID = 0 },
		"division":      func(i *GLGroupMapInput) { i.Division = "" },
		"level":         func(i *GLGroupMapInput) { i.Level = "" },
		"level long":    func(i *GLGroupMapInput) { i.Level = strings.Repeat("x", 51) },
		"gl_group":      func(i *GLGroupMapInput) { i.GLGroup = "" },
		"gl_group long": func(i *GLGroupMapInput) { i.GLGroup = strings.Repeat("x", 51) },
		"dept long":     func(i *GLGroupMapInput) { i.DeptCode = "01234567890" },
		"dept star":     func(i *GLGroupMapInput) { i.DeptCode = "*" },
	} {
		in := ok
		in.DeptCode = ""
		mut(&in)
		if !isCode(in.Validate(), apperr.CodeValidation) {
			t.Errorf("%s: %v", name, in.Validate())
		}
	}
}

func validFx() FxRate {
	return FxRate{RateDate: "2026-10-01", FromCCY: "IDR", ToCCY: "USD", RateType: "BOOK", Rate: "0.000055561729", Source: "MANUAL"}
}

func TestFxRate_ValidateWrite(t *testing.T) {
	for _, rate := range []string{"1", "0.000055561729", "123456789012.123456789012", "16500.5", "0.000000000001"} {
		r := validFx()
		r.Rate = rate
		d, err := r.validateWrite()
		if err != nil {
			t.Errorf("%s: %v", rate, err)
		}
		if d.String() != rate {
			t.Errorf("%s parsed as %s", rate, d)
		}
	}
	for name, mut := range map[string]func(*FxRate){
		"13 decimals":     func(r *FxRate) { r.Rate = "0.0000555617291" },
		"13 integer":      func(r *FxRate) { r.Rate = "1234567890123" },
		"zero":            func(r *FxRate) { r.Rate = "0" },
		"zero decimals":   func(r *FxRate) { r.Rate = "0.000000000000" },
		"negative":        func(r *FxRate) { r.Rate = "-1" },
		"exponent":        func(r *FxRate) { r.Rate = "1e-5" },
		"comma":           func(r *FxRate) { r.Rate = "1,5" },
		"empty":           func(r *FxRate) { r.Rate = "" },
		"rate_type":       func(r *FxRate) { r.RateType = "X" },
		"rate_type empty": func(r *FxRate) { r.RateType = "" },
		"date":            func(r *FxRate) { r.RateDate = "2026-13-01" },
		"from lower":      func(r *FxRate) { r.FromCCY = "idr" },
		"to long":         func(r *FxRate) { r.ToCCY = "USDD" },
		"source empty":    func(r *FxRate) { r.Source = "" },
		"source long":     func(r *FxRate) { r.Source = strings.Repeat("x", 31) },
	} {
		r := validFx()
		mut(&r)
		if _, err := r.validateWrite(); !isCode(err, apperr.CodeValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, rt := range []string{"TAX", "BOOK", "PAY"} {
		r := validFx()
		r.RateType = rt
		if _, err := r.validateWrite(); err != nil {
			t.Errorf("%s: %v", rt, err)
		}
	}
}

// Validation, scope and an unknown identity are decided before any transaction is opened.
func TestGLMapFxWrite_RefusedBeforeTx(t *testing.T) {
	s := NewService(failTx{t}, nil)
	ctx := glScopeCtx(t)
	key := GLGroupMapKey{CompanyID: 1, Division: "SOLO", Level: "L1"}
	out := key
	out.CompanyID = 2
	jkt := key
	jkt.Division = "JAKARTA"
	bad := validFx()
	bad.Rate = "0"
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"put invalid": {func() error { _, e := s.PutGLGroupMap(ctx, GLGroupMapInput{GLGroupMapKey: key}, ""); return e }, apperr.CodeValidation},
		"put company": {func() error {
			_, e := s.PutGLGroupMap(ctx, GLGroupMapInput{GLGroupMapKey: out, GLGroup: "G"}, "")
			return e
		}, apperr.CodeDivisionForbidden},
		"put division": {func() error {
			_, e := s.PutGLGroupMap(ctx, GLGroupMapInput{GLGroupMapKey: jkt, GLGroup: "G"}, "")
			return e
		}, apperr.CodeDivisionForbidden},
		"del invalid": {func() error {
			_, e := s.DeleteGLGroupMap(ctx, GLGroupMapKey{CompanyID: 1, Division: "SOLO"}, "")
			return e
		}, apperr.CodeValidation},
		"del dept star": {func() error { k := key; k.DeptCode = "*"; _, e := s.DeleteGLGroupMap(ctx, k, ""); return e }, apperr.CodeValidation},
		"del company":   {func() error { _, e := s.DeleteGLGroupMap(ctx, out, ""); return e }, apperr.CodeDivisionForbidden},
		"del division":  {func() error { _, e := s.DeleteGLGroupMap(ctx, jkt, ""); return e }, apperr.CodeDivisionForbidden},
		"fx invalid":    {func() error { _, e := s.UpsertFxRate(ctx, bad, ""); return e }, apperr.CodeValidation},
	} {
		if err := c.call(); !isCode(err, c.want) {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if _, err := s.UpsertFxRate(t.Context(), validFx(), ""); err == nil {
		t.Error("fx upsert without identity must fail")
	}
}

func TestGLGroupMapKey_EntityKey(t *testing.T) {
	a := GLGroupMapKey{CompanyID: 1, Division: "SOLO", Level: "L1"}
	b := a
	b.DeptCode = "HRMC"
	if a.entityKey() == b.entityKey() {
		t.Fatalf("all-dept and dept rows share the audit key %q", a.entityKey())
	}
}
