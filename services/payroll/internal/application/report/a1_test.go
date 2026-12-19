package report

import (
	"bytes"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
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
	// D-127 (5): a signed map alone is not final while lines 9, 11, 12..23 are not computed
	if !d.Draft || strings.Join(d.DraftReasons(), "|") != A1DraftNotComputed || d.Rows[0].TaxID != "01.234.567.8-901.000" ||
		d.Rows[1].TaxID != "3372010101010001" {
		t.Fatalf("unmasked/signed: draft=%v %v %q %q", d.Draft, d.DraftReasons(), d.Rows[0].TaxID, d.Rows[1].TaxID)
	}
	d.Computed = true
	if len(d.DraftReasons()) != 0 {
		t.Fatalf("signed + computed: %v", d.DraftReasons())
	}
	d.OpenMonths = []A1OpenMonth{{YYMM: 202706, Div: "SOLO", Status: "APPROVED"}}
	if strings.Join(d.DraftReasons(), "|") != A1DraftOpenMonths {
		t.Fatalf("open month: %v", d.DraftReasons())
	}
}

// T231 (a): a Potongan mapped to line 1..7 with pam_sign -1 is subtracted from that line; its bruto part (P4/P8 = −amount)
// then matches the booking, so nothing is left in Unmapped. A Potongan with sign -1 and no bruto part (e.g. id 9) still lowers
// the line, and the difference to PPHSLIP01 shows in Unmapped (−(−x)) and Gap stays 0 against BrutoTotal.
func TestBuildA1_NegativeSign(t *testing.T) {
	in := a1Fixture()
	in.Emps[3].HasData = true
	in.Map[a1Key{typePotongan, 4}] = "1"
	in.Map[a1Key{typePotongan, 9}] = "3"
	in.Neg = map[a1Key]bool{{typePotongan, 4}: true, {typePotongan, 9}: true}
	in.Salary = []a1Salary{
		{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 2, Tax2: true, Amount: dec("300")},
		{EmpID: 3, YYMM: 202701, Type: typePotongan, ID: 4, Amount: dec("100.5")}, // ROUND 101, P4 = bruto −101
		{EmpID: 3, YYMM: 202701, Type: typePotongan, ID: 9, Amount: dec("20")},    // not a bruto line
	}
	d := buildA1(in)
	b := d.Rows[0]
	if b.Lines[0].String() != "899" || b.Lines[2].String() != "280" || b.BrutoTotal.String() != "1199" ||
		b.Unmapped.String() != "20" || b.Gap().String() != "20" {
		t.Fatalf("sign -1: l1=%s l3=%s total=%s unmapped=%s gap=%s", b.Lines[0], b.Lines[2], b.BrutoTotal, b.Unmapped, b.Gap())
	}
	// without the -1 row P4 stays in "belum dipetakan" as before (regression of T228)
	in = a1Fixture()
	in.Emps[3].HasData = true
	in.Salary = []a1Salary{{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 3, YYMM: 202701, Type: typePotongan, ID: 4, Amount: dec("100.5")}}
	if b = buildA1(in).Rows[0]; b.Lines[0].String() != "1000" || b.Unmapped.String() != "-101" || b.Gap().String() != "-101" {
		t.Fatalf("unmapped P4: %+v", b)
	}
}

