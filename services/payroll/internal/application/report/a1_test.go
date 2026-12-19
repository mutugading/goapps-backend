package report

import (
	"bytes"
	"testing"

	"github.com/xuri/excelize/v2"
)

func a1Fixture() a1Input {
	return a1Input{
		CompanyID: 1, Year: 2027, Divisions: []string{"SOLO"},
		Map: map[a1Key]string{{typeTunjangan, 1}: "1", {typeTunjangan, 2}: "3", {typeTunjangan, 11}: "5", {typePotongan, 14}: "10"},
		Emps: map[int64]*a1Emp{
			1: {ID: 1, NIK: "A-OLD", Div: "SOLO", Nama: "Ani Lama", NPWPHash: "aa", NPWP: "01.234.567.8-901.000"},
			2: {ID: 2, NIK: "A-NEW", Div: "SOLO", Nama: "Ani"},
			3: {ID: 3, NIK: "B", Div: "SOLO", Nama: "Budi", KTP: "3372010101010001"},
			4: {ID: 4, NIK: "C1", Div: "SOLO", NPWPHash: "c1"},
			5: {ID: 5, NIK: "C2", Div: "SOLO", NPWPHash: "c2"},
			6: {ID: 6, NIK: "D", Div: "SOLO"},
		},
		// fn_ytd_members gives (root, member): the chain link is only seen from the new NIK
		Edges:      [][2]int64{{1, 1}, {2, 2}, {2, 1}, {3, 3}, {4, 4}, {4, 5}, {5, 5}, {6, 6}},
		OutOfScope: map[int64]bool{6: true},
	}
}

