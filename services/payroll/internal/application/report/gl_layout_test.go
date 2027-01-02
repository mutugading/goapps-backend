package report

import (
	"bytes"
	"encoding/csv"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// legacyCSV is the CSV writer as it was before D-98 (6) (fixed order, fixed header), kept as the byte reference.
func legacyCSV(t *testing.T, j GLJournal) []byte {
	t.Helper()
	var b bytes.Buffer
	cw := csv.NewWriter(&b)
	cw.UseCRLF = true
	if err := cw.Write([]string{"No.", "Processing Month", "Dept", "Status", "Level Status", "MGT MB Contract", "Main Account",
		"Sub Account", "Dr / Cr", "Description", "FC Amount", "Exchange Rate", "LC Amount"}); err != nil {
		t.Fatal(err)
	}
	for i, r := range j.Rows {
		if err := cw.Write([]string{strconv.Itoa(i + 1), strconv.Itoa(j.YYMM), r.Dept, r.Group, r.Group, r.MGTMB(), r.Main, r.Sub,
			r.DrCr, r.Desc, r.FC.StringFixed(2), j.Rate.String(), r.LC.StringFixed(2)}); err != nil {
			t.Fatal(err)
		}
	}
	cw.Flush()
	return b.Bytes()
}

func uploadRows(t *testing.T, j GLJournal) [][]string {
	t.Helper()
	var x bytes.Buffer
	if err := WriteGL(j, &x); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(&x)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.GetRows(SheetUpload)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestDefaultGLLayout_Valid(t *testing.T) {
	l := DefaultGLLayout()
	if err := l.Validate(); err != nil || len(l) != 13 {
		t.Fatalf("default layout: %d %v", len(l), err)
	}
	if got := strings.Join(l.Headers(), "|"); got != strings.Join(glUploadCols, "|") {
		t.Errorf("headers %s", got)
	}
}

// The default layout (journal built without one, or with the seed layout) equals the old fixed output.
func TestGLLayout_DefaultByteIdentical(t *testing.T) {
	j := csvJournal(t)
	want := legacyCSV(t, j)
	var got bytes.Buffer
	if err := WriteGLCSV(j, &got); err != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("csv differs (%v):\n%q\n%q", err, got.Bytes(), want)
	}
	if len(j.Layout) != 13 { // BuildGL fills the default layout
		t.Fatalf("journal layout = %d columns", len(j.Layout))
	}
	j2 := j
	j2.Layout = nil // no layout at all: still the default
	got.Reset()
	if err := WriteGLCSV(j2, &got); err != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("csv without layout differs (%v)", err)
	}
	a, b := uploadRows(t, j), uploadRows(t, j2)
	if len(a) != len(b) || len(a) != len(j.Rows)+4 {
		t.Fatalf("rows %d %d", len(a), len(b))
	}
	for i := range a {
		if strings.Join(a[i], "|") != strings.Join(b[i], "|") {
			t.Errorf("row %d: %v vs %v", i, a[i], b[i])
		}
	}
	if strings.Join(a[3], "|") != strings.Join(glUploadCols, "|") {
		t.Errorf("header row %v", a[3])
	}
}

func customLayout() GLLayout {
	l := DefaultGLLayout()
	l[0], l[12] = l[12], l[0] // lc first, no. last
	l[1].Header = "Periode"
	l[11].Header = "Kurs"
	return l
}

func TestGLLayout_CustomOrderAndHeader(t *testing.T) {
	j := csvJournal(t)
	j.Layout = customLayout()
	var cb bytes.Buffer
	if err := WriteGLCSV(j, &cb); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&cb).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(recs[0], "|"); got != "LC Amount|Periode|Dept|Status|Level Status|MGT MB Contract|Main Account|Sub Account|Dr / Cr|Description|FC Amount|Kurs|No." {
		t.Fatalf("csv header %s", got)
	}
	std := strings.Split(string(legacyCSV(t, j)), "\r\n")
	for i, r := range j.Rows {
		rec := recs[i+1]
		leg, err := csv.NewReader(strings.NewReader(std[i+1])).Read()
		if err != nil {
			t.Fatal(err)
		}
		// same cell per field, only moved: first column = old last, last = old first
		if rec[0] != leg[12] || rec[12] != leg[0] || rec[1] != leg[1] || rec[10] != leg[10] || rec[11] != leg[11] || rec[3] != r.Group {
			t.Errorf("row %d = %q (legacy %q)", i, rec, leg)
		}
	}
	rows := uploadRows(t, j)
	if rows[3][0] != "LC Amount" || rows[3][1] != "Periode" || rows[3][12] != "No." || rows[4][12] != "1" {
		t.Errorf("sheet header/first row %v / %v", rows[3], rows[4])
	}
	// the title rows and the Check sheet are untouched
	if rows[0][0] != "SALARY SETUP Gaji" || rows[2][0] != "Processing Month 202610" {
		t.Errorf("title rows %v %v", rows[0], rows[2])
	}
}

func TestGLLayout_Validate(t *testing.T) {
	missing := DefaultGLLayout()[:12]
	dup := DefaultGLLayout()
	dup[12].Key = "no"
	unknown := DefaultGLLayout()
	unknown[3].Key = "xx"
	blank := DefaultGLLayout()
	blank[5].Header = "  "
	extra := append(DefaultGLLayout(), GLLayoutCol{Key: "no", Header: "x"})
	for name, l := range map[string]GLLayout{"missing": missing, "dup": dup, "unknown": unknown, "blank": blank, "extra": extra} {
		err := l.Validate()
		ge, ok := err.(*GLError) //nolint:errorlint // exact type asserted
		if !ok || len(ge.Problems) != 1 || ge.Problems[0].Code != GLLayoutInvalid {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// writers and BuildGL refuse a broken layout (no silent fallback)
	in := glBase()
	in.Layout = dup
	if _, err := build(in); err == nil || !strings.Contains(err.Error(), GLLayoutInvalid) {
		t.Errorf("BuildGL with duplicate key: %v", err)
	}
	j := csvJournal(t)
	j.Layout = missing
	var b bytes.Buffer
	if err := WriteGLCSV(j, &b); err == nil || b.Len() != 0 {
		t.Errorf("WriteGLCSV with missing key: %v (%d bytes)", err, b.Len())
	}
	if err := WriteGL(j, &b); err == nil || b.Len() != 0 {
		t.Errorf("WriteGL with missing key: %v (%d bytes)", err, b.Len())
	}
}

func TestBuildGL_CustomLayoutKept(t *testing.T) {
	in := glBase()
	in.Layout = customLayout()
	j, err := build(in)
	if err != nil || j.Layout[0].Key != "lc" {
		t.Fatalf("layout not carried: %v %v", err, j.Layout)
	}
}
