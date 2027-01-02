package report

import (
	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/engine/money"
)

// PPh documents PPH_MONTHLY and PPH_DEC_SETTLE (D-93, 16§2.2) are built from the stored run only (D-93 (1)): pph_remark.go
// parses the P1 remark and cross checks it, this file recomputes the gross G from the detail rows the way engine
// pphGrossWhere does and builds the per-NIK documents, pph_doc_load.go reads the run. A NIK whose remark cannot be
// parsed or does not match is left out and only counted (Mismatch, never the NIK). engine.Calculate is not called;
// only the exported constant ALLOW_NEGATIVE_PPH is used.

// Component ids of the PPh gross (engine formula_pph.go, formula.go isPPh; 06§5).
const (
	pphIDSubsidy   = 0  // P0 subsidi PPh
	pphIDP1        = 1  // P1 PPh 21
	pphIDAbsen     = 4  // P4, subtracted from G
	pphIDCompany   = 5  // P5 PPh ditanggung perusahaan
	pphIDAddition  = 7  // P7 PPh addition (info, D-93 (5b))
	pphIDDeduction = 8  // P8 deduction impact, subtracted from G
	pphIDTHRBonus  = 75 // T75/P75, left out of the December current-month gross
)

// PPHDocHead is the head of one NIK in the run.
type PPHDocHead struct {
	NIK, Nama, Dept string
	TaxCode         string // psh_tax_code (PTKP status)
}

// PPHInfo are the PPh rows shown for information only, not part of the cross check (D-93 (5b)).
type PPHInfo struct {
	Subsidi    decimal.Decimal // P0
	PPhCompany decimal.Decimal // P5
	Addition   decimal.Decimal // P7
}

// PPHMonthlyEmp is one NIK of PPH_MONTHLY whose remark matched P1.
type PPHMonthlyEmp struct {
	PPHDocHead
	PPHInfo
	Remark TERRemark
	Gross  decimal.Decimal // G recomputed from the detail rows (salary only, without THR)
	PPhTER decimal.Decimal // ROUND((G + THR) × Tarif / 100, 0), before the PPh THR credit
	PPh    decimal.Decimal // P1
}

// PPHDecSettleEmp is one NIK of PPH_DEC_SETTLE (December, or the leaver month) whose remark matched P1.
type PPHDecSettleEmp struct {
	PPHDocHead
	PPHInfo
	Remark   AnnualRemark
	CurGross decimal.Decimal // gross of the settlement month (tax rows without id 75, − P4 − P8); info
	PPh      decimal.Decimal // P1: positive = kurang bayar, negative = lebih bayar
}

// PPHDocCounts are the counts of a PPh document load (audit: counts only, never NIKs).
type PPHDocCounts struct {
	RunID  int64
	Status string // period status
	// Skipped counts NIKs whose P1 belongs to the other document (annual remark in PPH_MONTHLY, TER remark in
	// PPH_DEC_SETTLE); NoPPh counts NIKs without a P1 amount; Mismatch counts unparseable or failed cross checks.
	Skipped, NoPPh, Mismatch int
	SkippedNoHead            int // detail rows without a head row (D-70)
}

// PPHMonthlyData is PPH_MONTHLY of one period and division, by NIK.
type PPHMonthlyData struct {
	PPHDocCounts
	Emps []PPHMonthlyEmp
}

// PPHDecSettleData is PPH_DEC_SETTLE of one period and division, by NIK.
type PPHDecSettleData struct {
	PPHDocCounts
	Emps []PPHDecSettleEmp
}

// pphDocLine is one stored detail row that the PPh documents read.
type pphDocLine struct {
	P      bool // Potongan
	ID     int
	Tax    bool // psd_tax = 2
	Amount decimal.Decimal
	Null   bool // psd_amount IS NULL
	Remark string
}

