package report

import (
	"bytes"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

func otSample() []OTRow {
	jam := map[string]decimal.Decimal{"lembur1": dec("3"), "nas1": dec("4"), "nas2": dec("6")}
	return []OTRow{
		BuildOTRow("A1", "Alfa", "PROD", "Executive", dec("10000.50"), jam),
		BuildOTRow("A2", "Beta", "PROD", "Staff", dec("10000.50"), jam),
		BuildOTRow("B1", "Gama", "QC", "Staff", dec("20000"), map[string]decimal.Decimal{"off1": dec("2")}),
	}
}

func TestOvertimeFile_ExecutiveNASHalved(t *testing.T) {
	rows := otSample()
	// nas1 paid 4: Executive x2 -> 2 actual; non-Executive nas1 is also x2 (2), but nas2 (paid 6) differs: x3 -> 2 vs Executive x2 -> 3.
	if !rows[0].Actual[2].Equal(dec("2")) || !rows[0].Actual[3].Equal(dec("3")) || !rows[1].Actual[3].Equal(dec("2")) {
		t.Fatalf("actual exec %v non %v", rows[0].Actual, rows[1].Actual)
	}
}

func TestOvertimeFile_FilterDept(t *testing.T) {
	rows := otSample()
	if got := FilterOTDept(rows, "PROD"); len(got) != 2 {
		t.Fatalf("PROD: %d rows", len(got))
	}
	if got := FilterOTDept(rows, " QC "); len(got) != 1 || got[0].NIK != "B1" {
		t.Fatalf("QC: %+v", got)
	}
	if got := FilterOTDept(rows, ""); len(got) != 3 {
		t.Fatalf("all: %d rows", len(got))
	}
	if got := FilterOTDept(rows, "NOPE"); len(got) != 0 {
		t.Fatalf("NOPE: %d rows", len(got))
	}
}

func TestOvertimeFile_WriteWorkbook(t *testing.T) {
	rows := otSample()
	var buf bytes.Buffer
	n, err := WriteOvertime(OvertimeData{YYMM: 202701, Rows: rows}, &buf)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	ot, _ := f.GetRows(SheetOvertimeFile) //nolint:errcheck // content checked
	// title, month, blank, header, [Dept PROD, A1, A2, Total PROD], [Dept QC, B1, Total QC], Grand Total
	if len(ot) != 12 || ot[4][0] != "Dept: PROD" || ot[5][1] != "A1" || ot[6][1] != "A2" || ot[7][2] != "Total PROD" ||
		ot[8][0] != "Dept: QC" || ot[9][1] != "B1" || ot[10][2] != "Total QC" || ot[11][2] != "Grand Total" {
		t.Fatalf("overtime sheet (%d rows): %v", len(ot), ot)
	}
	hdr := ot[3]
	last := len(hdr) - 1
	if hdr[last] != "Total Rp" || hdr[3] != "Rate / Jam" {
		t.Fatalf("header %v", hdr)
	}
	// Per-dept total rupiah equals the sum of its NIK rows; grand total = sum of both depts.
	want := rows[0].TotalRupiah().Add(rows[1].TotalRupiah())
	if got := ot[7][last]; got != want.String() {
		t.Fatalf("Total PROD rupiah %s, want %s", got, want)
	}
	grand := want.Add(rows[2].TotalRupiah())
	if got := ot[11][last]; got != grand.String() {
		t.Fatalf("grand rupiah %s, want %s", got, grand)
	}
	sum, _ := f.GetRows(SheetSummary) //nolint:errcheck // content checked
	if len(sum) != 4 || sum[1][0] != "PROD" || sum[1][1] != "2" || sum[2][0] != "QC" || sum[3][0] != "Total" || sum[3][1] != "3" {
		t.Fatalf("ringkasan %v", sum)
	}
}

func TestOvertimeFile_EmptyAndNoDept(t *testing.T) {
	var buf bytes.Buffer
	if n, err := WriteOvertime(OvertimeData{YYMM: 202701}, &buf); err != nil || n != 0 {
		t.Fatalf("empty: n=%d err=%v", n, err)
	}
	rows := []OTRow{BuildOTRow("C1", "Delta", "", "Staff", dec("100"), map[string]decimal.Decimal{"lembur1": dec("3")})}
	tot := OTDeptTotals(rows)
	if len(tot) != 1 || deptLabel(tot[0].Dept) != "(tanpa dept)" || !tot[0].Rupiah.Equal(dec("300")) || !tot[0].Actual.Equal(dec("2")) {
		t.Fatalf("totals %+v", tot)
	}
}
