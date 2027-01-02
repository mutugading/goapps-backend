package report

import (
	"context"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func validGLSetupInput() GLSetupInput {
	return GLSetupInput{CompanyID: 1, Division: "SOLO", JournalType: "GAJI", GLGroup: "G", LineKind: "PAYABLE",
		AccountMain: "205012", DrCr: "C", ValidFrom: 202601, Reason: "akun baru"}
}

func TestGLSetupInput_Validate(t *testing.T) {
	if err := validGLSetupInput().Validate(); err != nil {
		t.Fatalf("valid input: %v", err)
	}
	for name, mut := range map[string]func(*GLSetupInput){
		"company":      func(i *GLSetupInput) { i.CompanyID = 0 },
		"journal type": func(i *GLSetupInput) { i.JournalType = "X" },
		"line kind":    func(i *GLSetupInput) { i.LineKind = "X" },
		"loan kind":    func(i *GLSetupInput) { i.LineKind = "LOAN_PRINCIPAL" },
		"no component": func(i *GLSetupInput) { i.LineKind = "COMPONENT" },
		"payable comp": func(i *GLSetupInput) { i.ComponentSysid = 5 },
		"reason":       func(i *GLSetupInput) { i.Reason = "  " },
		"reason long":  func(i *GLSetupInput) { i.Reason = string(make([]byte, 501)) },
		"division":     func(i *GLSetupInput) { i.Division = "" },
		"gl group":     func(i *GLSetupInput) { i.GLGroup = string(make([]byte, 51)) },
		"cost group":   func(i *GLSetupInput) { i.CostGroup = "0123456789ABCDEF" },
		"component":    func(i *GLSetupInput) { i.ComponentSysid = -1 },
		"account main": func(i *GLSetupInput) { i.AccountMain = "" },
		"account sub":  func(i *GLSetupInput) { i.AccountSub = "012345678901234567890" },
		"drcr":         func(i *GLSetupInput) { i.DrCr = "X" },
		"description":  func(i *GLSetupInput) { i.Description = string(make([]byte, 201)) },
		"from month":   func(i *GLSetupInput) { i.ValidFrom = 202613 },
		"from range":   func(i *GLSetupInput) { i.ValidFrom = 199901 },
		"to set":       func(i *GLSetupInput) { i.ValidTo = 202612 },
	} {
		in := validGLSetupInput()
		mut(&in)
		if !isCode(in.Validate(), apperr.CodeValidation) {
			t.Errorf("%s: want VALIDATION_ERROR, got %v", name, in.Validate())
		}
	}
	in := validGLSetupInput()
	in.LineKind, in.ComponentSysid = "COMPONENT", 5
	if err := in.Validate(); err != nil {
		t.Fatalf("component line: %v", err)
	}
}

func isCode(err error, c apperr.Code) bool {
	ae, ok := err.(*apperr.Error) //nolint:errorlint // test helper: the validators return *apperr.Error directly
	return ok && ae.Code == c
}

func TestGLSetupUpdate_Validate(t *testing.T) {
	ok := GLSetupUpdate{ID: 1, AccountMain: "1", DrCr: "D", Reason: "r"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	ok.Effective = 202701
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, u := range map[string]GLSetupUpdate{
		"id":        {AccountMain: "1", DrCr: "D", Reason: "r"},
		"account":   {ID: 1, DrCr: "D", Reason: "r"},
		"drcr":      {ID: 1, AccountMain: "1", DrCr: "d", Reason: "r"},
		"reason":    {ID: 1, AccountMain: "1", DrCr: "D"},
		"effective": {ID: 1, AccountMain: "1", DrCr: "D", Reason: "r", Effective: 202613},
	} {
		if !isCode(u.Validate(), apperr.CodeValidation) {
			t.Errorf("%s: %v", name, u.Validate())
		}
	}
}

// Validation, scope and an unknown identity are decided before any transaction is opened.
func TestGLSetupWrite_RefusedBeforeTx(t *testing.T) {
	s := NewService(failTx{t}, nil)
	ctx := glScopeCtx(t)
	bad := validGLSetupInput()
	bad.DrCr = "X"
	out := validGLSetupInput()
	out.CompanyID = 2
	jkt := validGLSetupInput()
	jkt.Division = "JAKARTA"
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"create invalid":      {func() error { _, e := s.CreateGLSetup(ctx, bad, ""); return e }, apperr.CodeValidation},
		"create company out":  {func() error { _, e := s.CreateGLSetup(ctx, out, ""); return e }, apperr.CodeDivisionForbidden},
		"create division out": {func() error { _, e := s.CreateGLSetup(ctx, jkt, ""); return e }, apperr.CodeDivisionForbidden},
		"update invalid":      {func() error { _, e := s.UpdateGLSetup(ctx, GLSetupUpdate{}, ""); return e }, apperr.CodeValidation},
		"close bad id":        {func() error { _, e := s.CloseGLSetup(ctx, GLSetupClose{ValidTo: 202601, Reason: "r"}, ""); return e }, apperr.CodeValidation},
		"close bad month": {func() error {
			_, e := s.CloseGLSetup(ctx, GLSetupClose{ID: 1, ValidTo: 202613, Reason: "r"}, "")
			return e
		}, apperr.CodeValidation},
		"close no reason":   {func() error { _, e := s.CloseGLSetup(ctx, GLSetupClose{ID: 1, ValidTo: 202601}, ""); return e }, apperr.CodeValidation},
		"list bad status":   {func() error { _, e := s.ListGLSetupChanges(ctx, 1, "SOLO", "X"); return e }, apperr.CodeValidation},
		"list division out": {func() error { _, e := s.ListGLSetupChanges(ctx, 1, "JAKARTA", ""); return e }, apperr.CodeDivisionForbidden},
		"reject no note":    {func() error { _, e := s.RejectGLSetupChange(ctx, 1, " "); return e }, apperr.CodeValidation},
	} {
		if err := c.call(); !isCode(err, c.want) {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if _, err := s.CreateGLSetup(context.Background(), validGLSetupInput(), ""); err == nil {
		t.Error("create without identity must fail")
	}
	if _, err := s.ApproveGLSetupChange(context.Background(), 1, ""); err == nil {
		t.Error("approve without identity must fail")
	}
}

func TestGLNextYYMM(t *testing.T) {
	for in, want := range map[int]int{202601: 202602, 202611: 202612, 202612: 202701, 209912: 210001} {
		if got := glNextYYMM(in); got != want {
			t.Errorf("glNextYYMM(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestGLSameRow(t *testing.T) {
	if !isCode(glSameRow(nil, 1), apperr.CodeConflict) || !isCode(glSameRow(&glsetup.Line{ID: 2}, 1), apperr.CodeConflict) {
		t.Fatal("a missing or different active row must be CONFLICT")
	}
	if err := glSameRow(&glsetup.Line{ID: 1}, 1); err != nil {
		t.Fatal(err)
	}
}

func TestGLRangeEnd(t *testing.T) {
	if glRangeEnd(0) != glOpenEnd || glRangeEnd(202601) != 202601 {
		t.Fatal("glRangeEnd")
	}
}

// T256 review: the reason limit counts characters (varchar(500)), not bytes.
func TestGLCheckReason_Runes(t *testing.T) {
	if err := glCheckReason(strings.Repeat("é", 500)); err != nil {
		t.Fatalf("500 characters: %v", err)
	}
	if !isCode(glCheckReason(strings.Repeat("é", 501)), apperr.CodeValidation) {
		t.Fatal("501 characters must be VALIDATION")
	}
}
