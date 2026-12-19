package pdf

import (
	"bytes"
	"github.com/shopspring/decimal"
	"testing"
	"time"
)

func sampleA1(draft bool) A1Doc {
	a := A1Doc{PPHPerson: PPHPerson{Company: "PT Contoh Sintetis", NIK: "Z0001", Nama: "Budi", Division: "SOLO", NPWP: "99.888.777.6-555.000", PTKP: "K1"},
		Year: 2027, Masa: "Januari 2027 s.d. Desember 2027", Unmapped: d("7"), Gap: d("7"), PPhPaid: d("1234567"), Draft: draft,
		Notes: []string{"Catatan sintetis A1."}, ApprovedAt: pphApproved}
	a.Lines = [A1Lines]decimal.Decimal{d("60000000"), d("0"), d("12000000"), d("0"), d("500000"), d("0"), d("5000000"), d("1200000"), d("0")}
	return a
}

func TestRenderA1(t *testing.T) {
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	pw, _ := Password(PolicyDOB, &dob)
	plain, err := RenderA1(sampleA1(true))
	if err != nil {
		t.Fatal(err)
	}
	again, _ := RenderA1(sampleA1(true))
	if ContentHash(plain) != ContentHash(again) {
		t.Fatal("hash isi tidak stabil antar render")
	}
	for _, w := range []string{`BUKTI POTONG PPh 21 TAHUNAN \(1721-A1\) 2027`, "Tahun Pajak", "Z0001", "Budi", "SOLO", "K1", "Gaji/pensiun", "60.000.000,00",
		"77.500.000,00", "Jumlah penghasilan bruto", "Iuran pensiun atau THT/JHT", "1.200.000,00", A1NotComputed, "DRAFT: peta baris belum disetujui Tax",
		"Masa perolehan: Januari 2027 s.d. Desember 2027", "1.234.567,00", "Catatan sintetis A1.", "Budi / Z0001", "dibuat otomatis", "DRAFT"} {
		if !bytes.Contains(plain, []byte(w)) {
			t.Errorf("tidak ada di PDF: %q", w)
		}
	}
	if !bytes.HasPrefix(plain, []byte("%PDF")) || bytes.Count(plain, []byte("/Type /Page\n")) != 1 {
		t.Fatal("bukan satu halaman PDF")
	}
	if !bytes.Contains(plain, []byte("**.***.***.*-**5.000")) || bytes.Contains(plain, []byte("99.888.777")) {
		t.Fatal("NPWP harus termask")
	}
	if !bytes.Contains(plain, []byte("D:20270203090000")) {
		t.Fatal("metadata tanggal bukan waktu approve")
	}
	enc, err := Encrypt(plain, pw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc, []byte("Z0001")) || !bytes.Contains(enc, []byte("/Encrypt")) {
		t.Fatal("PDF tidak terenkripsi")
	}
	if err := Validate(enc, pw); err != nil {
		t.Fatalf("password benar gagal: %v", err)
	}
	if err := Validate(enc, "01011990"); err == nil {
		t.Fatal("password salah lolos")
	}
}

func TestRenderA1FinalFullIDAndKTP(t *testing.T) {
	a := sampleA1(false)
	a.FullTaxID, a.TaxIDKTP, a.NPWP = true, true, "3372010101010001"
	b, err := RenderA1(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`NIK \(KTP\)`, "3372010101010001"} {
		if !bytes.Contains(b, []byte(w)) {
			t.Errorf("tidak ada di PDF: %q", w)
		}
	}
	for _, w := range []string{"DRAFT", "belum disetujui Tax"} {
		if bytes.Contains(b, []byte(w)) {
			t.Errorf("PDF final memuat %q", w)
		}
	}
	// the masked variant never prints the full number
	a.FullTaxID = false
	if b, err = RenderA1(a); err != nil || bytes.Contains(b, []byte("3372010101010001")) || !bytes.Contains(b, []byte("************0001")) {
		t.Fatalf("KTP termask: err=%v", err)
	}
}
