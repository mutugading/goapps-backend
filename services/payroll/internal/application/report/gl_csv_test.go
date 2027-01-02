package report

import (
	"bytes"
	"encoding/csv"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func csvJournal(t *testing.T) GLJournal {
	t.Helper()
	in := glBase()
	in.Lines[1].Desc = `Hutang, "BPJS"` // comma and quotes (the rounding stays on the Gaji Solo line)
	in.Heads[1].Dept = ""               // empty Dept
	in.Lines[2].Sub = ""                // empty Sub
	j, err := build(in)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestWriteGLCSV_Format(t *testing.T) {
	j := csvJournal(t)
	var buf bytes.Buffer
	if err := WriteGLCSV(j, &buf); err != nil {
		t.Fatal(err)
	}
	raw := buf.String()
	if strings.HasPrefix(raw, "\xef\xbb\xbf") {
		t.Error("BOM")
	}
	if strings.Count(raw, "\r\n") != len(j.Rows)+1 || strings.Contains(strings.ReplaceAll(raw, "\r\n", ""), "\n") {
		t.Errorf("not CRLF-only: %q", raw)
	}
	if !strings.Contains(raw, `"Hutang, ""BPJS"" Oct 2026"`) {
		t.Errorf("description not quoted: %q", raw)
	}
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != len(j.Rows)+1 || len(recs[0]) != 13 || recs[0][0] != "No." || recs[0][12] != "LC Amount" {
		t.Fatalf("shape %d x %d", len(recs), len(recs[0]))
	}
	for i, r := range j.Rows {
		rec := recs[i+1]
		if len(rec) != 13 || rec[0] != strconv.Itoa(i+1) || rec[1] != "202610" || rec[2] != r.Dept || rec[7] != r.Sub ||
			rec[9] != r.Desc || rec[10] != r.FC.StringFixed(2) || rec[11] != j.Rate.String() || rec[12] != r.LC.StringFixed(2) {
			t.Errorf("row %d = %q", i, rec)
		}
	}
	empty := 0
	for _, rec := range recs[1:] {
		if rec[2] == "" || rec[7] == "" {
			empty++
		}
	}
	if empty == 0 {
		t.Error("no empty Dept/Sub field exercised")
	}
	if recs[1][11] != "0.000055561729" || !strings.Contains(recs[1][10], ".") || len(recs[1][10])-strings.Index(recs[1][10], ".") != 3 {
		t.Errorf("number format %q %q", recs[1][10], recs[1][11])
	}
}

// Row i of the CSV equals row i+4 of sheet `upload` (header on row 4), cell by cell.
func TestWriteGLCSV_SameAsUploadSheet(t *testing.T) {
	j := csvJournal(t)
	var cb, xb bytes.Buffer
	if err := WriteGLCSV(j, &cb); err != nil {
		t.Fatal(err)
	}
	if err := WriteGL(j, &xb); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(&xb)
	if err != nil {
		t.Fatal(err)
	}
	sheet, err := f.GetRows(SheetUpload)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&cb).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(sheet) != len(recs)+3 {
		t.Fatalf("sheet rows %d, csv rows %d", len(sheet), len(recs))
	}
	for i, rec := range recs {
		row := sheet[i+3] // index 3 = sheet row 4 (header)
		for c, v := range rec {
			got := ""
			if c < len(row) {
				got = row[c]
			}
			if got == v {
				continue
			}
			// numeric columns: the sheet holds a number, the CSV fixed decimals
			a, e1 := strconv.ParseFloat(got, 64)
			b, e2 := strconv.ParseFloat(v, 64)
			if i == 0 || c < 10 || e1 != nil || e2 != nil || a != b {
				t.Errorf("row %d col %d: sheet %q, csv %q", i, c+1, got, v)
			}
		}
	}
}

func TestRenderGL_CSVHashInExtra(t *testing.T) {
	j := csvJournal(t)
	extra := map[string]any{}
	x, c, err := RenderGL(j, true, extra)
	if err != nil || len(x) == 0 || len(c) == 0 {
		t.Fatalf("render %v", err)
	}
	if h, _ := extra[keyCSVSHA256].(string); len(h) != 64 {
		t.Errorf("csv_sha256 = %v", extra[keyCSVSHA256])
	}
	extra = map[string]any{}
	if _, c, err = RenderGL(j, false, extra); err != nil || c != nil || len(extra) != 0 {
		t.Errorf("no csv: %v %v %v", err, c, extra)
	}
}
