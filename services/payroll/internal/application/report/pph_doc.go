package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine/money"
)

// PPh documents PPH_MONTHLY and PPH_DEC_SETTLE (D-93, 16§2.2) are built from the stored run only (D-93 (1)): the PPh
// breakdown exists only as the P1 psd_remarks text of the engine (formula_pph.go TER, formula_pph_annual.go annual), so
// this file parses the remark, recomputes the gross G from the detail rows the way engine pphGrossWhere does, and cross
// checks the remark against P1. A NIK whose remark cannot be parsed or does not match is left out and only counted
// (Mismatch, never the NIK). engine.Calculate is not called; only the exported constant ALLOW_NEGATIVE_PPH is used.

// ErrRemark is returned by the remark parsers for text that is not an engine PPh remark.
var ErrRemark = errors.New("report: remark PPh tidak dikenali")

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

// TERRemark is the parsed P1 remark of a TER month:
// "Kategori : A | Penghasilan : 5,400,001 - 5,650,000 | Tarif : 0.25 % [| THR : 5,000,000 | PPh THR : 0]".
type TERRemark struct {
	Category         string
	BandMin, BandMax decimal.Decimal
	Rate             decimal.Decimal // percent, as printed (e.g. 0.25)
	HasTHR           bool
	THRGross, THRPPh decimal.Decimal // THR/Bonus gross and PPh THR already withheld (zero without THR)
}

// AnnualRemark is the parsed P1 remark of the annual computation (December, or the leaver month with tax v2):
// "Bruto : … | Pengurang : … | Biaya Jabatan : … | PTKP : … | PKP : … | PPh Setahun : … | PPh Dibayar : …
// [| Bulan Kerja : n [| Masa Pajak Terakhir (resign)]]". Amounts are whole rupiah (the engine prints ROUND(·,0)).
type AnnualRemark struct {
	Bruto, Pengurang, BiayaJab, PTKP, PKP decimal.Decimal
	PPhYear, PPhPaid                      decimal.Decimal
	WorkMonths                            int // 0 = not printed (tax v1)
	Resign                                bool
}

const (
	remarkSep          = " | "
	remarkResignMarker = "Masa Pajak Terakhir (resign)"
)

var reAmount = regexp.MustCompile(`^-?\d{1,3}(,\d{3})*$`)

// parseAmount reads an amount printed by engine thousands ("5,400,001", "-12,000").
func parseAmount(s string) (decimal.Decimal, error) {
	if !reAmount.MatchString(s) {
		return decimal.Zero, fmt.Errorf("%w: angka %q", ErrRemark, s)
	}
	return decimal.NewFromString(strings.ReplaceAll(s, ",", ""))
}

// remarkFields splits "K : V | K : V" and checks that the keys are exactly keys (in order). A trailing field may be
// left for the caller (rest).
func remarkFields(remark string, keys []string) (vals, rest []string, err error) {
	parts := strings.Split(remark, remarkSep)
	if len(parts) < len(keys) {
		return nil, nil, fmt.Errorf("%w: %d bagian", ErrRemark, len(parts))
	}
	for i, k := range keys {
		v, ok := strings.CutPrefix(parts[i], k+" : ")
		if !ok || v == "" {
			return nil, nil, fmt.Errorf("%w: bagian %d bukan %q", ErrRemark, i+1, k)
		}
		vals = append(vals, v)
	}
	return vals, parts[len(keys):], nil
}

// ParseTERRemark parses the P1 remark of a TER month (engine pph21.Eval).
func ParseTERRemark(remark string) (TERRemark, error) {
	var r TERRemark
	vals, rest, err := remarkFields(remark, []string{"Kategori", "Penghasilan", "Tarif"})
	if err != nil {
		return r, err
	}
	r.Category = vals[0]
	lo, hi, ok := strings.Cut(vals[1], " - ")
	if !ok {
		return r, fmt.Errorf("%w: penghasilan %q", ErrRemark, vals[1])
	}
	if r.BandMin, err = parseAmount(lo); err != nil {
		return r, err
	}
	if r.BandMax, err = parseAmount(hi); err != nil {
		return r, err
	}
	rate, ok := strings.CutSuffix(vals[2], " %")
	if !ok || strings.ContainsAny(rate, ", ") {
		return r, fmt.Errorf("%w: tarif %q", ErrRemark, vals[2])
	}
	if r.Rate, err = decimal.NewFromString(rate); err != nil || r.Rate.IsNegative() {
		return r, fmt.Errorf("%w: tarif %q", ErrRemark, vals[2])
	}
	switch len(rest) {
	case 0:
		return r, nil
	case 2:
		thr, _, err := remarkFields(strings.Join(rest, remarkSep), []string{"THR", "PPh THR"})
		if err != nil {
			return r, err
		}
		if r.THRGross, err = parseAmount(thr[0]); err != nil {
			return r, err
		}
		if r.THRPPh, err = parseAmount(thr[1]); err != nil {
			return r, err
		}
		r.HasTHR = true
		return r, nil
	default:
		return r, fmt.Errorf("%w: %d bagian tambahan", ErrRemark, len(rest))
	}
}

