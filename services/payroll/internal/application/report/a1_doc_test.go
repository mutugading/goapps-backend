package report

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// a1DocData is the fixture of a1_test.go grouped: subject Ani (A-OLD → A-NEW, one with a birth date), Budi, rejected C1/C2 and D.
func a1DocData(t *testing.T) A1Data {
	t.Helper()
	in := a1Fixture()
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	in.Emps[1].DOB = &dob // only the OLD placement has a birth date: the password falls back to it
	for _, e := range []int64{1, 2, 3} {
		in.Emps[e].HasData = true
	}
	in.Emps[1].First, in.Emps[1].Last = 202701, 202706
	in.Emps[2].First, in.Emps[2].Last = 202707, 202712
	in.Emps[3].First, in.Emps[3].Last = 202701, 202701
	in.Salary = []a1Salary{
		{EmpID: 1, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 2, YYMM: 202707, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("500")},
		{EmpID: 4, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")},
		{EmpID: 6, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")},
	}
	return buildA1(in)
}

func TestA1Select(t *testing.T) {
	d := a1DocData(t)
	ani := d.Rows[0]
	if ani.PrimaryNIK != "A-NEW" || ani.DOB == nil || len(ani.Members) != 2 {
		t.Fatalf("identity: primary=%q dob=%v members=%v", ani.PrimaryNIK, ani.DOB, ani.Members)
	}
	// every subject with a placement in the division, once, in NIK order
	rows, err := a1Select(d, "SOLO", "")
	if err != nil || len(rows) != 2 || rows[0].PrimaryNIK != "A-NEW" || rows[1].PrimaryNIK != "B" {
		t.Fatalf("zip selection: %+v err=%v", rows, err)
	}
	if rows, err = a1Select(d, "JAKARTA", ""); err != nil || len(rows) != 0 {
		t.Fatalf("other division: %+v err=%v", rows, err)
	}
	// one NIK: either NIK of the chain gives the subject; the file name NIK is the one asked for
	for _, nik := range []string{"A-OLD", "A-NEW"} {
		if rows, err = a1Select(d, "SOLO", nik); err != nil || len(rows) != 1 || rows[0].PrimaryNIK != "A-NEW" {
			t.Fatalf("nik %s: %+v err=%v", nik, rows, err)
		}
	}
	// rejected subject and unknown NIK are told apart, no NIK in the message
	if _, err = a1Select(d, "SOLO", "C2"); !errors.Is(err, ErrA1Rejected) || strings.Contains(err.Error(), "C2") {
		t.Fatalf("rejected: %v", err)
	}
	if _, err = a1Select(d, "SOLO", "NOPE"); !errors.Is(err, ErrNoRows) || strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err = a1Select(d, "JAKARTA", "A-OLD"); !errors.Is(err, ErrNoRows) {
		t.Fatalf("other division nik: %v", err)
	}
	if n := a1RejectedIn(d, "SOLO"); n != 2 {
		t.Fatalf("rejected in SOLO = %d", n)
	}
}

func TestA1PDFDoc_MapsRow(t *testing.T) {
	d := a1DocData(t)
	ap := time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)
	doc := a1PDFDoc(d.Rows[0], d, "PT Contoh", "A-OLD", "SOLO", ap)
	if !doc.Draft || doc.NIK != "A-OLD" || doc.Nama != "Ani" || doc.Lines[0].String() != "2000" || doc.Masa != "Januari 2027 s.d. Desember 2027" ||
		doc.TaxIDKTP || doc.FullTaxID || strings.Contains(doc.NPWP, "01.234.567") || len(doc.Notes) != 1 {
		t.Fatalf("doc: %+v", doc)
	}
	if b := a1PDFDoc(d.Rows[1], d, "PT Contoh", "B", "SOLO", ap); !b.TaxIDKTP || len(b.Notes) != 0 {
		t.Fatalf("ktp doc: %+v", b)
	}
}
