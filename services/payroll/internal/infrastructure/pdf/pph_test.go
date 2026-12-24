package pdf

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

var pphApproved = time.Date(2027, 2, 3, 9, 0, 0, 0, time.UTC)

func pphPerson() PPHPerson {
	return PPHPerson{Company: "PT Contoh Sintetis", NIK: "Z0001", Nama: "Budi", Division: "SOLO", NPWP: "99.888.777.6-555.000", PTKP: "K1"}
}

func sampleMonthly() PPHMonthly {
	return PPHMonthly{PPHPerson: pphPerson(), PeriodName: "Januari 2027", Category: "B", Band: "5.400.001 - 5.650.000", Rate: "1.5",
		Gross: d("5500000"), THRGross: d("2000000"), PPhTER: d("112500"), Credit: d("30000"), PPh: d("82500"),
		Subsidi: d("-2500"), PPhCompany: d("1000"), Notes: []string{"Catatan sintetis bulanan."}, ApprovedAt: pphApproved}
}

func sampleSettle() PPHDecSettle {
	return PPHDecSettle{PPHPerson: pphPerson(), Year: 2027, PeriodName: "Desember 2027", Bruto: d("96000000"), Pengurang: d("1200000"),
		BiayaJab: d("4800000"), PTKPAmount: d("58500000"), PKP: d("31000000"), PPhYear: d("1550000"), PPhPaid: d("1400000"),
		PPhDec: d("150000"), WorkMonths: 12, Notes: []string{"Catatan sintetis Desember."}, ApprovedAt: pphApproved}
}

func sampleAnnual() PPHAnnual {
	a := PPHAnnual{PPHPerson: pphPerson(), Year: 2027, THRGross: d("5000000"), THRPPh: d("250000"), AdjEarn: d("100000"),
		Notes: []string{"Bulan belum CLOSED tidak ditampilkan."}, ApprovedAt: pphApproved}
	for i := 0; i < 3; i++ {
		a.Months[i] = PPHAnnualMonth{Has: true, Bruto: d("5500000"), PPh: d("82500")}
	}
	return a
}

type pphCase struct {
	name   string
	render func() ([]byte, error)
	want   []string
}

func pphCases() []pphCase {
	return []pphCase{
		{"monthly", func() ([]byte, error) { return RenderPPHMonthly(sampleMonthly()) },
			[]string{"RINCIAN PPh 21 BULANAN", "Januari 2027", "Z0001", "Budi", "SOLO", "K1", "5.500.000,00", "112.500,00", "-30.000,00",
				"82.500,00", "5.400.001 - 5.650.000", "1.5 %", "Subsidi PPh", "-2.500,00", "Catatan sintetis bulanan.", "Budi / Z0001",
				"dibuat otomatis"}},
		{"dec", func() ([]byte, error) { return RenderPPHDecSettle(sampleSettle()) },
			[]string{"PERHITUNGAN PPh 21 AKHIR TAHUN 2027", "Desember 2027", "96.000.000,00", "58.500.000,00", "1.550.000,00", "kurang bayar",
				"150.000,00", "Bulan kerja", "Catatan sintetis Desember.", "Budi / Z0001", "dibuat otomatis"}},
		{"annual", func() ([]byte, error) { return RenderPPHAnnual(sampleAnnual()) },
			[]string{"SLIP PPh 21 TAHUNAN 2027", "Tahun Pajak", "Januari", "Desember", "5.500.000,00", "THR", "Penyesuaian pajak",
				"TOTAL", "Bulan belum CLOSED", "Budi / Z0001", "dibuat otomatis"}},
	}
}

