package postgres

import (
	"bytes"
	"testing"
)

// D-108 (2)(a): KTPHash memakai kunci yang sama dengan NPWPHash dan hanya menghasilkan hash untuk KTP valid.
func TestKTPHash(t *testing.T) {
	key := []byte("unit-hmac-key-0123456789abcdef012")
	const ktp = "3372010101900001"
	h := KTPHash(key, ktp)
	if len(h) != 32 {
		t.Fatalf("panjang hash %d", len(h))
	}
	// NPWP 16 digit yang sama dengan KTP (format apa pun) = hash identik.
	if !bytes.Equal(h, NPWPHash(key, ktp)) || !bytes.Equal(h, KTPHash(key, "3372 0101-0190.0001")) {
		t.Error("hash KTP harus identik dengan NPWPHash atas 16 digit yang sama")
	}
	if bytes.Equal(h, KTPHash([]byte("other-hmac-key-0123456789abcdef01"), ktp)) {
		t.Error("kunci beda harus hash beda")
	}
	for name, bad := range map[string]string{
		"kosong":                "",
		"15 digit":              "337201010190001",
		"17 digit":              "33720101019000011",
		"satu digit berulang":   "1111111111111111",
		"nol semua":             "0000000000000000",
		"ciphertext base64":     "ab3372010101900001cd==",
		"huruf campur 16 digit": "33720101019000A1",
		"tanpa digit":           "-- --",
	} {
		if got := KTPHash(key, bad); got != nil {
			t.Errorf("%s: harus nil, dapat hash", name)
		}
	}
}
