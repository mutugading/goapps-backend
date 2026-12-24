package report

import (
	"errors"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func validRD() DivisionText {
	return DivisionText{CompanyID: 1, Division: " SOLO ", BankBranch: " SOLO ", EscrowAccount: "1360000000000",
		Signer1Name: "A", Signer1Title: "Dir", Signer2Name: "B", Signer2Title: "Mgr"}
}

func TestReportDivisionNormalize(t *testing.T) {
	got, err := validRD().normalize()
	if err != nil || got.Division != "SOLO" || got.BankBranch != "SOLO" {
		t.Fatalf("%+v %v", got, err)
	}
	for name, mut := range map[string]func(*DivisionText){
		"company_id":     func(r *DivisionText) { r.CompanyID = 0 },
		"division":       func(r *DivisionText) { r.Division = "  " },
		"bank_branch":    func(r *DivisionText) { r.BankBranch = " " },
		"escrow_account": func(r *DivisionText) { r.EscrowAccount = strings.Repeat("9", 41) },
		"signer1_name":   func(r *DivisionText) { r.Signer1Name = "" },
		"signer1_title":  func(r *DivisionText) { r.Signer1Title = "a\nb" },
		"signer2_name":   func(r *DivisionText) { r.Signer2Name = strings.Repeat("é", 101) },
		"signer2_title":  func(r *DivisionText) { r.Signer2Title = "\t" },
	} {
		r := validRD()
		mut(&r)
		_, err := r.normalize()
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.Code != apperr.CodeValidation || ae.Details["field"] != name {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	r := validRD()
	r.Signer2Name = strings.Repeat("é", 100) // multibyte, exactly 100 characters
	if _, err := r.normalize(); err != nil {
		t.Fatalf("100 runes: %v", err)
	}
}

func TestReportDivisionSameTextAndAudit(t *testing.T) {
	a, _ := validRD().normalize() //nolint:errcheck // valid
	b := a
	b.UpdatedBy = "x"
	if !a.sameText(b) {
		t.Fatal("audit fields must not count as a change")
	}
	b.Signer2Title = "Other"
	if a.sameText(b) {
		t.Fatal("changed title not detected")
	}
	p := a.auditPayload()
	if len(p) != 6 || p["rd_escrow_account"] != "1360000000000" {
		t.Fatalf("%v", p)
	}
}