// ParseAnnualRemark parses the P1 remark of the annual computation (engine pph21Annual).
func ParseAnnualRemark(remark string) (AnnualRemark, error) {
	var r AnnualRemark
	vals, rest, err := remarkFields(remark, []string{"Bruto", "Pengurang", "Biaya Jabatan", "PTKP", "PKP", "PPh Setahun", "PPh Dibayar"})
	if err != nil {
		return r, err
	}
	for i, dst := range []*decimal.Decimal{&r.Bruto, &r.Pengurang, &r.BiayaJab, &r.PTKP, &r.PKP, &r.PPhYear, &r.PPhPaid} {
		if *dst, err = parseAmount(vals[i]); err != nil {
			return r, err
		}
	}
	if len(rest) == 0 {
		return r, nil
	}
	m, ok := strings.CutPrefix(rest[0], "Bulan Kerja : ")
	if !ok {
		return r, fmt.Errorf("%w: bagian %q", ErrRemark, rest[0])
	}
	if r.WorkMonths, err = strconv.Atoi(m); err != nil || r.WorkMonths < 1 || r.WorkMonths > 12 {
		return r, fmt.Errorf("%w: bulan kerja %q", ErrRemark, m)
	}
	switch {
	case len(rest) == 1:
	case len(rest) == 2 && rest[1] == remarkResignMarker:
		r.Resign = true
	default:
		return r, fmt.Errorf("%w: bagian tambahan %v", ErrRemark, rest[1:])
	}
	return r, nil
}

// isTERRemark and isAnnualRemark tell which engine branch wrote the remark (by its first key).
func isTERRemark(s string) bool    { return strings.HasPrefix(s, "Kategori : ") }
func isAnnualRemark(s string) bool { return strings.HasPrefix(s, "Bruto : ") }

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

// checkTER is the D-93 (1) TER cross check: G' = G + THR lies in the band, and
// P1 = ROUND(G' × Tarif / 100, 0) − PPh THR, floored at 0 unless ALLOW_NEGATIVE_PPH. It returns ROUND(G' × Tarif / 100).
// THR and PPh THR come from the remark, which prints whole rupiah: a THR gross with cents may round differently from
// the engine and then counts as mismatch (left out, never shown with a guessed figure).
func checkTER(r TERRemark, g, p1 decimal.Decimal, allowNeg bool) (decimal.Decimal, bool) {
	gt := money.Add(g, r.THRGross)
	if r.Category == "" || gt.LessThan(r.BandMin) || gt.GreaterThan(r.BandMax) {
		return decimal.Zero, false
	}
	ter := money.Round(money.Mul(gt, r.Rate).Shift(-2), 0)
	want := money.Sub(ter, r.THRPPh)
	if want.IsNegative() && !allowNeg {
		want = decimal.Zero
	}
	return ter, want.Equal(p1)
}

