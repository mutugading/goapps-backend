package report

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"
)

// Remarks as printed by the engine (formula_pph_test.go, formula_pph_annual_test.go).
const (
	remarkTER    = "Kategori : A | Penghasilan : 5,400,001 - 5,650,000 | Tarif : 0.25 %"
	remarkTERTHR = "Kategori : A | Penghasilan : 9,650,001 - 10,050,000 | Tarif : 2 % | THR : 5,000,000 | PPh THR : 0"
	remarkAnnual = "Bruto : 72,000,000 | Pengurang : 2,160,000 | Biaya Jabatan : 3,600,000 | PTKP : 54,000,000 | PKP : 12,240,000 | PPh Setahun : 612,000 | PPh Dibayar : 550,000"
)

func TestParseTERRemark(t *testing.T) {
	tests := []struct {
		name, in string
		want     TERRemark
		wantErr  bool
	}{
		{name: "plain", in: remarkTER, want: TERRemark{Category: "A", BandMin: pd("5400001"), BandMax: pd("5650000"), Rate: pd("0.25")}},
		{name: "thr", in: remarkTERTHR, want: TERRemark{Category: "A", BandMin: pd("9650001"), BandMax: pd("10050000"), Rate: pd("2"),
			HasTHR: true, THRGross: pd("5000000"), THRPPh: pd("0")}},
		{name: "band from zero", in: "Kategori : C | Penghasilan : 0 - 6,600,000 | Tarif : 0 %",
			want: TERRemark{Category: "C", BandMin: pd("0"), BandMax: pd("6600000"), Rate: pd("0")}},
		{name: "empty", in: "", wantErr: true},
		{name: "annual remark", in: remarkAnnual, wantErr: true},
		{name: "rate without percent", in: "Kategori : A | Penghasilan : 1 - 2 | Tarif : 2", wantErr: true},
		{name: "rate with comma", in: "Kategori : A | Penghasilan : 1 - 2 | Tarif : 2,5 %", wantErr: true},
		{name: "bad amount", in: "Kategori : A | Penghasilan : 5.400.001 - 5,650,000 | Tarif : 1 %", wantErr: true},
		{name: "band without dash", in: "Kategori : A | Penghasilan : 5,400,001 | Tarif : 1 %", wantErr: true},
		{name: "thr half", in: remarkTER + " | THR : 5,000,000", wantErr: true},
		{name: "thr wrong key", in: remarkTER + " | THR : 5,000,000 | PPh : 0", wantErr: true},
		{name: "extra part", in: remarkTERTHR + " | X : 1", wantErr: true},
		{name: "empty category", in: "Kategori :  | Penghasilan : 1 - 2 | Tarif : 1 %", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseTERRemark(tt.in)
			if tt.wantErr {
				if !errors.Is(err, ErrRemark) {
					t.Fatalf("err = %v, want ErrRemark", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Category != tt.want.Category || got.HasTHR != tt.want.HasTHR || !eqAll(
				[]decimal.Decimal{got.BandMin, got.BandMax, got.Rate, got.THRGross, got.THRPPh},
				[]decimal.Decimal{tt.want.BandMin, tt.want.BandMax, tt.want.Rate, tt.want.THRGross, tt.want.THRPPh}) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseAnnualRemark(t *testing.T) {
	base := AnnualRemark{Bruto: pd("72000000"), Pengurang: pd("2160000"), BiayaJab: pd("3600000"), PTKP: pd("54000000"),
		PKP: pd("12240000"), PPhYear: pd("612000"), PPhPaid: pd("550000")}
	v2 := base
	v2.WorkMonths = 12
	resign := base
	resign.WorkMonths, resign.Resign = 6, true
	neg := base
	neg.PKP, neg.PPhYear = pd("-1500000"), pd("-75000")
	tests := []struct {
		name, in string
		want     AnnualRemark
		wantErr  bool
	}{
		{name: "v1", in: remarkAnnual, want: base},
		{name: "v2 december", in: remarkAnnual + " | Bulan Kerja : 12", want: v2},
		{name: "v2 resign", in: remarkAnnual + " | Bulan Kerja : 6 | Masa Pajak Terakhir (resign)", want: resign},
		{name: "v1 negative pkp", in: "Bruto : 72,000,000 | Pengurang : 2,160,000 | Biaya Jabatan : 3,600,000 | PTKP : 54,000,000 | PKP : -1,500,000 | PPh Setahun : -75,000 | PPh Dibayar : 550,000", want: neg},
		{name: "ter remark", in: remarkTER, wantErr: true},
		{name: "missing field", in: "Bruto : 72,000,000 | Pengurang : 2,160,000", wantErr: true},
		{name: "months zero", in: remarkAnnual + " | Bulan Kerja : 0", wantErr: true},
		{name: "months 13", in: remarkAnnual + " | Bulan Kerja : 13", wantErr: true},
		{name: "unknown tail", in: remarkAnnual + " | Bulan Kerja : 6 | Lain", wantErr: true},
		{name: "tail without months", in: remarkAnnual + " | Masa Pajak Terakhir (resign)", wantErr: true},
		{name: "bad amount", in: "Bruto : 72.000.000 | Pengurang : 0 | Biaya Jabatan : 0 | PTKP : 0 | PKP : 0 | PPh Setahun : 0 | PPh Dibayar : 0", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseAnnualRemark(tt.in)
			if tt.wantErr {
				if !errors.Is(err, ErrRemark) {
					t.Fatalf("err = %v, want ErrRemark", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.WorkMonths != tt.want.WorkMonths || got.Resign != tt.want.Resign || !eqAll(
				[]decimal.Decimal{got.Bruto, got.Pengurang, got.BiayaJab, got.PTKP, got.PKP, got.PPhYear, got.PPhPaid},
				[]decimal.Decimal{tt.want.Bruto, tt.want.Pengurang, tt.want.BiayaJab, tt.want.PTKP, tt.want.PKP, tt.want.PPhYear, tt.want.PPhPaid}) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func eqAll(a, b []decimal.Decimal) bool {
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

// Lines of one NIK: salary 5,600,000 taxable (T1 5,000,000 + T2 650,000, P4 30,000, P8 20,000), a non-taxable T3,
// and the P1 row.
func terLines(p1, remark string) []pphDocLine {
	return []pphDocLine{
		{ID: 1, Tax: true, Amount: pd("5000000")},
		{ID: 2, Tax: true, Amount: pd("650000")},
		{ID: 3, Amount: pd("999999")},
		{P: true, ID: pphIDAbsen, Amount: pd("30000")},
		{P: true, ID: pphIDDeduction, Amount: pd("20000")},
		{P: true, ID: pphIDP1, Amount: pd(p1), Remark: remark},
	}
}

func docInput(yymm int, allowNeg bool, lines map[string][]pphDocLine) pphDocInput {
	in := pphDocInput{YYMM: yymm, AllowNeg: allowNeg, Lines: lines}
	for _, nik := range []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7"} {
		if _, ok := lines[nik]; ok {
			in.Heads = append(in.Heads, PPHDocHead{NIK: nik, Nama: "N" + nik})
		}
	}
	return in
}

func TestPPHDocMonthly(t *testing.T) {
	thr := "Kategori : A | Penghasilan : 10,050,001 - 10,350,000 | Tarif : 2.25 % | THR : 4,600,000 | PPh THR : 100,000"
	// G = 5,600,000; with THR G' = 10,200,000 → ROUND(229,500) − 100,000 = 129,500
	negRemark := "Kategori : A | Penghasilan : 10,050,001 - 10,350,000 | Tarif : 2.25 % | THR : 4,600,000 | PPh THR : 300,000"
	tests := []struct {
		name              string
		allowNeg          bool
		lines             []pphDocLine
		wantPPh, wantTER  string // "" = left out
		mismatch, skipped int
		nopph             int
	}{
		{name: "ter", lines: terLines("14000", remarkTER), wantPPh: "14000", wantTER: "14000"},
		{name: "thr", lines: terLines("129500", thr), wantPPh: "129500", wantTER: "229500"},
		{name: "negative allowed", allowNeg: true, lines: terLines("-70500", negRemark), wantPPh: "-70500", wantTER: "229500"},
		{name: "negative floored", lines: terLines("0", negRemark), wantPPh: "0", wantTER: "229500"},
		{name: "negative not allowed but stored", lines: terLines("-70500", negRemark), mismatch: 1},
		{name: "p1 differs", lines: terLines("14001", remarkTER), mismatch: 1},
		{name: "gross outside band", lines: append(terLines("14000", remarkTER), pphDocLine{ID: 9, Tax: true, Amount: pd("100000")}), mismatch: 1},
		{name: "broken remark", lines: terLines("14000", "Kategori : A | Penghasilan : x | Tarif : 1 %"), mismatch: 1},
		{name: "unknown remark", lines: terLines("14000", "manual"), mismatch: 1},
		{name: "annual remark", lines: terLines("62000", remarkAnnual), skipped: 1},
		{name: "no p1", lines: terLines("0", "")[:5], nopph: 1},
		{name: "p1 null without remark", lines: []pphDocLine{{P: true, ID: pphIDP1, Null: true}}, nopph: 1},
		{name: "p1 null with remark", lines: []pphDocLine{{ID: 1, Tax: true, Amount: pd("5600000")},
			{P: true, ID: pphIDP1, Null: true, Remark: remarkTER}}, mismatch: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := buildPPHMonthly(docInput(202703, tt.allowNeg, map[string][]pphDocLine{"A1": tt.lines}))
			if d.Mismatch != tt.mismatch || d.Skipped != tt.skipped || d.NoPPh != tt.nopph {
				t.Fatalf("counts %+v", d.PPHDocCounts)
			}
			if tt.wantPPh == "" {
				if len(d.Emps) != 0 {
					t.Fatalf("emps %+v", d.Emps)
				}
				return
			}
			if len(d.Emps) != 1 {
				t.Fatalf("emps %+v", d.Emps)
			}
			e := d.Emps[0]
			if !e.PPh.Equal(pd(tt.wantPPh)) || !e.PPhTER.Equal(pd(tt.wantTER)) || !e.Gross.Equal(pd("5600000")) || e.NIK != "A1" {
				t.Fatalf("emp %+v", e)
			}
		})
	}
}

func TestPPHDocMonthly_InfoAndOrder(t *testing.T) {
	a := append(terLines("14000", remarkTER),
		pphDocLine{P: true, ID: pphIDSubsidy, Amount: pd("-14000")},
		pphDocLine{P: true, ID: pphIDCompany, Amount: pd("3000")},
		pphDocLine{P: true, ID: pphIDAddition, Amount: pd("-500")},
		pphDocLine{P: true, ID: 7, Tax: true, Amount: pd("0")}) // P0/P1/P5 excluded from G; a taxable P7 row would count
	d := buildPPHMonthly(docInput(202703, true, map[string][]pphDocLine{
		"A2": terLines("14000", remarkTER), "A1": a, "A3": terLines("1", remarkTER)}))
	if len(d.Emps) != 2 || d.Emps[0].NIK != "A1" || d.Emps[1].NIK != "A2" || d.Mismatch != 1 {
		t.Fatalf("emps %+v counts %+v", d.Emps, d.PPHDocCounts)
	}
	i := d.Emps[0].PPHInfo
	if !i.Subsidi.Equal(pd("-14000")) || !i.PPhCompany.Equal(pd("3000")) || !i.Addition.Equal(pd("-500")) {
		t.Fatalf("info %+v", i)
	}
	if !d.Emps[1].Subsidi.IsZero() {
		t.Fatalf("info A2 %+v", d.Emps[1].PPHInfo)
	}
}

func TestPPHDocDecSettle(t *testing.T) {
	v2Resign := remarkAnnual + " | Bulan Kerja : 6 | Masa Pajak Terakhir (resign)"
	lines := func(p1, remark string) []pphDocLine {
		return []pphDocLine{
			{ID: 1, Tax: true, Amount: pd("6000000")},
			{ID: pphIDTHRBonus, Tax: true, Amount: pd("6000000")}, // T75 left out of the current gross
			{P: true, ID: pphIDTHRBonus, Tax: true, Amount: pd("1")},
			{P: true, ID: pphIDAbsen, Amount: pd("100000")},
			{P: true, ID: pphIDP1, Amount: pd(p1), Remark: remark},
		}
	}
	tests := []struct {
		name              string
		yymm              int
		lines             []pphDocLine
		want              string
		resign            bool
		mismatch, skipped int
	}{
		{name: "december v1", yymm: 202712, lines: lines("62000", remarkAnnual), want: "62000"},
		{name: "december v2", yymm: 202712, lines: lines("62000", remarkAnnual+" | Bulan Kerja : 12"), want: "62000"},
		{name: "over withheld", yymm: 202712, lines: lines("-38000", "Bruto : 72,000,000 | Pengurang : 2,160,000 | Biaya Jabatan : 3,600,000 | PTKP : 54,000,000 | PKP : 12,240,000 | PPh Setahun : 612,000 | PPh Dibayar : 650,000"), want: "-38000"},
		{name: "resign v2", yymm: 202706, lines: lines("62000", v2Resign), want: "62000", resign: true},
		{name: "resign marker in december", yymm: 202712, lines: lines("62000", v2Resign), mismatch: 1},
		{name: "annual without marker outside december", yymm: 202706, lines: lines("62000", remarkAnnual+" | Bulan Kerja : 6"), mismatch: 1},
		{name: "p1 differs", yymm: 202712, lines: lines("62001", remarkAnnual), mismatch: 1},
		{name: "broken", yymm: 202712, lines: lines("62000", "Bruto : x"), mismatch: 1},
		{name: "ter month (not the annual month)", yymm: 202706, lines: lines("14000", remarkTER), skipped: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := buildPPHDecSettle(docInput(tt.yymm, true, map[string][]pphDocLine{"A1": tt.lines}))
			if d.Mismatch != tt.mismatch || d.Skipped != tt.skipped {
				t.Fatalf("counts %+v", d.PPHDocCounts)
			}
			if tt.want == "" {
				if len(d.Emps) != 0 {
					t.Fatalf("emps %+v", d.Emps)
				}
				return
			}
			if len(d.Emps) != 1 {
				t.Fatalf("emps %+v", d.Emps)
			}
			e := d.Emps[0]
			// current gross: 6,000,000 (T75 and the taxable P75 left out) − P4 100,000
			if !e.PPh.Equal(pd(tt.want)) || !e.CurGross.Equal(pd("5900000")) || e.Remark.Resign != tt.resign {
				t.Fatalf("emp %+v", e)
			}
		})
	}
}

// TestPPHDocGross_MatchesEngine pins pphGross to engine pphGrossWhere semantics: taxable T and P rows count, P0/P1/P5
// never, P4/P8 are subtracted whether taxable or not (a taxable P4 is added and subtracted, like the engine).
func TestPPHDocGross_MatchesEngine(t *testing.T) {
	lines := []pphDocLine{
		{ID: 1, Tax: true, Amount: pd("1000")},
		{P: true, ID: 20, Tax: true, Amount: pd("50")},
		{P: true, ID: pphIDP1, Tax: true, Amount: pd("7")},
		{P: true, ID: pphIDSubsidy, Tax: true, Amount: pd("7")},
		{P: true, ID: pphIDCompany, Tax: true, Amount: pd("7")},
		{P: true, ID: pphIDAbsen, Tax: true, Amount: pd("30")},
		{P: true, ID: pphIDDeduction, Amount: pd("20")},
		{ID: pphIDTHRBonus, Tax: true, Amount: pd("400")},
	}
	if g := pphGross(lines, 0); !g.Equal(pd("1430")) {
		t.Fatalf("G = %s", g)
	}
	if g := pphGross(lines, pphIDTHRBonus); !g.Equal(pd("1030")) {
		t.Fatalf("G without 75 = %s", g)
	}
}

// T109 review: G <= 0. A zero gross lying in the band (the first TER band starts at 0) owes nothing and matches P1 = 0;
// a negative gross is in no band, so the remark cannot be genuine and the NIK counts as mismatch; with THR the
// check uses G + THR.
func TestPPHDocMonthly_NonPositiveGross(t *testing.T) {
	zero := "Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.25 %"
	thr := "Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.25 % | THR : 1,000,000 | PPh THR : 0"
	tests := []struct {
		name     string
		lines    []pphDocLine
		wantOK   bool
		wantPPh  string
		mismatch int
	}{
		{name: "G = 0", lines: []pphDocLine{{P: true, ID: pphIDP1, Amount: pd("0"), Remark: zero}}, wantOK: true, wantPPh: "0"},
		{name: "G = 0 but P1 > 0", lines: []pphDocLine{{P: true, ID: pphIDP1, Amount: pd("5"), Remark: zero}}, mismatch: 1},
		{name: "G < 0", lines: []pphDocLine{{ID: 1, Tax: true, Amount: pd("100000")}, {P: true, ID: pphIDAbsen, Amount: pd("150000")},
			{P: true, ID: pphIDP1, Amount: pd("0"), Remark: zero}}, mismatch: 1},
		{name: "G < 0 rescued by THR", lines: []pphDocLine{{ID: 1, Tax: true, Amount: pd("100000")}, {P: true, ID: pphIDAbsen, Amount: pd("150000")},
			{P: true, ID: pphIDP1, Amount: pd("2375"), Remark: thr}}, wantOK: true, wantPPh: "2375"}, // (−50,000 + 1,000,000) × 0.25 % = 2,375
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := buildPPHMonthly(docInput(202703, true, map[string][]pphDocLine{"A1": tt.lines}))
			if d.Mismatch != tt.mismatch || (len(d.Emps) == 1) != tt.wantOK {
				t.Fatalf("emps %+v counts %+v", d.Emps, d.PPHDocCounts)
			}
			if tt.wantOK && !d.Emps[0].PPh.Equal(pd(tt.wantPPh)) {
				t.Fatalf("emp %+v", d.Emps[0])
			}
		})
	}
}
