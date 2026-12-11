package report

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/engine/money"
)

// Remark parsing and the cross checks of the PPh documents (D-93 (1)): the PPh breakdown exists only as the P1
// psd_remarks text of the engine (formula_pph.go TER, formula_pph_annual.go annual). The parsers and checks here are
// pure functions; pph_doc.go builds the documents from them and pph_doc_load.go reads the stored run.

// ErrRemark is returned by the remark parsers for text that is not an engine PPh remark.
var ErrRemark = errors.New("report: remark PPh tidak dikenali")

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