// checkAnnual is the D-93 (1) annual cross check: P1 = PPh Setahun − PPh Dibayar, and the resign marker matches the
// month (December never prints it; an annual remark outside December is the tax v2 leaver month, which always does). The remark amounts are rounded to whole rupiah: in the rare
// case of a v1 PPh Setahun ending in exactly .5 with a negative P1, ROUND(a) − b differs from ROUND(a − b) by 1 and the
// NIK is counted as mismatch rather than shown with a rounded figure.
func checkAnnual(r AnnualRemark, p1 decimal.Decimal, yymm int) bool {
	if r.Resign == (yymm%100 == 12) {
		return false
	}
	return money.Sub(r.PPhYear, r.PPhPaid).Equal(p1)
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

// LoadPPHMonthly reads PPH_MONTHLY inside tx (scoped, payroll_app): the ACTIVE ENGINE run of an APPROVED/CLOSED period
// (D-93 (2)); nik limits it to one NIK ("" = whole division).
func LoadPPHMonthly(ctx context.Context, tx *sql.Tx, q Query, nik string) (PPHMonthlyData, error) {
	in, err := loadPPHDoc(ctx, tx, q, nik)
	if err != nil {
		return PPHMonthlyData{}, err
	}
	return buildPPHMonthly(in), nil
}

// LoadPPHDecSettle reads PPH_DEC_SETTLE inside tx like LoadPPHMonthly. q.YYMM is the settlement month: December, or
// the leaver month of tax v2 (only the NIKs with an annual P1 remark are shown).
func LoadPPHDecSettle(ctx context.Context, tx *sql.Tx, q Query, nik string) (PPHDecSettleData, error) {
	in, err := loadPPHDoc(ctx, tx, q, nik)
	if err != nil {
		return PPHDecSettleData{}, err
	}
	return buildPPHDecSettle(in), nil
}

func loadPPHDoc(ctx context.Context, tx *sql.Tx, q Query, nik string) (pphDocInput, error) {
	in := pphDocInput{YYMM: q.YYMM, Lines: map[string][]pphDocLine{}}
	err := tx.QueryRowContext(ctx, `SELECT pp_status::text FROM payroll.pyr_period
WHERE pp_company_id = $1 AND pp_yymm = $2 AND pp_division = $3`, q.CompanyID, q.YYMM, q.Division).Scan(&in.counts.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return in, apperr.New(apperr.CodeNotFound, fmt.Sprintf("periode %d %s tidak ada (atau di luar scope)", q.YYMM, q.Division), nil)
	}
	if err != nil {
		return in, fmt.Errorf("read period: %w", err)
	}
	if in.counts.Status != statusApproved && in.counts.Status != statusClosed { // no AllowOpen (D-93 (2))
		return in, fmt.Errorf("%w (status %s, periode %d %s)", ErrPeriodNotApproved, in.counts.Status, q.YYMM, q.Division)
	}
	var ruleSet int
	err = tx.QueryRowContext(ctx, `SELECT pr_id, pr_rule_set_id FROM payroll.pyr_run
WHERE pr_company_id = $1 AND pr_yymm = $2 AND pr_division = $3 AND pr_status = 'ACTIVE' AND pr_kind = 'ENGINE'
  AND pr_parent_run_id IS NULL`, q.CompanyID, q.YYMM, q.Division).Scan(&in.counts.RunID, &ruleSet)
	if errors.Is(err, sql.ErrNoRows) {
		return in, fmt.Errorf("%w: %d %s", ErrNoRun, q.YYMM, q.Division)
	}
	if err != nil {
		return in, fmt.Errorf("find run: %w", err)
	}
	if in.AllowNeg, err = loadAllowNegPPh(ctx, tx, q, ruleSet); err != nil {
		return in, err
	}
	if err := loadPPHDocHeads(ctx, tx, in.counts.RunID, nik, &in); err != nil {
		return in, err
	}
	return in, loadPPHDocLines(ctx, tx, in.counts.RunID, nik, &in)
}

// loadAllowNegPPh reads ALLOW_NEGATIVE_PPH of the run's rule set like the rule set loader (a division row wins over the
// NULL row); absent = allowed (engine allowNegativePPh).
func loadAllowNegPPh(ctx context.Context, tx *sql.Tx, q Query, ruleSet int) (bool, error) {
	var v decimal.Decimal
	err := tx.QueryRowContext(ctx, `SELECT prc_value FROM payroll.pyr_rule_constant
WHERE prc_rule_set_id = $1 AND prc_company_id = $2 AND (prc_division IS NULL OR prc_division = $3) AND prc_key = $4
ORDER BY prc_division NULLS LAST LIMIT 1`, ruleSet, q.CompanyID, q.Division, engine.ConstAllowNegativePPh).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", engine.ConstAllowNegativePPh, err)
	}
	return !v.IsZero(), nil
}

func loadPPHDocHeads(ctx context.Context, tx *sql.Tx, runID int64, nik string, in *pphDocInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT psh_nik, COALESCE(psh_nama, ''), COALESCE(psh_dept, ''), COALESCE(psh_tax_code, '')
FROM payroll.pyr_salary_head WHERE psh_run_id = $1 AND ($2 = '' OR psh_nik = $2) ORDER BY psh_nik`, runID, nik)
	if err != nil {
		return fmt.Errorf("read head: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var h PPHDocHead
		if err := rows.Scan(&h.NIK, &h.Nama, &h.Dept, &h.TaxCode); err != nil {
			return fmt.Errorf("scan head: %w", err)
		}
		in.Heads = append(in.Heads, h)
	}
	return rows.Err()
}

func loadPPHDocLines(ctx context.Context, tx *sql.Tx, runID int64, nik string, in *pphDocInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.psd_nik, d.psd_type::text, d.psd_id, COALESCE(d.psd_tax, 0) = 2,
  COALESCE(d.psd_amount, 0)::text, d.psd_amount IS NULL, COALESCE(d.psd_remarks, '')
FROM payroll.pyr_salary_detail d
WHERE d.psd_run_id = $1 AND ($2 = '' OR d.psd_nik = $2)
  AND (COALESCE(d.psd_tax, 0) = 2 OR (d.psd_type = 'Potongan' AND d.psd_id IN (0, 1, 4, 5, 7, 8)))`, runID, nik)
	if err != nil {
		return fmt.Errorf("read detail: %w", err)
	}
	defer closeRows(rows)
	heads := make(map[string]bool, len(in.Heads))
	for _, h := range in.Heads {
		heads[h.NIK] = true
	}
	orphans := map[string]struct{}{}
	for rows.Next() {
		var n, typ, amt string
		var l pphDocLine
		if err := rows.Scan(&n, &typ, &l.ID, &l.Tax, &amt, &l.Null, &l.Remark); err != nil {
			return fmt.Errorf("scan detail: %w", err)
		}
		if !heads[n] {
			orphans[n] = struct{}{} // counted only (PII)
			continue
		}
		l.P = isTypeP(typ)
		if l.Amount, err = decimal.NewFromString(amt); err != nil {
			return fmt.Errorf("detail %s%d: %w", typ, l.ID, err)
		}
		in.Lines[n] = append(in.Lines[n], l)
	}
	in.counts.SkippedNoHead = len(orphans)
	return rows.Err()
}
