package master

import (
	"errors"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// T248b (D-134 (6)): master PII input accepts only a 15/16-digit NPWP (or empty), so no row gets an NPWP hash without a kind.
func TestEmployeeSecretsValidateNPWP(t *testing.T) {
	cases := []struct {
		name string
		npwp string
		ok   bool
	}{
		{"empty", "", true},
		{"15 digits formatted", "01.234.567.8-901.000", true},
		{"16 digits", "3372010101010001", true},
		{"16 digits formatted", "3372.0101.0101.0001", true},
		{"14 digits", "12345678901234", false},
		{"17 digits", "33720101010100011", false},
		{"letters only", "abc", false},
		{"placeholder", "0000000000000000", false},
	}
	for _, c := range cases {
		err := EmployeeSecrets{NPWP: c.npwp}.validate()
		if c.ok {
			if err != nil {
				t.Errorf("%s: unexpected error %v", c.name, err)
			}
			continue
		}
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.Code != apperr.CodeValidation || ae.Details[fieldKey] != "npwp" {
			t.Errorf("%s: want VALIDATION on npwp, got %v", c.name, err)
		}
	}
}
