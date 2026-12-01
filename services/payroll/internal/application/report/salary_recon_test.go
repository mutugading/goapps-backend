package report

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

func reconSide(yymm int, emps map[string]string, basis map[string]map[string]string, comps ...Comp) ReconSide {
	s := ReconSide{YYMM: yymm, Emps: map[string]Emp{}, Basis: map[string]map[string]decimal.Decimal{}, Comps: map[string]Comp{}}
	for nik, dept := range emps {
		s.Emps[nik] = Emp{NIK: nik, Nama: "N" + nik, Dept: dept}
	}
	for nik, m := range basis {
		s.Basis[nik] = map[string]decimal.Decimal{}
		for k, v := range m {
			s.Basis[nik][k] = dec(v)
		}
	}
	for _, c := range comps {
		s.Comps[c.Key()] = c
	}
	return s
}

var (
	cGaji  = Comp{Type: "T", ID: 1, Name: "Gaji Pokok", Serial: 1}
	cJab   = Comp{Type: "T", ID: 2, Name: "Tunj Jabatan", Serial: 2}
	cRumah = Comp{Type: "T", ID: 101, Name: "Gaji Dirumahkan", Serial: 3}
)

func findReconRow(rows []ReconRow, nik, key string) (ReconRow, bool) {
	for _, r := range rows {
		if r.NIK == nik && r.Comp.Key() == key {
			return r, true
		}
	}
	return ReconRow{}, false
}

// Change / Add / Resigned, unchanged rows left out, ROUND half-up on .5 (D-07): 1000.49 vs 1000.4 is equal after
// rounding, 2000.5 → 2001 differs from 2000.
func TestSalaryRecon_Statuses(t *testing.T) {
	before := reconSide(202612, map[string]string{"A1": "PROD", "A2": "QC", "A3": "QC"},
		map[string]map[string]string{
			"A1": {"T1": "5000000", "T2": "2000"},
			"A2": {"T1": "1000.49"},
			"A3": {"T1": "4000000"},
		}, cGaji, cJab)
	after := reconSide(202701, map[string]string{"A1": "PROD", "A2": "QC", "B1": "PROD"},
		map[string]map[string]string{
			"A1": {"T1": "5500000", "T2": "2000.5"},
			"A2": {"T1": "1000.4"},
			"B1": {"T1": "3000000"},
		}, cGaji, cJab)
	d := CompareRecon(before, after)
	want := map[[2]string]struct{ status, before, after, diff string }{
		{"A1", "T1"}: {ReconChange, "5000000", "5500000", "500000"},
		{"A1", "T2"}: {ReconChange, "2000", "2001", "1"},
		{"A3", "T1"}: {ReconResigned, "4000000", "0", "-4000000"},
		{"B1", "T1"}: {ReconAdd, "0", "3000000", "3000000"},
	}
	if len(d.Rows) != len(want) {
		t.Fatalf("rows %+v", d.Rows)
	}
	for k, w := range want {
		r, ok := findReconRow(d.Rows, k[0], k[1])
		if !ok || r.Status != w.status || !r.Before.Equal(dec(w.before)) || !r.After.Equal(dec(w.after)) || !r.Diff().Equal(dec(w.diff)) {
			t.Errorf("%v: %+v, want %+v", k, r, w)
		}
	}
	if r, _ := findReconRow(d.Rows, "A3", "T1"); r.HasAfter || r.Dept != "QC" || r.Nama != "NA3" {
		t.Errorf("resigned row keeps the old name/dept and has no new value: %+v", r)
	}
	if d.Rows[0].NIK != "A1" || d.Rows[0].Comp.Key() != "T1" || d.Rows[1].Comp.Key() != "T2" {
		t.Errorf("order: %+v", d.Rows)
	}
	cnt := CountRecon(d.Rows)
	if cnt[ReconChange].Rows != 2 || cnt[ReconChange].NIK != 1 || cnt[ReconAdd].Rows != 1 || cnt[ReconResigned].NIK != 1 {
		t.Errorf("counts %+v", cnt)
	}
}

