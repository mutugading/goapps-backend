package pdf

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func sampleA1(draft bool) A1Doc {
	a := A1Doc{PPHPerson: PPHPerson{Company: "PT Contoh Sintetis", NIK: "Z0001", Nama: "Budi", Division: "SOLO", NPWP: "99.888.777.6-555.000", PTKP: "K1"},
		Year: 2027, Masa: "Januari 2027 s.d. Desember 2027", Unmapped: d("7"), Gap: d("7"), PPhPaid: d("1234567"), Draft: draft,
		Notes: []string{"Catatan sintetis A1."}, ApprovedAt: pphApproved}
	if draft {
		a.DraftReasons = []string{"peta baris belum disetujui Tax", "baris 9, 11, 12-23 belum dihitung"}
	}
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
		"77.500.000,00", "Jumlah penghasilan bruto", "Iuran pensiun atau THT/JHT", "1.200.000,00", A1NotComputed, "DRAFT: dokumen ini bukan bukti potong resmi", "Alasan: peta baris belum disetujui Tax",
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

// D-127 (5): line 11 prints "belum dihitung", never an amount, even when the row carries one; lines 9, 11 and 12-23 = three
// occurrences.
func TestRenderA1Line11NotComputed(t *testing.T) {
	a := sampleA1(false) // no DRAFT reasons in the notes, so every "belum dihitung" is a line
	a.Lines[8] = d("4321")
	b, err := RenderA1(a)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("4.321,00")) || bytes.Count(b, []byte(A1NotComputed)) != 3 {
		t.Fatalf("line 11: amount printed or %d x %q", bytes.Count(b, []byte(A1NotComputed)), A1NotComputed)
	}
}

// T231 (DoD): the PPh documents leave draft/fullID zero and render byte-identical to before T229/T231 (hashes of T110 output).
func TestPPHRenderUnchanged(t *testing.T) {
	want := map[string]string{
		"monthly": "b679f8275d133ccf6c9ca819f2d713f768a0e52f0a62def6e30c2f10d3a1122b",
		"dec":     "a44e7e958330395cac2a30fde0102b8f0907bd0c773a880c3d21f64d7ddc8d79",
		"annual":  "0b71e91c6c84591c9483fbf92b2855b6a08f15feb8a13ebc487c1717d7720de2",
	}
	for _, c := range pphCases() {
		b, err := c.render()
		if err != nil {
			t.Fatal(err)
		}
		if got := ContentHash(b); got != want[c.name] {
			t.Errorf("%s: hash berubah %s", c.name, got)
		}
		if bytes.Contains(b, []byte("DRAFT")) {
			t.Errorf("%s: DRAFT pada dokumen PPh", c.name)
		}
	}
}

// T231 (f): Password keeps the policy in its own error (internal); the report layer hides it (report.docPassword).
func TestPasswordPolicyError(t *testing.T) {
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	if _, err := Password("CUSTOM", &dob); !errors.Is(err, ErrPolicy) {
		t.Fatalf("policy: %v", err)
	}
}

// T234 (b): Reduced and Gap may be the same amount; the Gap row says it is the total, so it does not read as a duplicate.
func TestRenderA1ReducedAndGapRows(t *testing.T) {
	a := sampleA1(false)
	a.Unmapped, a.Reduced, a.Gap = d("0"), d("20"), d("20")
	plain, err := RenderA1(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"Potongan yang mengurangi baris 1-7", "Total selisih bruto slip PPh tahunan terhadap baris 8", "sudah termasuk yang di atas"} {
		if !bytes.Contains(plain, []byte(w)) {
			t.Errorf("tidak ada di PDF: %q", w)
		}
	}
	a.Reduced = d("0")
	plain, _ = RenderA1(a) //nolint:errcheck // same input rendered above
	if bytes.Contains(plain, []byte("Potongan yang mengurangi baris 1-7")) {
		t.Error("baris Reduced harus hilang saat nol")
	}
}
