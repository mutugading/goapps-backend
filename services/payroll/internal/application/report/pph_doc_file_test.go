package report

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// T111 (D-93 (4)): packing of the PPh documents. Pure parts only; the database path is in tests/e2e.

func TestPeriodName(t *testing.T) {
	for in, want := range map[int]string{202701: "Januari 2027", 202712: "Desember 2027", 202713: "202713", 202700: "202700"} {
		if got := PeriodName(in); got != want {
			t.Errorf("PeriodName(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDocFileName(t *testing.T) {
	for _, c := range []struct {
		num    int
		letter string
		nik    string
		want   string
	}{{202701, "M", "1001", "202701M1001.pdf"}, {2027, "D", "A9", "2027DA9.pdf"}, {2027, "S", "Z1", "2027SZ1.pdf"}, {202701, "G", "1", "202701G1.pdf"}} {
		got, err := docFileName(c.num, c.letter, c.nik)
		if err != nil || got != c.want {
			t.Errorf("docFileName = %q, %v; want %q", got, err, c.want)
		}
	}
	for _, nik := range []string{"", "../x", `a\b`, "a/b"} {
		if _, err := docFileName(1, "M", nik); err == nil {
			t.Errorf("NIK %q accepted", nik)
		}
	}
}

func TestZipFilesLimitAndLayout(t *testing.T) {
	at := time.Date(2027, 2, 1, 8, 0, 0, 0, time.UTC)
	z := newZipFiles(at, 10)
	if err := z.add("a.pdf", []byte("12345")); err != nil {
		t.Fatal(err)
	}
	if err := z.add("b.pdf", []byte("123456")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("content over the limit: %v", err)
	}
	// content within the limit but the container (headers) pushes it over
	z = newZipFiles(at, 10)
	if err := z.add("a.pdf", []byte("12345")); err != nil {
		t.Fatal(err)
	}
	if _, err := z.finish(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("container over the limit: %v", err)
	}
	z = newZipFiles(at, 1<<20)
	for _, n := range []string{"b.pdf", "a.pdf"} {
		if err := z.add(n, []byte(n)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := z.finish()
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(zr.File) != 2 || zr.File[0].Name != "b.pdf" || zr.File[1].Name != "a.pdf" {
		t.Fatalf("order kept as added: %v %v", err, zr.File)
	}
	for _, f := range zr.File {
		if f.Method != zip.Store || !f.Modified.Equal(at) {
			t.Errorf("%s: method %d mtime %v", f.Name, f.Method, f.Modified)
		}
	}
}

func pphTestPack(nikCount int) (pphPack, map[string]pphPerson) {
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	people := map[string]pphPerson{"N1": {DOB: &dob}, "N2": {}, "N3": {DOB: &dob}}
	niks := []string{"N1", "N2", "N3"}[:nikCount]
	return pphPack{num: 202703, letter: "M", zipName: "pph_monthly_SOLO_202703.zip", niks: niks,
		render: func(i int, _ pphPerson) ([]byte, error) {
			return pdf.RenderPPHMonthly(pdf.PPHMonthly{PPHPerson: pdf.PPHPerson{Company: "PT X", NIK: niks[i], Nama: "N", Division: "SOLO"},
				PeriodName: "Maret 2027", Category: "A", Band: "0 - 5.400.000", Rate: "0.25", ApprovedAt: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)})
		}}, people
}

func TestPPHPackZipAndSingle(t *testing.T) {
	at := time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC)
	pack, people := pphTestPack(3)
	f, err := pack.pack(people, pdf.PolicyDOB, at, false)
	if err != nil {
		t.Fatal(err)
	}
	if f.Rows != 2 || f.Skipped != 1 || f.Name != "pph_monthly_SOLO_202703.zip" {
		t.Fatalf("zip %+v", f)
	}
	zr, err := zip.NewReader(bytes.NewReader(f.Content), int64(len(f.Content)))
	if err != nil || len(zr.File) != 2 || zr.File[0].Name != "202703MN1.pdf" || zr.File[1].Name != "202703MN3.pdf" {
		t.Fatalf("entries %v %v", err, zr.File)
	}
	for _, e := range zr.File {
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		_ = rc.Close() //nolint:errcheck // read side
		if err := pdf.Validate(buf.Bytes(), "07031990"); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
		if err := pdf.Validate(buf.Bytes(), "00000000"); err == nil {
			t.Errorf("%s: wrong password accepted", e.Name)
		}
	}

	one, _ := pphTestPack(1)
	f, err = one.pack(people, pdf.PolicyDOB, at, true)
	if err != nil || f.Name != "202703MN1.pdf" || f.Rows != 1 || pdf.Validate(f.Content, "07031990") != nil {
		t.Fatalf("single %+v %v", f.Name, err)
	}
	noDOB := pphPack{num: 1, letter: "M", niks: []string{"N2"}, render: one.render}
	if _, err = noDOB.pack(people, pdf.PolicyDOB, at, true); !errors.Is(err, ErrNoBirthDate) || strings.Contains(err.Error(), "N2") {
		t.Fatalf("single without birth date: %v", err)
	}
	// everyone without a birth date: an empty file for the caller to word (no zip written)
	f, err = noDOB.pack(people, pdf.PolicyDOB, at, false)
	if err != nil || f.Rows != 0 || f.Skipped != 1 || f.Content != nil {
		t.Fatalf("all skipped %+v %v", f, err)
	}
}

func TestNoDocError(t *testing.T) {
	if err := noDocError(1, 2); !errors.Is(err, ErrPPHMismatch) || !strings.Contains(err.Error(), "tidak cocok: 2") {
		t.Fatalf("mismatch: %v", err)
	}
	if err := noDocError(3, 0); !errors.Is(err, ErrNoRows) || errors.Is(err, ErrPPHMismatch) {
		t.Fatalf("nothing: %v", err)
	}
}