func TestSalaryRecon_RoundHalfUp(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"0.5", "1"}, {"1.5", "2"}, {"2.5", "3"}, {"2.49", "2"}, {"-2.5", "-3"}} {
		if got := roundRupiah(dec(c.in)); !got.Equal(dec(c.want)) {
			t.Errorf("ROUND(%s) = %s, want %s", c.in, got, c.want)
		}
	}
}

// A component dropped by a NIK that is still in the new run (old value ≠ 0) is Resigned (legacy CASE); a component in one period only is listed
// for the Ringkasan sheet (legacy variant without a base mapping).
func TestSalaryRecon_DroppedComponentAndOnlyOnePeriod(t *testing.T) {
	before := reconSide(202612, map[string]string{"A1": "PROD"}, map[string]map[string]string{"A1": {"T1": "100", "T101": "50"}}, cGaji, cRumah)
	after := reconSide(202701, map[string]string{"A1": "PROD"}, map[string]map[string]string{"A1": {"T1": "100"}}, cGaji)
	d := CompareRecon(before, after)
	if len(d.Rows) != 1 || d.Rows[0].Status != ReconResigned || d.Rows[0].Comp.Key() != "T101" || !d.Rows[0].After.IsZero() || d.Rows[0].HasAfter {
		t.Fatalf("rows %+v", d.Rows)
	}
	if len(d.OnlyOne) != 1 || d.OnlyOne[0].Comp.Key() != "T101" || d.OnlyOne[0].YYMM != 202612 || d.OnlyOne[0].NIK != 1 {
		t.Fatalf("only one period %+v", d.OnlyOne)
	}
}

