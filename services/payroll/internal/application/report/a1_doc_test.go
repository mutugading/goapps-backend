package report

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// a1DocData is the fixture of a1_test.go grouped: subject Ani (A-OLD → A-NEW, one with a birth date), Budi, C1 split off the C1/C2 conflict (D-134 (5)), rejected D.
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
	if err != nil || len(rows) != 3 || rows[0].PrimaryNIK != "A-NEW" || rows[1].PrimaryNIK != "B" || rows[2].PrimaryNIK != "C1" {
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
	if _, err = a1Select(d, "SOLO", "D"); !errors.Is(err, ErrA1Rejected) || strings.Contains(err.Error(), "(D)") {
		t.Fatalf("rejected: %v", err)
	}
	if _, err = a1Select(d, "SOLO", "NOPE"); !errors.Is(err, ErrNoRows) || strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err = a1Select(d, "JAKARTA", "A-OLD"); !errors.Is(err, ErrNoRows) {
		t.Fatalf("other division nik: %v", err)
	}
	// the conflict is split, not rejected: C1 has its own document with the CEK TAX note, C2 (no data) has none
	if rows, err = a1Select(d, "SOLO", "C1"); err != nil || len(rows) != 1 || !rows[0].IDConflict {
		t.Fatalf("conflict C1: %+v err=%v", rows, err)
	}
	if doc := a1PDFDoc(rows[0], d, "PT Contoh", "C1", "SOLO", time.Time{}); !strings.Contains(strings.Join(doc.Notes, " "), "D-134 (5)") {
		t.Fatalf("conflict note: %v", doc.Notes)
	}
	if _, err = a1Select(d, "SOLO", "C2"); !errors.Is(err, ErrNoRows) {
		t.Fatalf("conflict C2 without data: %v", err)
	}
	if n := a1RejectedIn(d, "SOLO"); n != 1 {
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

// T231: a subject with placements in two divisions is packed once per division zip, named with the NIK it has there (NIKIn);
// the PDF notes list the open months of its divisions and the "wider than YTD" flag (D-127 (3)(6)).
func TestA1_TwoDivisionsAndNotes(t *testing.T) {
	in := a1Fixture()
	in.Divisions = []string{"JAKARTA", "SOLO"}
	in.Emps[7] = &a1Emp{ID: 7, NIK: "A-JKT", Div: "JAKARTA", NPWP16Hash: "aa", HasData: true, First: 202708, Last: 202712}
	in.Edges = append(in.Edges, [2]int64{7, 7}, [2]int64{7, 1})
	for _, e := range []int64{1, 2} {
		in.Emps[e].HasData = true
	}
	in.Emps[1].First, in.Emps[1].Last = 202701, 202706
	in.Emps[2].First, in.Emps[2].Last = 202707, 202707
	in.Salary = []a1Salary{
		{EmpID: 1, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 2, YYMM: 202707, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 7, YYMM: 202708, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
	}
	in.OpenMonths = []A1OpenMonth{{YYMM: 202703, Div: "JAKARTA", Status: "APPROVED"}, {YYMM: 202704, Div: "BALI", Status: "DRAFT"}}
	d := buildA1(in)
	ani := d.Rows[0]
	if len(ani.Members) != 3 || ani.PrimaryNIK != "A-JKT" || strings.Join(ani.Divs(), ",") != "JAKARTA,SOLO" || !ani.WiderThanYTD {
		t.Fatalf("subject: %+v", ani)
	}
	for div, want := range map[string]string{"JAKARTA": "A-JKT", "SOLO": "A-NEW"} {
		if n, ok := ani.NIKIn(div); !ok || n != want {
			t.Fatalf("NIKIn(%s) = %q %v", div, n, ok)
		}
		rows, err := a1Select(d, div, "")
		if err != nil || len(rows) == 0 || rows[0].PrimaryNIK != "A-JKT" {
			t.Fatalf("zip %s: %+v %v", div, rows, err)
		}
		name, err := docFileName(d.Year, letterA1, want)
		if err != nil || name != "2027A"+want+".pdf" {
			t.Fatalf("name %s: %q %v", div, name, err)
		}
	}
	doc := a1PDFDoc(ani, d, "PT Contoh", "A-NEW", "SOLO", time.Date(2028, 1, 5, 0, 0, 0, 0, time.UTC))
	notes := strings.Join(doc.Notes, "|")
	if !strings.Contains(notes, "Maret 2027 (JAKARTA)") || strings.Contains(notes, "BALI") || !strings.Contains(notes, "D-127 (6)") ||
		len(doc.DraftReasons) == 0 {
		t.Fatalf("notes: %v reasons %v", doc.Notes, doc.DraftReasons)
	}
	if got := a1OpenText(make([]A1OpenMonth, 8)); !strings.HasSuffix(got, "dan 2 lainnya") {
		t.Fatalf("open text: %q", got)
	}
}

// T231 (f): an unsupported password policy is ErrPasswordPolicy without the policy code; a missing birth date passes through.
func TestDocPassword(t *testing.T) {
	dob := time.Date(1990, 3, 7, 0, 0, 0, 0, time.UTC)
	if pw, err := docPassword("DOB_DDMMYYYY", &dob); err != nil || pw != "07031990" {
		t.Fatalf("dob: %q %v", pw, err)
	}
	if _, err := docPassword("NIK_DOB", &dob); !errors.Is(err, ErrPasswordPolicy) || strings.Contains(err.Error(), "NIK_DOB") {
		t.Fatalf("policy: %v", err)
	}
	if _, err := docPassword("DOB_DDMMYYYY", nil); errors.Is(err, ErrPasswordPolicy) || err == nil {
		t.Fatalf("no dob: %v", err)
	}
}

// T234 (a): a subject with placements in two divisions gets one approval time (that of the latest last month), whatever
// division the download is for; a single-division subject keeps its own division's time.
func TestA1HeadApprovedAt(t *testing.T) {
	jun := time.Date(2027, 7, 5, 10, 0, 0, 0, time.UTC)
	dec := time.Date(2028, 1, 3, 10, 0, 0, 0, time.UTC)
	d := A1Data{Year: 2027, LastMonths: map[string]int{"JAKARTA": 202706, "SOLO": 202712}}
	h := a1Head{approved: map[string]time.Time{"JAKARTA": jun, "SOLO": dec}}
	both := A1Row{Members: []A1Member{{NIK: "A", Div: "JAKARTA"}, {NIK: "B", Div: "SOLO"}}}
	if got := h.approvedAt(d, both); !got.Equal(dec) {
		t.Fatalf("two divisions: %v, want %v", got, dec)
	}
	if got := h.approvedAt(d, A1Row{Members: []A1Member{{NIK: "A", Div: "JAKARTA"}}}); !got.Equal(jun) {
		t.Fatalf("JAKARTA only: %v, want %v", got, jun)
	}
	// no approval recorded: the fixed 31 December, never the wall clock
	if got := (a1Head{approved: map[string]time.Time{}}).approvedAt(d, both); !got.Equal(time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("fallback: %v", got)
	}
	if got := h.zipTime(d, []A1Row{{Members: []A1Member{{NIK: "A", Div: "JAKARTA"}}}, both}); !got.Equal(dec) {
		t.Fatalf("zip time: %v", got)
	}
}