func TestPPHDocsRenderEncryptValidate(t *testing.T) {
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	pw, _ := Password(PolicyDOB, &dob)
	for _, c := range pphCases() {
		t.Run(c.name, func(t *testing.T) {
			a, err := c.render()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := c.render()
			if ContentHash(a) != ContentHash(b) {
				t.Fatal("hash isi tidak stabil antar render")
			}
			if !bytes.HasPrefix(a, []byte("%PDF")) || !bytes.Contains(a, []byte("/MediaBox [0 0 595.28 841.89]")) {
				t.Fatal("bukan A4 portrait")
			}
			if n := bytes.Count(a, []byte("/Type /Page\n")); n != 1 {
				t.Fatalf("halaman = %d, harus 1", n)
			}
			for _, w := range c.want {
				if !bytes.Contains(a, []byte(w)) {
					t.Errorf("tidak ada di PDF: %q", w)
				}
			}
			enc, err := Encrypt(a, pw)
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
		})
	}
}

func TestPPHDocsNPWPMaskedAndDateDeterministic(t *testing.T) {
	for _, c := range pphCases() {
		a, err := c.render()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(a, []byte("99.888.777.6-555.000")) || bytes.Contains(a, []byte("99.888.777")) {
			t.Fatalf("%s: NPWP tidak termask", c.name)
		}
		if !bytes.Contains(a, []byte("**.***.***.*-**5.000")) {
			t.Fatalf("%s: NPWP termask tidak ada", c.name)
		}
		if !bytes.Contains(a, []byte("D:20270203090000")) {
			t.Fatalf("%s: metadata tanggal bukan waktu approve", c.name)
		}
	}
}

func TestMaskNPWP(t *testing.T) {
	for in, want := range map[string]string{"99.888.777.6-555.000": "**.***.***.*-**5.000", "": "", "123": "123", "12345": "*2345"} {
		if got := MaskNPWP(in); got != want {
			t.Errorf("MaskNPWP(%q) = %q, want %q", in, got, want)
		}
		if MaskNPWP(MaskNPWP(in)) != want {
			t.Errorf("MaskNPWP tidak idempoten untuk %q", in)
		}
	}
}

func TestPPHDecSettleLebihBayar(t *testing.T) {
	s := sampleSettle()
	s.PPhDec = d("-75000")
	s.Resign = true
	a, err := RenderPPHDecSettle(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"lebih bayar", "-75.000,00", "resign"} {
		if !bytes.Contains(a, []byte(w)) {
			t.Errorf("tidak ada: %q", w)
		}
	}
}

func TestPPHOptionalRowsOmittedAndNoTHR(t *testing.T) {
	m := sampleMonthly()
	m.THRGross, m.Credit, m.Subsidi, m.PPhCompany = d("0"), d("0"), d("0"), d("0")
	a, err := RenderPPHMonthly(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"THR / Bonus", "Kredit PPh THR", "Subsidi PPh", "Informasi"} {
		if bytes.Contains(a, []byte(w)) {
			t.Errorf("baris opsional tercetak: %q", w)
		}
	}
}

func TestPPHNotesTooManyAndLongNPWP(t *testing.T) {
	m := sampleMonthly()
	for i := 0; i < 80; i++ {
		m.Notes = append(m.Notes, "Catatan sintetis panjang yang berulang supaya halaman penuh.")
	}
	_, err := RenderPPHMonthly(m)
	if !errors.Is(err, ErrTooManyLines) {
		t.Fatalf("err = %v, harus ErrTooManyLines", err)
	}
	if strings.Contains(err.Error(), "Z0001") {
		t.Fatal("pesan error memuat data")
	}
	m = sampleMonthly()
	m.NPWP = strings.Repeat("9", 300)
	if _, err := RenderPPHMonthly(m); err == nil {
		t.Fatal("NPWP yang tidak muat harus gagal")
	}
}

// The slip layout must not change: the hash of the synthetic slip (captured before T110, slip.go untouched) is pinned.
// Update it only on a deliberate slip layout change (or an fpdf upgrade that changes the bytes).
func TestSlipHashUnchangedByPPH(t *testing.T) {
	a, err := Render(sample())
	if err != nil {
		t.Fatal(err)
	}
	const want = "402bcf7732117f26d2e7e9238c998e102a406e5a87646c87b70a8d089562d4e8"
	if got := ContentHash(a); got != want {
		t.Fatalf("hash slip berubah: %s", got)
	}
}