// pphDocInput is the loaded run: heads in NIK order and their lines.
type pphDocInput struct {
	YYMM     int
	AllowNeg bool // rule constant ALLOW_NEGATIVE_PPH (absent = allowed, engine allowNegativePPh)
	Heads    []PPHDocHead
	Lines    map[string][]pphDocLine
	counts   PPHDocCounts
}

// pphGross mirrors engine pphGrossWhere on stored rows: Σ taxable rows except P0/P1/P5, minus P4 and P8; dropID
// (> 0) leaves the taxable rows of that id out (December: 75). Stored amounts are the engine's ROUND(·,0) results.
func pphGross(lines []pphDocLine, dropID int) decimal.Decimal {
	var g decimal.Decimal
	for _, l := range lines {
		if l.P && (l.ID == pphIDSubsidy || l.ID == pphIDP1 || l.ID == pphIDCompany) {
			continue
		}
		if l.Tax && dropID > 0 && l.ID == dropID {
			continue
		}
		if l.Tax {
			g = money.Add(g, l.Amount)
		}
		if l.P && (l.ID == pphIDAbsen || l.ID == pphIDDeduction) {
			g = money.Sub(g, l.Amount)
		}
	}
	return g
}

// pphP1 returns the P1 row and the info rows of a NIK.
func pphP1(lines []pphDocLine) (p1 pphDocLine, found bool, info PPHInfo) {
	for _, l := range lines {
		if !l.P {
			continue
		}
		switch l.ID {
		case pphIDP1:
			p1, found = l, true
		case pphIDSubsidy:
			info.Subsidi = info.Subsidi.Add(l.Amount)
		case pphIDCompany:
			info.PPhCompany = info.PPhCompany.Add(l.Amount)
		case pphIDAddition:
			info.Addition = info.Addition.Add(l.Amount)
		}
	}
	return p1, found, info
}

// pphDocNIK classifies a NIK: its P1 row, or ok=false after counting it (no P1, or other remark kind).
func pphDocNIK(lines []pphDocLine, annual bool, c *PPHDocCounts) (p1 pphDocLine, info PPHInfo, ok bool) {
	p1, found, info := pphP1(lines)
	switch {
	case !found || (p1.Null && p1.Remark == ""):
		c.NoPPh++
	case annual && isTERRemark(p1.Remark), !annual && isAnnualRemark(p1.Remark):
		c.Skipped++
	case p1.Null:
		c.Mismatch++
	default:
		return p1, info, true
	}
	return p1, info, false
}

func buildPPHMonthly(in pphDocInput) PPHMonthlyData {
	d := PPHMonthlyData{PPHDocCounts: in.counts}
	for _, h := range in.Heads {
		lines := in.Lines[h.NIK]
		p1, info, ok := pphDocNIK(lines, false, &d.PPHDocCounts)
		if !ok {
			continue
		}
		r, err := ParseTERRemark(p1.Remark)
		if err != nil {
			d.Mismatch++
			continue
		}
		g := pphGross(lines, 0)
		ter, match := checkTER(r, g, p1.Amount, in.AllowNeg)
		if !match {
			d.Mismatch++
			continue
		}
		d.Emps = append(d.Emps, PPHMonthlyEmp{PPHDocHead: h, PPHInfo: info, Remark: r, Gross: g, PPhTER: ter, PPh: p1.Amount})
	}
	return d
}

func buildPPHDecSettle(in pphDocInput) PPHDecSettleData {
	d := PPHDecSettleData{PPHDocCounts: in.counts}
	for _, h := range in.Heads {
		lines := in.Lines[h.NIK]
		p1, info, ok := pphDocNIK(lines, true, &d.PPHDocCounts)
		if !ok {
			continue
		}
		r, err := ParseAnnualRemark(p1.Remark)
		if err != nil || !checkAnnual(r, p1.Amount, in.YYMM) {
			d.Mismatch++
			continue
		}
		d.Emps = append(d.Emps, PPHDecSettleEmp{PPHDocHead: h, PPHInfo: info, Remark: r,
			CurGross: pphGross(lines, pphIDTHRBonus), PPh: p1.Amount})
	}
	return d
}
