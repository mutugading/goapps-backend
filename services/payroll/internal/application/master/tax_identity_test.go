package master

import "testing"

// T249 (D-134 (2)): an activation needs a 16-digit NPWP or a valid 16-digit KTP; a 15-digit NPWP alone does not count.
func TestHasTaxIdentity(t *testing.T) {
	const (
		npwp16 = "3372010101010001"
		ktp    = "3372010101010002"
		cipher = "aGVsbG93b3JsZDEyMzQ1Njc4OTAxMjM0NTY3ODkwYWJjZGVmZ2hpag=="
	)
	cases := []struct {
		name      string
		npwp, ktp string
		want      bool
	}{
		{"none", "", "", false},
		{"npwp16 only", npwp16, "", true},
		{"npwp16 formatted", "3372.0101.0101.0001", "", true},
		{"ktp only", "", ktp, true},
		{"both", npwp16, ktp, true},
		{"npwp15 only", "01.234.567.8-901.000", "", false},
		{"npwp15 and ktp", "01.234.567.8-901.000", ktp, true},
		{"ktp too short", "", "337201010101", false},
		{"ktp placeholder", "", "1111111111111111", false},
		{"npwp16 placeholder", "0000000000000000", "", false},
		{"ktp ciphertext", "", cipher, false},
		{"npwp ciphertext", cipher, "", false},
	}
	for _, c := range cases {
		if got := HasTaxIdentity(c.npwp, c.ktp); got != c.want {
			t.Errorf("%s: HasTaxIdentity(%q,%q) = %v, want %v", c.name, c.npwp, c.ktp, got, c.want)
		}
	}
}
