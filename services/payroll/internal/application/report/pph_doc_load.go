package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
)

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
