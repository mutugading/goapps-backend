package report

import (
	"bytes"
	"fmt"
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
			1: {ID: 1, NIK: "A-OLD", Div: "SOLO", Nama: "Ani Lama", NPWP16Hash: "aa", NPWP: "01.234.567.8-901.000"},
			2: {ID: 2, NIK: "A-NEW", Div: "SOLO", Nama: "Ani"},
			3: {ID: 3, NIK: "B", Div: "SOLO", Nama: "Budi", KTP: "3372010101010001"},
			4: {ID: 4, NIK: "C1", Div: "SOLO", NPWP16Hash: "c1"},
			5: {ID: 5, NIK: "C2", Div: "SOLO", NPWP16Hash: "c2"},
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
	if !d.Draft || len(d.Rows) != 3 || len(d.Rejected) != 1 {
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
	// D-134 (5): C1 + C2 (two NPWP16) are split per placement, not rejected; C2 has no data, so no row
	if c := d.Rows[2]; strings.Join(c.NIKs, ",") != "C1 (SOLO)" || !c.IDConflict || c.WiderThanYTD || c.Lines[0].String() != "1" {
		t.Fatalf("conflict split: %+v", c)
	}
	if d.Rows[0].IDConflict || d.Rows[1].IDConflict || d.Conflicts() != 1 {
		t.Fatalf("conflict flags: %+v", d.Rows)
	}
	if r := d.Rejected[0]; r.NIKs[0] != "D (SOLO)" || r.Reasons[0] != A1RejectOutOfScope {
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

// T231 (a), T233 (c): a Potongan mapped to line 1..7 with pam_sign -1 is subtracted from that line. When it has a bruto part
// (P4/P8 = −amount) that part matches the booking, so nothing is left in Unmapped. A Potongan -1 without a bruto part (e.g.
// id 9) still lowers the line; it goes to Reduced (not "belum dipetakan", the line is mapped) and Gap = 20 against BrutoTotal
// (PPHSLIP01 does not subtract it).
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
		!b.Unmapped.IsZero() || b.Reduced.String() != "20" || b.Gap().String() != "20" {
		t.Fatalf("sign -1: l1=%s l3=%s total=%s unmapped=%s reduced=%s gap=%s", b.Lines[0], b.Lines[2], b.BrutoTotal, b.Unmapped,
			b.Reduced, b.Gap())
	}
	// T233 (d): Potongan -1 mapped to line 10 / 11 are booked negative; a +1 Potongan on line 10 stays positive
	in = a1Fixture()
	in.Emps[3].HasData = true
	in.Map[a1Key{typePotongan, 15}] = "11"
	in.Neg = map[a1Key]bool{{typePotongan, 14}: true, {typePotongan, 15}: true}
	in.Salary = []a1Salary{
		{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1000")},
		{EmpID: 3, YYMM: 202701, Type: typePotongan, ID: 14, Amount: dec("40.5")}, // line 10, ROUND 41, sign -1
		{EmpID: 3, YYMM: 202701, Type: typePotongan, ID: 15, Amount: dec("12.4")}, // line 11, ROUND 12, sign -1
	}
	if b = buildA1(in).Rows[0]; b.Lines[a1Line10].String() != "-41" || b.Lines[a1Line10+1].String() != "-12" || !b.Unmapped.IsZero() ||
		!b.Reduced.IsZero() || b.Bruto().String() != "1000" || !b.Gap().IsZero() {
		t.Fatalf("lines 10/11 sign -1: %+v", b)
	}
	in.Neg = nil
	if b = buildA1(in).Rows[0]; b.Lines[a1Line10].String() != "41" || b.Lines[a1Line10+1].String() != "12" {
		t.Fatalf("lines 10/11 sign +1: %+v", b)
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
				1: {ID: 1, NIK: "A", Div: "SOLO", NPWP16Hash: "h", HasData: true},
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

// pp builds a period of TestA1SplitMonths ("C" = CLOSED, "A" = APPROVED, "O" = OPEN; run = has an ACTIVE run).
func pp(div string, yymm int, st string, hasRun bool) a1Period {
	full := map[string]string{"C": "CLOSED", "A": "APPROVED", "O": "OPEN"}[st]
	return a1Period{A1OpenMonth: A1OpenMonth{YYMM: yymm, Div: div, Status: full}, HasRun: hasRun}
}

// D-127 (3)(4), T233: per division the last PERIOD of the year (with or without a run) must be CLOSED; earlier periods that
// are not CLOSED are listed, not refused; a division without any run takes no part.
func TestA1SplitMonths(t *testing.T) {
	cases := []struct {
		name     string
		periods  []a1Period
		lastOpen string
		divs     string
		open     []int
		last     map[string]int
	}{
		{"stopped mid-year, June APPROVED in SOLO", []a1Period{
			pp("JAKARTA", 202701, "C", true), pp("JAKARTA", 202706, "C", true), // JAKARTA stopped in June: no December period
			pp("SOLO", 202701, "C", true), pp("SOLO", 202706, "A", true), pp("SOLO", 202712, "C", true),
		}, "", "JAKARTA,SOLO", []int{202706}, map[string]int{"JAKARTA": 202706, "SOLO": 202712}},
		{"last month with runs open", []a1Period{
			pp("JAKARTA", 202701, "C", true), pp("JAKARTA", 202706, "A", true), pp("SOLO", 202701, "C", true),
		}, "JAKARTA", "JAKARTA,SOLO", nil, map[string]int{"JAKARTA": 202706, "SOLO": 202701}},
		// T233: December exists but is OPEN without an ACTIVE run: it is the last month, so the year is refused
		{"December OPEN without run", []a1Period{
			pp("SOLO", 202701, "C", true), pp("SOLO", 202711, "C", true), pp("SOLO", 202712, "O", false),
		}, "SOLO", "SOLO", nil, map[string]int{"SOLO": 202712}},
		{"December OPEN with run", []a1Period{
			pp("SOLO", 202711, "C", true), pp("SOLO", 202712, "O", true),
		}, "SOLO", "SOLO", nil, map[string]int{"SOLO": 202712}},
		// a period without a run in mid-year that is not CLOSED is listed (not summed anyway)
		{"mid-year OPEN without run", []a1Period{
			pp("SOLO", 202701, "C", true), pp("SOLO", 202703, "O", false), pp("SOLO", 202712, "C", true),
		}, "", "SOLO", []int{202703}, map[string]int{"SOLO": 202712}},
		{"division without any run", []a1Period{
			pp("JAKARTA", 202712, "O", false), pp("SOLO", 202712, "C", true),
		}, "", "SOLO", nil, map[string]int{"SOLO": 202712}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := a1Input{}
			lastOpen := a1SplitMonths(c.periods, &in)
			var open []int
			for _, m := range in.OpenMonths {
				open = append(open, m.YYMM)
			}
			if strings.Join(lastOpen, ",") != c.lastOpen || strings.Join(in.Divisions, ",") != c.divs ||
				fmt.Sprint(open) != fmt.Sprint(c.open) || fmt.Sprint(in.LastMonths) != fmt.Sprint(c.last) {
				t.Fatalf("lastOpen=%v divs=%v open=%v last=%v", lastOpen, in.Divisions, open, in.LastMonths)
			}
		})
	}
	d := A1Data{OpenMonths: []A1OpenMonth{{YYMM: 202706, Div: "SOLO"}, {YYMM: 202703, Div: "JAKARTA"}}}
	if got := d.OpenMonthsIn([]string{"SOLO"}); len(got) != 1 || got[0].Div != "SOLO" {
		t.Fatalf("OpenMonthsIn: %+v", got)
	}
	d = A1Data{Year: 2027, LastMonths: map[string]int{"JAKARTA": 202706}}
	if a1LastMonth(d, "JAKARTA") != 202706 || a1LastMonth(d, "SOLO") != 202712 {
		t.Fatal("a1LastMonth")
	}
}

func TestWriteA1_DraftLabel(t *testing.T) {
	in := a1Fixture()
	in.Salary = []a1Salary{{EmpID: 3, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("500")},
		{EmpID: 6, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("1")}}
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
		if v, _ := wb.GetCellValue(SheetA1Rejected, "A5"); v != "D (SOLO)" { //nolint:errcheck // compared
			t.Errorf("rejected row = %q", v)
		}
		// T234 (c): the Reduced column header names the line it lowers (8)
		found := false
		for c := 'A'; c <= 'Z'; c++ {
			if h, _ := wb.GetCellValue(SheetA1, string(c)+"4"); h == "Potongan -1 mengurangi baris 8" { //nolint:errcheck // compared
				found = true
			}
		}
		if !found {
			t.Error("header xlsx \"Potongan -1 mengurangi baris 8\" tidak ada")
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

// D-134 (1): conflict = two 16-digit NPWP hashes or two KTP hashes; two 15-digit NPWPs (no NPWP16 hash) with one KTP are one
// subject (a1Conflict, the recheck on the union; split per placement, D-134 (5)). The tax id follows NPWP 16 → KTP → NPWP 15.
func TestA1_IdentityUnionRules(t *testing.T) {
	for name, tc := range map[string]struct {
		ms       []*a1Emp
		conflict bool
	}{
		"npwp15 differ, same ktp": {[]*a1Emp{{NIK: "A", KTPHash: "k"}, {NIK: "B", KTPHash: "k"}}, false},
		"two npwp16":              {[]*a1Emp{{NIK: "A", NPWP16Hash: "x"}, {NIK: "B", NPWP16Hash: "y"}}, true},
		"two ktp":                 {[]*a1Emp{{NIK: "A", KTPHash: "k1"}, {NIK: "B", KTPHash: "k2"}}, true},
		"npwp16 = other ktp":      {[]*a1Emp{{NIK: "A", NPWP16Hash: "k", KTPHash: "k"}, {NIK: "B", KTPHash: "k"}}, false},
	} {
		if got := a1Conflict(tc.ms); got != tc.conflict {
			t.Errorf("%s: conflict=%v, want %v", name, got, tc.conflict)
		}
	}
	for name, tc := range map[string]struct {
		ms         []*a1Emp
		id, source string
	}{
		"npwp16 first":      {[]*a1Emp{{NPWP: "3372010101900001"}, {NPWP: "01.234.567.8-901.000", KTP: "3372010101900002"}}, "3372010101900001", "NPWP"},
		"ktp before npwp15": {[]*a1Emp{{KTP: "3372010101900003"}, {NPWP: "01.234.567.8-901.000"}}, "3372010101900003", "KTP"},
		"npwp15 last":       {[]*a1Emp{{NPWP: "01.234.567.8-901.000"}}, "01.234.567.8-901.000", "NPWP"},
	} {
		var r A1Row
		a1Identity(&r, tc.ms, true)
		if r.TaxID != tc.id || r.TaxIDSource != tc.source {
			t.Errorf("%s: %q %q, want %q %q", name, r.TaxID, r.TaxIDSource, tc.id, tc.source)
		}
	}
}

// T248a (D-134 (5)): a root that fn_ytd_subject marks conflicting keeps only itself (edge (root, root)) and every placement of
// the union group becomes its own row with IDConflict, each with its own sums. Two subjects that do not conflict alone but
// share an old placement (R1 and R2 both point to OLD) conflict once joined: split too, OLD keeps its own data.
func TestBuildA1_IDConflictSplit(t *testing.T) {
	in := a1Input{CompanyID: 1, Year: 2027, Divisions: []string{"SOLO"}, Map: map[a1Key]string{{typeTunjangan, 1}: "1"},
		Emps: map[int64]*a1Emp{
			1: {ID: 1, NIK: "H", Div: "SOLO", KTPHash: "k1", HasData: true, First: 202701, Last: 202712},
			2: {ID: 2, NIK: "W", Div: "SOLO", KTPHash: "k2", HasData: true, First: 202701, Last: 202712},
			3: {ID: 3, NIK: "R1", Div: "SOLO", KTPHash: "r1", HasData: true, First: 202701, Last: 202712},
			4: {ID: 4, NIK: "R2", Div: "SOLO", KTPHash: "r2", HasData: true, First: 202701, Last: 202712},
			5: {ID: 5, NIK: "OLD", Div: "SOLO", HasData: true, First: 202701, Last: 202701},
		},
		Edges:    [][2]int64{{1, 1}, {2, 2}, {3, 3}, {3, 5}, {4, 4}, {4, 5}, {5, 5}},
		Conflict: map[int64]bool{1: true, 2: true},
	}
	for i, id := range []int64{1, 2, 3, 4, 5} {
		in.Salary = append(in.Salary, a1Salary{EmpID: id, YYMM: 202701, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec(fmt.Sprint(10 * (i + 1)))})
	}
	d := buildA1(in)
	if len(d.Rows) != 5 || len(d.Rejected) != 0 || d.Conflicts() != 5 || d.Wider() != 0 {
		t.Fatalf("rows=%+v rejected=%+v", d.Rows, d.Rejected)
	}
	want := map[string]string{"H (SOLO)": "10", "W (SOLO)": "20", "R1 (SOLO)": "30", "R2 (SOLO)": "40", "OLD (SOLO)": "50"}
	for _, r := range d.Rows {
		if len(r.NIKs) != 1 || want[r.NIKs[0]] != r.Lines[0].String() || !r.IDConflict {
			t.Errorf("row %+v: line 1 = %s, want %s", r.NIKs, r.Lines[0], want[r.NIKs[0]])
		}
	}
	var buf bytes.Buffer
	if _, err := WriteA1(d, &buf); err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.GetRows(SheetA1)
	if err != nil {
		t.Fatal(err)
	}
	last := rows[len(rows)-1]
	if hdr := rows[3]; hdr[len(hdr)-1] != "Konflik identitas" || last[len(last)-1] != A1WiderFlag {
		t.Fatalf("CEK TAX column: hdr=%v last=%v", rows[3], last)
	}
}

// T248a: the old placement a conflicting root points to (C-OLD) has a subject of its own that does not conflict; it is not
// split, it keeps its group with the placement that merges it without conflict (C-SIB), and its row is flagged CEK TAX.
func TestBuildA1_InConflictMemberFlagged(t *testing.T) {
	in := a1Input{CompanyID: 1, Year: 2027, Divisions: []string{"SOLO"}, Map: map[a1Key]string{{typeTunjangan, 1}: "1"},
		Emps: map[int64]*a1Emp{
			1: {ID: 1, NIK: "C-OLD", Div: "SOLO", HasData: true, First: 202701, Last: 202701},
			2: {ID: 2, NIK: "C-NEW", Div: "SOLO", NPWP16Hash: "n2", HasData: true, First: 202702, Last: 202712},
			3: {ID: 3, NIK: "C-SIB", Div: "SOLO", HasData: true, First: 202702, Last: 202712},
			4: {ID: 4, NIK: "E", Div: "SOLO", HasData: true, First: 202701, Last: 202712},
		},
		Edges:      [][2]int64{{1, 1}, {2, 2}, {3, 3}, {3, 1}, {4, 4}},
		Conflict:   map[int64]bool{2: true},
		InConflict: map[int64]bool{1: true, 2: true},
	}
	for _, id := range []int64{1, 2, 3, 4} {
		in.Salary = append(in.Salary, a1Salary{EmpID: id, YYMM: 202702, Type: typeTunjangan, ID: 1, Tax2: true, Amount: dec("5")})
	}
	d := buildA1(in)
	got := map[string]string{}
	for _, r := range d.Rows {
		got[strings.Join(r.NIKs, ",")] = fmt.Sprintf("%s/%v", r.Lines[0], r.IDConflict)
	}
	want := map[string]string{"C-NEW (SOLO)": "5/true", "C-OLD (SOLO),C-SIB (SOLO)": "10/true", "E (SOLO)": "5/false"}
	if fmt.Sprint(got) != fmt.Sprint(want) || d.Conflicts() != 2 {
		t.Fatalf("rows = %v, want %v", got, want)
	}
}