// add merges a derived line into its base component (the base key and name win) and sums the lines ROUND'ed per line
// (D-87 (6c): 100.5 + 100.5 = 202, not 201);
// a line of a NIK without a head row is left out (D-70).
func TestSalaryRecon_BaseComponentMerge(t *testing.T) {
	s := ReconSide{Emps: map[string]Emp{"A1": {NIK: "A1"}}, Basis: map[string]map[string]decimal.Decimal{}, Comps: map[string]Comp{}}
	for _, l := range []struct {
		c      Comp
		merged bool
		basis  string
	}{
		{Comp{ID: 1, Name: "Gaji Pokok", Serial: 1}, false, "100.5"},
		{Comp{ID: 1, Name: "Gaji Pokok", Serial: 1}, true, "100.5"}, // T101 folded into T1 by the query
	} {
		if err := s.add("A1", "Tunjangan", l.c, l.merged, l.basis); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.add("ZZ", "Tunjangan", cGaji, false, "1"); err != nil {
		t.Fatal(err)
	}
	if s.Merged != 1 || len(s.Comps) != 1 || !s.Basis["A1"]["T1"].Equal(dec("202")) || s.Basis["ZZ"] != nil {
		t.Fatalf("side %+v", s)
	}
	if err := s.add("A1", "Potongan", cGaji, false, "x"); err == nil {
		t.Fatal("bad basis must fail")
	}
}

func TestSalaryRecon_InvalidBefore(t *testing.T) {
	svc := &Service{} // the check runs before any transaction
	for _, b := range []int{0, -1, 202701, 202702} {
		if _, err := svc.SalaryReconFile(context.Background(), Query{YYMM: 202701, Division: "SOLO"}, b); !errors.Is(err, ErrReconBefore) {
			t.Errorf("yymm_before %d: %v", b, err)
		}
	}
}

func TestSalaryRecon_WriteWorkbook(t *testing.T) {
	before := reconSide(202612, map[string]string{"A1": "PROD", "A3": ""}, map[string]map[string]string{"A1": {"T1": "100"}, "A3": {"T1": "40"}}, cGaji, cRumah)
	after := reconSide(202701, map[string]string{"A1": "PROD"}, map[string]map[string]string{"A1": {"T1": "120.5"}}, cGaji)
	d := CompareRecon(before, after)
	d.Merged = 2
	var buf bytes.Buffer
	n, err := WriteSalaryRecon(d, &buf)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := f.GetRows(SheetRecon) //nolint:errcheck // content checked
	// title, subtitle, blank, header, A1 Change, A3 Resigned
	if len(rc) != 6 || rc[3][6] != "Nilai 202612" || rc[3][9] != "Status" ||
		rc[4][1] != "A1" || rc[4][6] != "100" || rc[4][7] != "121" || rc[4][8] != "21" || rc[4][9] != ReconChange ||
		rc[5][1] != "A3" || rc[5][7] != "" || rc[5][8] != "-40" || rc[5][9] != ReconResigned {
		t.Fatalf("recon sheet %v", rc)
	}
	sum, _ := f.GetRows(SheetSummary) //nolint:errcheck // content checked
	if sum[1][0] != ReconChange || sum[1][1] != "1" || sum[3][0] != ReconResigned || sum[4][0] != "Total" || sum[4][1] != "2" ||
		sum[4][3] != "-19" || sum[6][1] != "2" || sum[7][0] == "" || sum[11][0] != "T101" {
		t.Fatalf("ringkasan %v", sum)
	}
}

// Legacy CASE order (D-87 (6b)): both rows present and the rounded values differ → Change (a 0 side counts); before
// empty/0 and after ≠ 0 → Add; before ≠ 0 and after empty/0 → Resigned; equal, empty→0, and 0→empty are not shown;
// a NIK missing from the new run resigns only the components whose old value is not 0.
func TestSalaryRecon_LegacyCaseOrder(t *testing.T) {
	before := reconSide(202612, map[string]string{"A": "", "B": "", "C": "", "D": "", "E": "", "F": "", "G": "", "H": ""},
		map[string]map[string]string{
			"A": {"T1": "0"},              // 0 → 500: Change (both rows exist)
			"B": {"T1": "500"},            // 500 → 0: Change
			"C": {"T1": "500", "T2": "0"}, // T1 → empty: Resigned; T2 0 → empty: hidden
			"D": {"T1": "0"},              // 0 → 0: hidden
			"E": {"T1": "700"},            // equal: hidden
			"F": {"T1": "300", "T2": "0"}, // NIK gone: T1 Resigned, T2 (0) hidden
			"G": {},                       // present with no lines
			"H": {"T2": "0"},              // empty → 0 handled below
		}, cGaji, cJab)
	after := reconSide(202701, map[string]string{"A": "", "B": "", "C": "", "D": "", "E": "", "G": "", "H": "", "I": ""},
		map[string]map[string]string{
			"A": {"T1": "500"},
			"B": {"T1": "0"},
			"C": {},
			"D": {"T1": "0"},
			"E": {"T1": "700"},
			"G": {"T1": "500"},          // empty → 500: Add
			"H": {"T1": "0", "T2": "0"}, // empty → 0: hidden; 0 → 0: hidden
			"I": {"T1": "0"},            // new NIK, empty → 0: hidden
		}, cGaji, cJab)
	d := CompareRecon(before, after)
	want := map[[2]string]string{
		{"A", "T1"}: ReconChange, {"B", "T1"}: ReconChange, {"C", "T1"}: ReconResigned,
		{"F", "T1"}: ReconResigned, {"G", "T1"}: ReconAdd,
	}
	if len(d.Rows) != len(want) {
		t.Fatalf("rows %+v", d.Rows)
	}
	for k, st := range want {
		if r, ok := findReconRow(d.Rows, k[0], k[1]); !ok || r.Status != st {
			t.Errorf("%v: %+v, want %s", k, r, st)
		}
	}
}
