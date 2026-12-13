package report

import (
	"context"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func validGLSetupInput() GLSetupInput {
	return GLSetupInput{CompanyID: 1, Division: "SOLO", JournalType: "GAJI", GLGroup: "G", LineKind: "PAYABLE",
		AccountMain: "205012", DrCr: "C", ValidFrom: 202601}
}

func TestGLSetupInput_Validate(t *testing.T) {
	if err := validGLSetupInput().Validate(); err != nil {
		t.Fatalf("valid input: %v", err)
	}
	for name, mut := range map[string]func(*GLSetupInput){
		"company":      func(i *GLSetupInput) { i.CompanyID = 0 },
		"journal type": func(i *GLSetupInput) { i.JournalType = "X" },
		"line kind":    func(i *GLSetupInput) { i.LineKind = "X" },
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
		"to before":    func(i *GLSetupInput) { i.ValidTo = 202512 },
		"to month":     func(i *GLSetupInput) { i.ValidTo = 202613 },
	} {
		in := validGLSetupInput()
		mut(&in)
		if !isCode(in.Validate(), apperr.CodeValidation) {
			t.Errorf("%s: want VALIDATION_ERROR, got %v", name, in.Validate())
		}
	}
	in := validGLSetupInput()
	in.ValidTo = 202601 // valid_to == valid_from is a one-month range
	if err := in.Validate(); err != nil {
		t.Fatalf("one-month range: %v", err)
	}
}

func isCode(err error, c apperr.Code) bool {
	ae, ok := err.(*apperr.Error) //nolint:errorlint // test helper: the validators return *apperr.Error directly
	return ok && ae.Code == c
}

func TestGLSetupUpdate_Validate(t *testing.T) {
	ok := GLSetupUpdate{ID: 1, AccountMain: "1", DrCr: "D"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, u := range map[string]GLSetupUpdate{
		"id":      {AccountMain: "1", DrCr: "D"},
		"account": {ID: 1, DrCr: "D"},
		"drcr":    {ID: 1, AccountMain: "1", DrCr: "d"},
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
		"close bad id":        {func() error { _, e := s.CloseGLSetup(ctx, 0, 202601, ""); return e }, apperr.CodeValidation},
		"close bad month":     {func() error { _, e := s.CloseGLSetup(ctx, 1, 202613, ""); return e }, apperr.CodeValidation},
	} {
		if err := c.call(); !isCode(err, c.want) {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if _, err := s.CreateGLSetup(context.Background(), validGLSetupInput(), ""); err == nil {
		t.Error("create without identity must fail")
	}
}

func TestGLRangeEnd(t *testing.T) {
	if glRangeEnd(0) != glOpenEnd || glRangeEnd(202601) != 202601 {
		t.Fatal("glRangeEnd")
	}
}
