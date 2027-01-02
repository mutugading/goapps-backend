package attendance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/recon"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/attcol"
)

func dp(s string) *decimal.Decimal { d := decimal.RequireFromString(s); return &d }

// summary renders one group as "NIK[detail] ..." for table comparison.
func summary(g CompareGroup) string {
	var parts []string
	for _, it := range g.Items {
		s := it.NIK
		if it.OtherDivision != "" {
			s += "@" + it.OtherDivision
		}
		for _, d := range it.Diffs {
			s += fmt.Sprintf("[%s:%s>%s]", d.Column, d.Old, d.New)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func groupOf(t *testing.T, gs []CompareGroup, cat string) CompareGroup {
	t.Helper()
	for _, g := range gs {
		if g.Category == cat {
			return g
		}
	}
	t.Fatalf("no group %s", cat)
	return CompareGroup{}
}

func TestClassify_Categories(t *testing.T) {
	stg := func(nik, div string, kv ...string) stagingRow {
		v := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			v[kv[i]] = kv[i+1]
		}
		return stagingRow{NIK: nik, Division: div, Nama: "S-" + nik, Values: v}
	}
	mst := func(nik, div string) masterRow { return masterRow{NIK: nik, Division: div, Nama: "M-" + nik} }
	cases := []struct {
		name string
		in   compareInput
		want map[string]string // category -> summary; absent = empty
	}{
		{"clean, no snapshot", compareInput{Staging: []stagingRow{stg("A", "SOLO", "day_work", "20")}, Master: []masterRow{mst("A", "SOLO")}}, nil},
		{"new in HRIS", compareInput{Staging: []stagingRow{stg("A", "SOLO"), stg("B", "SOLO")}, Master: []masterRow{mst("A", "SOLO")}},
			map[string]string{CatNewInHRIS: "B"}},
		{"missing in HRIS", compareInput{Staging: []stagingRow{stg("A", "SOLO")}, Master: []masterRow{mst("A", "SOLO"), mst("C", "SOLO")}},
			map[string]string{CatMissingInHRIS: "C"}},
		{"division mismatch both ways", compareInput{
			Staging: []stagingRow{stg("A", "SOLO"), stg("B", "JAKARTA")},
			Master:  []masterRow{mst("A", "JAKARTA"), mst("B", "SOLO")}},
			map[string]string{CatNewInHRIS: "A", CatMissingInHRIS: "B", CatDivisionMismatch: "A@JAKARTA B@JAKARTA"}},
		{"same NIK both divisions is no mismatch", compareInput{
			Staging: []stagingRow{stg("A", "SOLO"), stg("A", "JAKARTA")},
			Master:  []masterRow{mst("A", "SOLO"), mst("A", "JAKARTA")}}, nil},
		{"changed per column, decimal equal is not a change, NULL vs 0 is", compareInput{
			Staging: []stagingRow{stg("A", "SOLO", "day_work", "20", "cuti", "1.5", "alpa", "0"), stg("B", "SOLO", "day_work", "21")},
			Master:  []masterRow{mst("A", "SOLO"), mst("B", "SOLO")},
			Snapshot: map[string]map[string]string{
				"A": {"MPAR_NAMA": "x", "MPAR_DAY_WORK": "20.00", "MPAR_CUTI": "1", "MPAR_ALPA": ""},
				"B": {"MPAR_DAY_WORK": "21"},
			}},
			map[string]string{CatChanged: "A[MPAR_CUTI:1>1.5][MPAR_ALPA:>0]"}},
		{"changed: NIK only in snapshot or only in staging", compareInput{
			Staging:  []stagingRow{stg("A", "SOLO", "day_work", "20")},
			Master:   []masterRow{mst("A", "SOLO")},
			Snapshot: map[string]map[string]string{"Z": {"MPAR_DAY_WORK": "3"}}},
			map[string]string{CatChanged: "A[MPAR_DAY_WORK:>20] Z[MPAR_DAY_WORK:3>]"}},
		{"no snapshot = no CHANGED", compareInput{Staging: []stagingRow{stg("A", "SOLO", "day_work", "20")}, Master: []masterRow{mst("A", "SOLO")}, Snapshot: nil}, nil},
		{"derived diff, NULL counts as 0", compareInput{
			Staging: []stagingRow{stg("A", "SOLO")}, Master: []masterRow{mst("A", "SOLO")},
			Derived: []recon.AttDerivedRow{
				{NIK: "A", Field: recon.DerivedShift, MPAR: dp("3"), Derived: dp("2")},
				{NIK: "A", Field: recon.DerivedOtiw, MPAR: nil, Derived: dp("0")},
				{NIK: "B", Field: recon.DerivedOtiw, MPAR: dp("1.50"), Derived: dp("1.5")},
				{NIK: "C", Field: recon.DerivedOtiw, MPAR: nil, Derived: dp("1")},
			}},
			map[string]string{CatDerivedDiff: "A[MPAR_SHIFT:3>2] C[MPAR_OTIW_DECR:>1]"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Division = "SOLO"
			gs, err := classify(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if len(gs) != len(CompareCategories) {
				t.Fatalf("groups = %d", len(gs))
			}
			for i, cat := range CompareCategories {
				g := gs[i]
				if g.Category != cat || g.Items == nil {
					t.Fatalf("group %d = %+v", i, g)
				}
				if got := summary(g); got != c.want[cat] || g.Count != len(g.Items) || g.Truncated {
					t.Errorf("%s = %q (count %d), want %q", cat, got, g.Count, c.want[cat])
				}
			}
		})
	}
}

func TestClassify_NamePreference(t *testing.T) {
	gs, err := classify(compareInput{Division: "SOLO",
		Staging:  []stagingRow{{NIK: "A", Division: "SOLO", Nama: "Stg"}},
		Master:   []masterRow{{NIK: "A", Division: "SOLO", Nama: "Mst"}},
		Snapshot: map[string]map[string]string{"A": {"MPAR_DAY_WORK": "1"}, "Z": {"MPAR_NAMA": "Snap", "MPAR_DAY_WORK": "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	ch := groupOf(t, gs, CatChanged)
	if len(ch.Items) != 2 || ch.Items[0].Nama != "Mst" || ch.Items[1].Nama != "Snap" {
		t.Fatalf("names %+v", ch.Items)
	}
}

func TestClassify_Truncated(t *testing.T) {
	var stg []stagingRow
	for i := 0; i < MaxCompareItems+5; i++ {
		stg = append(stg, stagingRow{NIK: fmt.Sprintf("N%05d", i), Division: "SOLO"})
	}
	gs, err := classify(compareInput{Division: "SOLO", Staging: stg})
	if err != nil {
		t.Fatal(err)
	}
	g := groupOf(t, gs, CatNewInHRIS)
	if g.Count != MaxCompareItems+5 || !g.Truncated || len(g.Items) != MaxCompareItems || g.Items[0].NIK != "N00000" || g.Items[MaxCompareItems-1].NIK != "N01999" {
		t.Fatalf("count %d truncated %v items %d", g.Count, g.Truncated, len(g.Items))
	}
}

func TestClassify_BadNumber(t *testing.T) {
	_, err := classify(compareInput{Division: "SOLO",
		Staging:  []stagingRow{{NIK: "A", Division: "SOLO", Values: map[string]string{"day_work": "1"}}},
		Snapshot: map[string]map[string]string{"A": {"MPAR_DAY_WORK": "abc"}}})
	if err == nil {
		t.Fatal("non-numeric snapshot value accepted")
	}
}

func TestStagingSQL_UsesSharedColumns(t *testing.T) {
	for _, c := range attcol.Rekap {
		if !strings.Contains(stagingSQL, "trim_scale(psar_"+c+")") {
			t.Fatalf("staging SQL lacks %s", c)
		}
	}
	if attcol.Key(attcol.PrefixRekap, "day_work") != "MPAR_DAY_WORK" {
		t.Fatal("key")
	}
}