func TestBuildA1_GroupsRoundsAndRejects(t *testing.T) {
	in := a1Fixture()
	for _, e := range []int64{1, 2, 3, 4, 6} {
		in.Emps[e].HasData = true
	}
	in.Emps[1].First, in.Emps[1].Last = 202701, 202706
	in.Emps[2].First, in.Emps[2].Last = 202707, 202712
	in.Salary = []a1Salary{
		// line 1: ROUND half-up per line before summing (1000.50 → 1001, 1000.49 → 1000)
		{EmpID: 1, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000.50")},
		{EmpID: 2, YYMM: 202707, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000.49")},
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 2, Tax2: true, Amount: dec("200.50")},
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 11, Tax2: true, Amount: dec("50")},
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 99, Tax2: true, Amount: dec("7.5")}, // unmapped
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 75, Tax2: true, Amount: dec("999")}, // THR through payroll: out
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 1, Tax2: true, TPC: true, Amount: dec("999")},
		{EmpID: 2, YYMM: 202708, Type: typeTunjangan, ID: 2, Tax2: false, Amount: dec("999")}, // not taxable
		{EmpID: 2, YYMM: 202708, Type: typePotongan, ID: 4, Amount: dec("20.5")},              // −21 unmapped bruto
		{EmpID: 2, YYMM: 202708, Type: typePotongan, ID: 14, Amount: dec("40.5")},             // line 10 = 41
		{EmpID: 1, YYMM: 202702, Type: typePotongan, ID: 1, Amount: dec("30.5")},
		{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("500")},
		{EmpID: 4, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")},
		{EmpID: 6, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")},
	}
	in.Thr = []a1Thr{
		{EmpID: 2, Kind: "Thr", Type: typeTunjangan, No: 1, Amount: dec("300.5")},
		{EmpID: 2, Kind: "Thr", Type: typePotongan, No: 1, Amount: dec("10.4")},
		{EmpID: 2, Kind: "Bonus", Type: typePotongan, No: 3, Amount: dec("5")},
		{EmpID: 2, Kind: "Thr", Type: typePotongan, No: 32, Amount: dec("99")},
	}
	in.Adj = []a1Adj{{EmpID: 1, Type: typeTunjangan, Amount: dec("2.5")}, {EmpID: 1, Type: typePotongan, Amount: dec("4")}}

	d := buildA1(in)
	if !d.Draft || len(d.Rows) != 2 || len(d.Rejected) != 2 {
		t.Fatalf("draft=%v rows=%+v rejected=%+v", d.Draft, d.Rows, d.Rejected)
	}
	a := d.Rows[0]
	if a.NIKs[0] != "A-NEW (SOLO)" || a.NIKs[1] != "A-OLD (SOLO)" || a.Nama != "Ani" || a.TaxIDSource != "NPWP" ||
		a.TaxID == "01.234.567.8-901.000" || a.FirstYYMM != 202701 || a.LastYYMM != 202712 {
		t.Fatalf("identity: %+v", a)
	}
	want := map[string]string{"1": "2001", "3": "201", "5": "50", "7": "301", "10": "41"}
	for i, l := range A1Lines {
		w := want[l]
		if w == "" {
			w = "0"
		}
		if a.Lines[i].String() != w {
			t.Errorf("line %s = %s, want %s", l, a.Lines[i], w)
		}
	}
	// bruto 8 = 2001+201+50+301 = 2553; unmapped 8 − 21 = −13; PPHSLIP01 bruto = 2553 − 13 + adj 3 = 2543
	if a.Bruto().String() != "2553" || a.Unmapped.String() != "-13" || a.AdjEarn.String() != "3" || a.AdjDeduct.String() != "4" ||
		a.BrutoTotal.String() != "2543" || a.Gap().String() != "-10" || a.PPhPaid.String() != "46" {
		t.Fatalf("sums: bruto=%s unmapped=%s adj=%s/%s total=%s gap=%s pph=%s", a.Bruto(), a.Unmapped, a.AdjEarn, a.AdjDeduct,
			a.BrutoTotal, a.Gap(), a.PPhPaid)
	}
	if b := d.Rows[1]; b.NIKs[0] != "B (SOLO)" || b.TaxIDSource != "KTP" || b.TaxID != "************0001" || b.Lines[0].String() != "500" {
		t.Fatalf("KTP subject: %+v", b)
	}
	if r := d.Rejected[0]; r.NIKs[0] != "C1 (SOLO)" || len(r.NIKs) != 2 || r.Reasons[0] != A1RejectConflict {
		t.Fatalf("conflict: %+v", r)
	}
	if r := d.Rejected[1]; r.NIKs[0] != "D (SOLO)" || r.Reasons[0] != A1RejectOutOfScope {
		t.Fatalf("out of scope: %+v", r)
	}

	in.Unmasked, in.Signed = true, true
	d = buildA1(in)
	if d.Draft || d.Rows[0].TaxID != "01.234.567.8-901.000" || d.Rows[1].TaxID != "3372010101010001" {
		t.Fatalf("unmasked/signed: draft=%v %q %q", d.Draft, d.Rows[0].TaxID, d.Rows[1].TaxID)
	}
}

func TestWriteA1_DraftLabel(t *testing.T) {
	in := a1Fixture()
	in.Salary = []a1Salary{{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("500")},
		{EmpID: 4, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")}}
	for _, signed := range []bool{false, true} {
		in.Signed = signed
		var buf bytes.Buffer
		n, err := WriteA1(buildA1(in), &buf)
		if err != nil || n != 1 {
			t.Fatalf("rows=%d err=%v", n, err)
		}
		wb, err := excelize.OpenReader(&buf)
		if err != nil {
			t.Fatal(err)
		}
		for _, sh := range []string{SheetA1, SheetA1Rejected} {
			v, _ := wb.GetCellValue(sh, "A1") //nolint:errcheck // compared
			if (v == A1DraftLabel) == signed {
				t.Errorf("signed=%v sheet %s A1 = %q", signed, sh, v)
			}
		}
		if v, _ := wb.GetCellValue(SheetA1Rejected, "A5"); v != "C1 (SOLO), C2 (SOLO)" { //nolint:errcheck // compared
			t.Errorf("rejected row = %q", v)
		}
	}
}