// D-127 (6): the subject is closed transitively; it is flagged when no placement's YTD group (fn_ytd_members of that root)
// holds every placement with data. A (NPWP h) — B (chain to A, KTP k) — C (KTP k, no NPWP): A's group = {A, B}, B's = {A, B, C}
// covers all → not flagged. Without B's edge to C, nobody covers A and C → flagged.
func TestBuildA1_WiderThanYTD(t *testing.T) {
	base := func(edges [][2]int64) A1Data {
		in := a1Input{CompanyID: 1, Year: 2027, Divisions: []string{"SOLO"}, Map: map[a1Key]string{{typeTunjangan, 1}: "1"},
			Emps: map[int64]*a1Emp{
				1: {ID: 1, NIK: "A", Div: "SOLO", NPWPHash: "h", HasData: true},
				2: {ID: 2, NIK: "B", Div: "SOLO", HasData: true},
				3: {ID: 3, NIK: "C", Div: "SOLO", HasData: true},
			}, Edges: edges}
		for id := int64(1); id <= 3; id++ {
			in.Salary = append(in.Salary, a1Salary{EmpID: id, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")})
		}
		return buildA1(in)
	}
	d := base([][2]int64{{1, 1}, {1, 2}, {2, 2}, {2, 1}, {2, 3}, {3, 3}, {3, 2}})
	if len(d.Rows) != 1 || d.Rows[0].WiderThanYTD || d.Wider() != 0 {
		t.Fatalf("covered: %+v", d.Rows)
	}
	d = base([][2]int64{{1, 1}, {1, 2}, {2, 2}, {2, 1}, {3, 3}, {3, 2}})
	if len(d.Rows) != 1 || !d.Rows[0].WiderThanYTD || d.Wider() != 1 || d.Rows[0].Lines[0].String() != "3" {
		t.Fatalf("wider: %+v", d.Rows)
	}
}

// D-127 (3)(4): per division the last month with runs must be CLOSED; earlier open months are listed, not refused.
func TestA1SplitMonths(t *testing.T) {
	in := a1Input{}
	open := a1SplitMonths([]A1OpenMonth{
		{YYMM: 202701, Div: "JAKARTA", Status: "CLOSED"}, {YYMM: 202706, Div: "JAKARTA", Status: "CLOSED"}, // stopped in June
		{YYMM: 202701, Div: "SOLO", Status: "CLOSED"}, {YYMM: 202706, Div: "SOLO", Status: "APPROVED"},
		{YYMM: 202712, Div: "SOLO", Status: "CLOSED"},
	}, &in)
	if len(open) != 0 || strings.Join(in.Divisions, ",") != "JAKARTA,SOLO" || len(in.OpenMonths) != 1 || in.OpenMonths[0].YYMM != 202706 {
		t.Fatalf("open=%v divs=%v months=%+v", open, in.Divisions, in.OpenMonths)
	}
	in = a1Input{}
	open = a1SplitMonths([]A1OpenMonth{{YYMM: 202701, Div: "JAKARTA", Status: "CLOSED"}, {YYMM: 202706, Div: "JAKARTA", Status: "APPROVED"},
		{YYMM: 202701, Div: "SOLO", Status: "CLOSED"}}, &in)
	if strings.Join(open, ",") != "JAKARTA" || len(in.OpenMonths) != 0 {
		t.Fatalf("last month open: %v %+v", open, in.OpenMonths)
	}
	d := A1Data{OpenMonths: []A1OpenMonth{{YYMM: 202706, Div: "SOLO"}, {YYMM: 202703, Div: "JAKARTA"}}}
	if got := d.OpenMonthsIn([]string{"SOLO"}); len(got) != 1 || got[0].Div != "SOLO" {
		t.Fatalf("OpenMonthsIn: %+v", got)
	}
}

func TestWriteA1_DraftLabel(t *testing.T) {
	in := a1Fixture()
	in.Salary = []a1Salary{{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("500")},
		{EmpID: 4, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")}}
	for _, signed := range []bool{false, true} {
		in.Signed = signed
		var buf bytes.Buffer
		d := buildA1(in)
		if signed { // final only once lines 9, 11, 12..23 are computed too (D-127 (5))
			d.Computed, d.Draft = true, false
		}
		n, err := WriteA1(d, &buf)
		if err != nil || n != 1 {
			t.Fatalf("rows=%d err=%v", n, err)
		}
		wb, err := excelize.OpenReader(&buf)
		if err != nil {
			t.Fatal(err)
		}
		for _, sh := range []string{SheetA1, SheetA1Rejected, SheetA1Open} {
			v, _ := wb.GetCellValue(sh, "A1") //nolint:errcheck // compared
			if (v == A1DraftLabel) == signed {
				t.Errorf("signed=%v sheet %s A1 = %q", signed, sh, v)
			}
		}
		if v, _ := wb.GetCellValue(SheetA1Rejected, "A5"); v != "C1 (SOLO), C2 (SOLO)" { //nolint:errcheck // compared
			t.Errorf("rejected row = %q", v)
		}
		// line 11 is not computed (D-127 (5)): header "Baris 11" at column P, value "belum dihitung"
		if h, _ := wb.GetCellValue(SheetA1, "P4"); h != "Baris 11" { //nolint:errcheck // compared
			t.Errorf("line 11 header = %q", h)
		}
		if v, _ := wb.GetCellValue(SheetA1, "P5"); v != pdf.A1NotComputed { //nolint:errcheck // compared
			t.Errorf("line 11 = %q", v)
		}
	}
	// open months (D-127 (3)) are listed on their own sheet; the DRAFT reasons follow the label
	in.OpenMonths = []A1OpenMonth{{YYMM: 202706, Div: "SOLO", Status: "APPROVED"}}
	in.Signed = false
	var buf bytes.Buffer
	if _, err := WriteA1(buildA1(in), &buf); err != nil {
		t.Fatal(err)
	}
	wb, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{"A5": "SOLO", "B5": "202706", "C5": "APPROVED"} {
		if v, _ := wb.GetCellValue(SheetA1Open, ref); v != want { //nolint:errcheck // compared
			t.Errorf("open sheet %s = %q, want %q", ref, v, want)
		}
	}
	if v, _ := wb.GetCellValue(SheetA1, "B1"); !strings.Contains(v, A1DraftOpenMonths) || !strings.Contains(v, A1DraftNotSigned) { //nolint:errcheck // compared
		t.Errorf("draft reasons = %q", v)
	}
}
