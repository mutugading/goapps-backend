package report

import (
	"bytes"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

func pphTestInput() pphInput {
	var months [pphMonths]PPHMonth
	for i := range months {
		months[i] = PPHMonth{YYMM: 202701 + i}
	}
	months[0] = PPHMonth{YYMM: 202701, Status: statusClosed, Kind: "LEGACY", RunID: 1}
	months[1] = PPHMonth{YYMM: 202702, Status: statusClosed, Kind: "ENGINE", RunID: 2}
	months[2] = PPHMonth{YYMM: 202703, Status: statusApproved, Kind: "ENGINE", RunID: 3}
	sal := func(m int, typ string, id int, tax2, tpc bool, amt string) pphSalaryLine {
		return pphSalaryLine{NIK: "A1", Nama: "Satu", Month: m, Type: typ, ID: id, Name: "c", Serial: id, Tax2: tax2, TPC: tpc, Amount: pd(amt)}
	}
	return pphInput{Year: 2027, Division: "SOLO", Months: months,
		Salary: []pphSalaryLine{
			sal(0, typeTunjangan, 1, true, false, "1000.50"), // ROUND → 1001
			sal(0, typeTunjangan, 1, true, false, "0.40"),    // ROUND → 0 (per line, not on the sum)
			sal(0, typePotongan, 4, false, false, "20"),      // P4 (not taxable): out of the bruto
			sal(0, typePotongan, 1, false, false, "30.6"),    // P1 → 31
			sal(0, typePotongan, 5, false, false, "7"),
			sal(0, typeTunjangan, 75, true, false, "500"), // in the line, not in the bruto
			sal(1, typeTunjangan, 1, true, false, "1200"),
			sal(1, typeTunjangan, 9, true, true, "300"),    // paid by the company
			sal(1, typeTunjangan, 2, false, false, "9999"), // not taxable: nowhere
		},
		Thr: []pphThrLine{
			{NIK: "A1", Kind: "Thr", Type: typeTunjangan, No: 1, Name: "THR", Amount: pd("2000.5")},
			{NIK: "A1", Kind: "Thr", Type: typePotongan, No: 1, Amount: pd("100")},
			{NIK: "A1", Kind: "Thr", Type: typePotongan, No: 32, Amount: pd("5")}, // not PPh
			{NIK: "A1", Kind: "Bonus", Type: typePotongan, No: 3, Amount: pd("40")},
			{NIK: "A1", Kind: "Bonus", Type: typeTunjangan, No: 1, Amount: pd("0")}, // zero: no line
		},
		Adj: []pphAdj{{NIK: "A1", Month: 1, Type: typeTunjangan, Amount: pd("9.5")}, {NIK: "A1", Month: 0, Type: typePotongan, Amount: pd("4")},
			{NIK: "A1", Month: 2, Type: typeTunjangan, Amount: pd("1000")}, // March APPROVED: not counted
			{NIK: "A1", Month: 11, Type: typePotongan, Amount: pd("50")}},  // December without a period: not counted
		Ident: map[string]pphIdent{"A1": {Nama: "Satu", Other: true}},
	}
}

func TestBuildPPHAnnual_Composition(t *testing.T) {
	d := buildPPHAnnual(pphTestInput())
	if len(d.Emps) != 1 || d.MonthsClosed() != 2 {
		t.Fatalf("emps=%d closed=%d", len(d.Emps), d.MonthsClosed())
	}
	e := d.Emps[0]
	// Jan bruto = 1001 + 0 − 20 (P4) = 981 (id 75 left out); Feb = 1200 (company-paid 300 left out)
	if !e.Bruto[0].Equal(pd("981")) || !e.Bruto[1].Equal(pd("1200")) || !e.P1[0].Equal(pd("31")) || !e.P5[0].Equal(pd("7")) {
		t.Fatalf("bruto=%v p1=%v p5=%v", e.Bruto[:2], e.P1[0], e.P5[0])
	}
	if !e.ThrGross.Equal(pd("2001")) || !e.ThrPPh.Equal(pd("100")) || !e.BonusPPh.Equal(pd("40")) || !e.BonusGross.IsZero() {
		t.Fatalf("thr=%v/%v bonus=%v/%v", e.ThrGross, e.ThrPPh, e.BonusGross, e.BonusPPh)
	}
	if !e.AdjEarn.Equal(pd("10")) || !e.AdjDeduct.Equal(pd("4")) {
		t.Fatalf("adj %v/%v, want only CLOSED months (10/4)", e.AdjEarn, e.AdjDeduct)
	}
	if !e.TotalBruto().Equal(pd("4192")) || !e.TotalPPh().Equal(pd("171")) || !e.OtherPlacement {
		t.Fatalf("total bruto=%v pph=%v other=%v", e.TotalBruto(), e.TotalPPh(), e.OtherPlacement)
	}
	// Detail: T1 (Jan 1001, Feb 1200), T75 (Jan 500), THR T1; Ditanggung: T9
	if len(d.Detail) != 3 || len(d.PaidByCompany) != 1 {
		t.Fatalf("detail=%+v company=%+v", d.Detail, d.PaidByCompany)
	}
	var t1 PPHLine
	for _, l := range d.Detail {
		if l.Source == PPHSourceSalary && l.Comp.Key() == "T1" {
			t1 = l
		}
	}
	if !t1.Months[0].Equal(pd("1001")) || !t1.Total().Equal(pd("2201")) || d.Detail[len(d.Detail)-1].Source != PPHSourceTHR {
		t.Fatalf("T1 line %+v, last %+v", t1, d.Detail[len(d.Detail)-1])
	}
	if k := d.RunKinds(); k[0] != "LEGACY" || k[1] != "ENGINE" || k[2] != "" {
		t.Fatalf("run kinds %v", k)
	}
}

func TestWritePPHAnnual_PivotNotesTotals(t *testing.T) {
	d := buildPPHAnnual(pphTestInput())
	var buf bytes.Buffer
	n, err := WritePPHAnnual(d, &buf)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	wb, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	cell := func(sheet, c string) string {
		v, err := wb.GetCellValue(sheet, c)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Detail: header row 5, columns A..F identity, G..R Jan..Des, S THR, T BONUS, U Total. Row 6 = A1 T1.
	if cell(SheetPPHDetail, "A5") != hdrNIK || cell(SheetPPHDetail, "G5") != "Jan" || cell(SheetPPHDetail, "U5") != hdrTotal {
		t.Fatal("detail header")
	}
	if cell(SheetPPHDetail, "E6") != "1" || cell(SheetPPHDetail, "G6") != "1001" || cell(SheetPPHDetail, "H6") != "1200" ||
		cell(SheetPPHDetail, "I6") != "" || cell(SheetPPHDetail, "U6") != "2201" {
		t.Fatalf("detail T1 row: G=%s H=%s I=%s U=%s", cell(SheetPPHDetail, "G6"), cell(SheetPPHDetail, "H6"), cell(SheetPPHDetail, "I6"), cell(SheetPPHDetail, "U6"))
	}
	// totals row 9 (3 lines), footer row 11: run kind of Jan/Feb, note for March (APPROVED) and April (no period)
	if cell(SheetPPHDetail, "A9") != hdrTotal || cell(SheetPPHDetail, "G9") != "1501" || cell(SheetPPHDetail, "S9") != "2001" ||
		cell(SheetPPHDetail, "U9") != "4702" {
		t.Fatalf("totals: G=%s S=%s U=%s", cell(SheetPPHDetail, "G9"), cell(SheetPPHDetail, "S9"), cell(SheetPPHDetail, "U9"))
	}
	if cell(SheetPPHDetail, "G11") != "LEGACY" || cell(SheetPPHDetail, "H11") != "ENGINE" ||
		cell(SheetPPHDetail, "I11") != "belum CLOSED (APPROVED)" || cell(SheetPPHDetail, "J11") != "belum ada periode" {
		t.Fatal("month footer")
	}
	if cell(SheetPPHCompany, "H6") != "300" || cell(SheetPPHCompany, "G6") != "" {
		t.Fatal("ditanggung sheet")
	}
	// Ringkasan: header row 5, row 6 = A1; Bruto Jan C, PPh P1 Jan O, P5 Jan AA; Total Bruto/PPh/P5 at AS/AT/AU, note AV
	if cell(SheetSummary, "C6") != "981" || cell(SheetSummary, "E6") != "" || cell(SheetSummary, "O6") != "31" ||
		cell(SheetSummary, "AA6") != "7" || cell(SheetSummary, "AS6") != "4192" || cell(SheetSummary, "AT6") != "171" ||
		cell(SheetSummary, "AV6") != notePlacement {
		t.Fatalf("ringkasan: C=%s O=%s AA=%s AS=%s AT=%s AV=%s", cell(SheetSummary, "C6"), cell(SheetSummary, "O6"),
			cell(SheetSummary, "AA6"), cell(SheetSummary, "AS6"), cell(SheetSummary, "AT6"), cell(SheetSummary, "AV6"))
	}
}

func TestPPHMonthNote(t *testing.T) {
	for _, c := range []struct {
		m    PPHMonth
		want string
	}{
		{PPHMonth{Status: statusClosed, RunID: 1}, ""},
		{PPHMonth{}, "belum ada periode"},
		{PPHMonth{Status: statusClosed}, "CLOSED tanpa run ACTIVE"},
		{PPHMonth{Status: "OPEN", RunID: 1}, "belum CLOSED (OPEN)"},
	} {
		if got := c.m.Note(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.m, got, c.want)
		}
	}
}

func pd(s string) decimal.Decimal { return decimal.RequireFromString(s) }
