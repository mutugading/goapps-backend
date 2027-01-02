package report

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
)

// PPHSLIP01 annual tax slip (11§2.5, D-92 (3)(4)(6a), D-87 (4)): one workbook per division and year with the ACTUAL
// taxable income and withheld PPh per NIK, pivoted Jan..Dec. A month counts only when its period is CLOSED and has an
// ACTIVE top-level run (ENGINE or LEGACY, like the engine's ytdSQL); every other month stays empty with a note, there is
// no estimate and no tariff is recomputed (this is not the engine). THR/Bonus come from v_pyr_thr_detail events CLOSED in
// that year (D-56), the adjustments from pyr_tax_adj of the CLOSED months. PPh paid through pyr_addition P7 (which ytdSQL
// adds to TaxPaid) is NOT included: open point for the user, noted in the Ringkasan sheet. Every line is ROUND'ed to rupiah before it is summed (D-87 (6c)).
// The composition mirrors run/loader_tax.go ytdSQL (read only, not imported):
//
//	Bruto bulan = Σ tax=2 tax_paid_company≠Y id≠75 − Σ P4, P8 · PPh = P1 · P5 = P5
//	THR/Bonus   = Σ Tunjangan ≠ 0 (bruto) · PPh = Potongan no 1 (THR), no 1, 3 (Bonus)
//
// A NIK with another placement (pe_prev_employee_id chain or shared effective key NPWP→KTP, in scope) is NOT merged: it
// gets a note only (D-92 (6a), D-108 (2)(b)).

// pphMonths is the number of month columns.
const pphMonths = 12

// pphExcludedID is the salary component id left out of the monthly bruto (THR paid through payroll, D-29).
const pphExcludedID = 75

// Detail line sources.
const (
	PPHSourceSalary = "GAJI"
	PPHSourceTHR    = "THR"
	PPHSourceBonus  = "BONUS"
)

const typeTunjangan = "Tunjangan"

// PPHMonth is the state of one month of the year.
type PPHMonth struct {
	YYMM   int
	Status string // period status; "" = no period
	Kind   string // run kind ENGINE | LEGACY of a CLOSED month; "" = no run
	RunID  int64
}

// Closed reports whether the month is shown (CLOSED period with an ACTIVE run).
func (m PPHMonth) Closed() bool { return m.Status == statusClosed && m.RunID != 0 }

// Note is the footer text of a month that is not shown.
func (m PPHMonth) Note() string {
	switch {
	case m.Closed():
		return ""
	case m.Status == "":
		return "belum ada periode"
	case m.Status == statusClosed:
		return "CLOSED tanpa run ACTIVE"
	default:
		return "belum CLOSED (" + m.Status + ")"
	}
}

// PPHLine is one row of the Detail or Ditanggung sheet: a component of one NIK, Σ ROUND(amount) per month, or a THR /
// Bonus line in its own column.
type PPHLine struct {
	NIK, Nama string
	Source    string // GAJI | THR | BONUS
	Comp      Comp
	Months    [pphMonths]decimal.Decimal
	Has       [pphMonths]bool
	Thr       decimal.Decimal
	Bonus     decimal.Decimal
}

// Total is Σ months + THR + Bonus.
func (l PPHLine) Total() decimal.Decimal {
	t := l.Thr.Add(l.Bonus)
	for _, v := range l.Months {
		t = t.Add(v)
	}
	return t
}

// PPHEmp is one row of the Ringkasan sheet.
type PPHEmp struct {
	NIK, Nama      string
	OtherPlacement bool
	IDConflict     bool // the tax subject holds two different 16-digit NPWPs or KTPs: split per placement, CEK TAX (D-134 (5))
	Bruto, P1, P5  [pphMonths]decimal.Decimal
	ThrGross       decimal.Decimal
	ThrPPh         decimal.Decimal
	BonusGross     decimal.Decimal
	BonusPPh       decimal.Decimal
	AdjEarn        decimal.Decimal // pyr_tax_adj Tunjangan
	AdjDeduct      decimal.Decimal // pyr_tax_adj Potongan
}

// TotalBruto is Σ monthly bruto + THR + Bonus + adj Tunjangan.
func (e PPHEmp) TotalBruto() decimal.Decimal {
	return sumMonths(e.Bruto).Add(e.ThrGross).Add(e.BonusGross).Add(e.AdjEarn)
}

// TotalPPh is Σ P1 + PPh THR + PPh Bonus.
func (e PPHEmp) TotalPPh() decimal.Decimal { return sumMonths(e.P1).Add(e.ThrPPh).Add(e.BonusPPh) }

func sumMonths(a [pphMonths]decimal.Decimal) decimal.Decimal {
	t := decimal.Zero
	for _, v := range a {
		t = t.Add(v)
	}
	return t
}

// PPHAnnualData is the loaded year.
type PPHAnnualData struct {
	Year          int
	Division      string
	Months        [pphMonths]PPHMonth
	Detail        []PPHLine // tax=2, tax_paid_company ≠ Y, plus THR/Bonus Tunjangan lines
	PaidByCompany []PPHLine // tax=2, tax_paid_company = Y
	Emps          []PPHEmp
	SkippedNoHead int
}

// MonthsClosed is the number of months shown.
func (d PPHAnnualData) MonthsClosed() int {
	n := 0
	for _, m := range d.Months {
		if m.Closed() {
			n++
		}
	}
	return n
}

// RunKinds is the run kind per month ("" when the month is not shown), for the audit row.
func (d PPHAnnualData) RunKinds() []string {
	out := make([]string, pphMonths)
	for i, m := range d.Months {
		if m.Closed() {
			out[i] = m.Kind
		}
	}
	return out
}

// pphSalaryLine is one salary detail line of a shown month.
type pphSalaryLine struct {
	NIK, Nama string
	Month     int // 0..11
	Type      string
	ID        int
	Name      string
	Serial    int
	Tax2, TPC bool
	Amount    decimal.Decimal
}

// pphThrLine is one v_pyr_thr_detail line of a CLOSED event of the year.
type pphThrLine struct {
	NIK    string
	Kind   string // Thr | Bonus
	Type   string // Tunjangan | Potongan
	No     int
	Name   string
	Amount decimal.Decimal
}

// pphAdj is one pyr_tax_adj row of the year; only rows of a shown (CLOSED) month count (D-87 (4), D-92 (3)).
type pphAdj struct {
	NIK    string
	Month  int // 0..11
	Type   string
	Amount decimal.Decimal
}

// pphIdent is the name and the other-placement flag of a NIK of the division.
type pphIdent struct {
	Nama     string
	Other    bool
	Conflict bool
}

type pphInput struct {
	Year     int
	Division string
	Months   [pphMonths]PPHMonth
	Salary   []pphSalaryLine
	Thr      []pphThrLine
	Adj      []pphAdj
	Ident    map[string]pphIdent
	NoHead   int
}

func isTypeP(typ string) bool { return typ == typePotongan || typ == "P" }

func compType(typ string) string {
	if isTypeP(typ) {
		return "P"
	}
	return "T"
}

// pphBuilder aggregates the raw lines of one year (pure, no I/O): every amount is ROUND'ed to rupiah before it is summed.
type pphBuilder struct {
	ident           map[string]pphIdent
	emps            map[string]*PPHEmp
	detail, company map[string]*PPHLine
}

func (b *pphBuilder) emp(nik, nama string) *PPHEmp {
	e, ok := b.emps[nik]
	if !ok {
		e = &PPHEmp{NIK: nik}
		if id, ok := b.ident[nik]; ok {
			e.Nama, e.OtherPlacement, e.IDConflict = id.Nama, id.Other, id.Conflict
		}
		b.emps[nik] = e
	}
	if e.Nama == "" {
		e.Nama = nama
	}
	return e
}

func (b *pphBuilder) line(m map[string]*PPHLine, nik, source string, c Comp) *PPHLine {
	k := nik + "|" + source + "|" + c.Key()
	l, ok := m[k]
	if !ok {
		l = &PPHLine{NIK: nik, Source: source, Comp: c}
		m[k] = l
	}
	return l
}

// salary adds one salary line: bruto (tax=2, not paid by the company, not id 75, minus P4/P8), P1, P5, and the
// Detail/Ditanggung pivot (tax=2 only).
func (b *pphBuilder) salary(s pphSalaryLine) {
	e := b.emp(s.NIK, s.Nama)
	v, i := roundRupiah(s.Amount), s.Month
	if s.Tax2 && !s.TPC && s.ID != pphExcludedID {
		e.Bruto[i] = e.Bruto[i].Add(v)
	}
	if isTypeP(s.Type) {
		switch s.ID {
		case 4, 8:
			e.Bruto[i] = e.Bruto[i].Sub(v)
		case 1:
			e.P1[i] = e.P1[i].Add(v)
		case 5:
			e.P5[i] = e.P5[i].Add(v)
		}
	}
	if !s.Tax2 {
		return
	}
	m := b.detail
	if s.TPC {
		m = b.company
	}
	l := b.line(m, s.NIK, PPHSourceSalary, Comp{Type: compType(s.Type), ID: s.ID, Name: s.Name, Serial: s.Serial})
	l.Months[i], l.Has[i] = l.Months[i].Add(v), true
}

// thr adds one THR/Bonus line: Potongan no 1 (THR) or no 1, 3 (Bonus) is PPh withheld; Tunjangan ≠ 0 is bruto and a
// Detail line in the THR or BONUS column (as ytdSQL, D-56).
func (b *pphBuilder) thr(t pphThrLine) {
	e := b.emp(t.NIK, "")
	v := roundRupiah(t.Amount)
	bonus := strings.EqualFold(t.Kind, "Bonus")
	if isTypeP(t.Type) {
		b.thrPPh(e, bonus, t.No, v)
		return
	}
	if v.IsZero() {
		return
	}
	if bonus {
		e.BonusGross = e.BonusGross.Add(v)
		l := b.line(b.detail, t.NIK, PPHSourceBonus, Comp{Type: "T", ID: t.No, Name: t.Name, Serial: unknownSerial})
		l.Bonus = l.Bonus.Add(v)
		return
	}
	e.ThrGross = e.ThrGross.Add(v)
	l := b.line(b.detail, t.NIK, PPHSourceTHR, Comp{Type: "T", ID: t.No, Name: t.Name, Serial: unknownSerial})
	l.Thr = l.Thr.Add(v)
}

func (b *pphBuilder) thrPPh(e *PPHEmp, bonus bool, no int, v decimal.Decimal) {
	switch {
	case bonus && (no == 1 || no == 3):
		e.BonusPPh = e.BonusPPh.Add(v)
	case !bonus && no == 1:
		e.ThrPPh = e.ThrPPh.Add(v)
	}
}

// adj adds one pyr_tax_adj row (ROUND'ed) of a CLOSED month: Tunjangan to AdjEarn, Potongan to AdjDeduct.
func (b *pphBuilder) adj(a pphAdj) {
	e := b.emp(a.NIK, "")
	v := roundRupiah(a.Amount)
	switch a.Type {
	case typeTunjangan:
		e.AdjEarn = e.AdjEarn.Add(v)
	case typePotongan:
		e.AdjDeduct = e.AdjDeduct.Add(v)
	}
}

// buildPPHAnnual aggregates the raw lines of the year.
func buildPPHAnnual(in pphInput) PPHAnnualData {
	d := PPHAnnualData{Year: in.Year, Division: in.Division, Months: in.Months, SkippedNoHead: in.NoHead}
	b := &pphBuilder{ident: in.Ident, emps: map[string]*PPHEmp{}, detail: map[string]*PPHLine{}, company: map[string]*PPHLine{}}
	for _, s := range in.Salary {
		b.salary(s)
	}
	for _, t := range in.Thr {
		b.thr(t)
	}
	for _, a := range in.Adj {
		if in.Months[a.Month].Closed() {
			b.adj(a)
		}
	}
	for _, e := range b.emps {
		d.Emps = append(d.Emps, *e)
	}
	sort.Slice(d.Emps, func(i, j int) bool { return d.Emps[i].NIK < d.Emps[j].NIK })
	d.Detail, d.PaidByCompany = sortedLines(b.detail, b.emps), sortedLines(b.company, b.emps)
	return d
}

var pphSourceOrder = map[string]int{PPHSourceSalary: 0, PPHSourceTHR: 1, PPHSourceBonus: 2}

func sortedLines(m map[string]*PPHLine, emps map[string]*PPHEmp) []PPHLine {
	out := make([]PPHLine, 0, len(m))
	for _, l := range m {
		l.Nama = emps[l.NIK].Nama
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.NIK != b.NIK {
			return a.NIK < b.NIK
		}
		if a.Source != b.Source {
			return pphSourceOrder[a.Source] < pphSourceOrder[b.Source]
		}
		return compLess(a.Comp, b.Comp)
	})
	return out
}

// loadPPHAnnual reads the year inside tx (RLS scope of the caller). No CLOSED month = ErrNoRun.
func loadPPHAnnual(ctx context.Context, tx *sql.Tx, q Query) (PPHAnnualData, error) {
	year := q.YYMM / 100
	in := pphInput{Year: year, Division: q.Division, Ident: map[string]pphIdent{}}
	if err := loadPPHMonths(ctx, tx, q.CompanyID, q.Division, year, &in.Months); err != nil {
		return PPHAnnualData{}, err
	}
	var runs []int64
	for _, m := range in.Months {
		if m.Closed() {
			runs = append(runs, m.RunID)
		}
	}
	if len(runs) == 0 {
		return PPHAnnualData{}, fmt.Errorf("%w: tidak ada bulan CLOSED tahun %d %s", ErrNoRun, year, q.Division)
	}
	if err := loadPPHSalary(ctx, tx, runs, &in); err != nil {
		return PPHAnnualData{}, err
	}
	if err := loadPPHThr(ctx, tx, q, year, &in); err != nil {
		return PPHAnnualData{}, err
	}
	if err := loadPPHAdj(ctx, tx, q, year, &in); err != nil {
		return PPHAnnualData{}, err
	}
	if err := loadPPHIdent(ctx, tx, q, &in); err != nil {
		return PPHAnnualData{}, err
	}
	return buildPPHAnnual(in), nil
}

func loadPPHMonths(ctx context.Context, tx *sql.Tx, company int16, division string, year int, months *[pphMonths]PPHMonth) error {
	for i := range months {
		months[i] = PPHMonth{YYMM: year*100 + i + 1}
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.pp_yymm, p.pp_status::text, COALESCE(r.pr_id, 0), COALESCE(r.pr_kind::text, '')
FROM payroll.pyr_period p
LEFT JOIN payroll.pyr_run r ON r.pr_company_id = p.pp_company_id AND r.pr_yymm = p.pp_yymm AND r.pr_division = p.pp_division
  AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL AND r.pr_kind IN ('ENGINE', 'LEGACY')
WHERE p.pp_company_id = $1 AND p.pp_division = $2 AND p.pp_yymm BETWEEN $3 AND $4`, company, division, year*100+1, year*100+pphMonths)
	if err != nil {
		return fmt.Errorf("read periods of the year: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var m PPHMonth
		if err := rows.Scan(&m.YYMM, &m.Status, &m.RunID, &m.Kind); err != nil {
			return fmt.Errorf("scan period: %w", err)
		}
		months[m.YYMM%100-1] = m
	}
	return rows.Err()
}

func loadPPHSalary(ctx context.Context, tx *sql.Tx, runs []int64, in *pphInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.psd_nik, r.pr_yymm, d.psd_type::text, d.psd_id,
  COALESCE(m.pcm_name, d.psd_description, ''), COALESCE(m.pcm_serial, $2),
  COALESCE(d.psd_tax, 0) = 2, COALESCE(d.psd_tax_paid_company, 'N') = 'Y', COALESCE(d.psd_amount, 0)::text,
  h.psh_nik IS NOT NULL, COALESCE(h.psh_nama, '')
FROM payroll.pyr_salary_detail d
JOIN payroll.pyr_run r ON r.pr_id = d.psd_run_id
LEFT JOIN payroll.pyr_salary_head h ON h.psh_run_id = d.psd_run_id AND h.psh_nik = d.psd_nik
LEFT JOIN payroll.pyr_component_master m ON m.pcm_type = d.psd_type AND m.pcm_id = d.psd_id
WHERE d.psd_run_id = ANY($1::bigint[])
  AND (COALESCE(d.psd_tax, 0) = 2 OR (d.psd_type = 'Potongan' AND d.psd_id IN (1, 4, 5, 8)))
ORDER BY r.pr_yymm, d.psd_nik`, int64Array(runs), unknownSerial)
	if err != nil {
		return fmt.Errorf("read tax lines: %w", err)
	}
	defer closeRows(rows)
	orphans := map[string]struct{}{}
	for rows.Next() {
		var l pphSalaryLine
		var yymm int
		var amt string
		var head bool
		if err := rows.Scan(&l.NIK, &yymm, &l.Type, &l.ID, &l.Name, &l.Serial, &l.Tax2, &l.TPC, &amt, &head, &l.Nama); err != nil {
			return fmt.Errorf("scan tax line: %w", err)
		}
		if !head {
			orphans[fmt.Sprintf("%d|%s", yymm, l.NIK)] = struct{}{} // D-70: counted only, never logged (PII)
			continue
		}
		v, err := decimal.NewFromString(amt)
		if err != nil {
			return fmt.Errorf("tax line amount: %w", err)
		}
		l.Amount, l.Month = v, yymm%100-1
		in.Salary = append(in.Salary, l)
	}
	in.NoHead = len(orphans)
	return rows.Err()
}

func loadPPHThr(ctx context.Context, tx *sql.Tx, q Query, year int, in *pphInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.td_nik, d.td_type, d.td_jenis, d.td_no, COALESCE(d.td_description, ''), d.td_amount::text
FROM payroll.v_pyr_thr_detail d
JOIN payroll.pyr_employee e ON e.pe_id = d.ptd_employee_id AND e.pe_company_id = $1
WHERE d.td_division = $2 AND d.is_closed AND d.td_type IN ('Thr', 'Bonus') AND d.td_yymm BETWEEN $3 AND $4`,
		q.CompanyID, q.Division, year*100+1, year*100+pphMonths)
	if err != nil {
		return fmt.Errorf("read THR/Bonus: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var t pphThrLine
		var amt string
		if err := rows.Scan(&t.NIK, &t.Kind, &t.Type, &t.No, &t.Name, &amt); err != nil {
			return fmt.Errorf("scan THR/Bonus: %w", err)
		}
		v, err := decimal.NewFromString(amt)
		if err != nil {
			return fmt.Errorf("THR/Bonus amount: %w", err)
		}
		t.Amount = v
		in.Thr = append(in.Thr, t)
	}
	return rows.Err()
}

func loadPPHAdj(ctx context.Context, tx *sql.Tx, q Query, year int, in *pphInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT pta_nik, pta_yymm, pta_type, COALESCE(pta_amount, 0)::text FROM payroll.pyr_tax_adj
WHERE pta_company_id = $1 AND pta_division = $2 AND pta_yymm BETWEEN $3 AND $4`,
		q.CompanyID, q.Division, year*100+1, year*100+pphMonths)
	if err != nil {
		return fmt.Errorf("read tax adjustments: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var a pphAdj
		var yymm int
		var amt string
		if err := rows.Scan(&a.NIK, &yymm, &a.Type, &amt); err != nil {
			return fmt.Errorf("scan tax adjustment: %w", err)
		}
		v, err := decimal.NewFromString(amt)
		if err != nil {
			return fmt.Errorf("tax adjustment amount: %w", err)
		}
		a.Amount, a.Month = v, yymm%100-1
		in.Adj = append(in.Adj, a)
	}
	return rows.Err()
}

// loadPPHIdent reads the name of every NIK of the year, whether it has another placement visible in scope (the tax subject
// of payroll.fn_ytd_subject, the same members ytdSQL merges (D-92 (6a), D-134 (1)), or a later placement whose
// pe_prev_employee_id points to it), and whether it belongs to a subject fn_ytd_subject splits for an identity conflict
// (D-134 (5), the same decision as run and A1): its own, or the one of a later placement pointing to it (the A1 flags that old
// placement CEK TAX too). The report row stays per NIK.
func loadPPHIdent(ctx context.Context, tx *sql.Tx, q Query, in *pphInput) error {
	seen := map[string]struct{}{}
	var niks []string
	add := func(n string) {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			niks = append(niks, n)
		}
	}
	for _, s := range in.Salary {
		add(s.NIK)
	}
	for _, t := range in.Thr {
		add(t.NIK)
	}
	for _, a := range in.Adj {
		add(a.NIK)
	}
	if len(niks) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `WITH t AS (
  SELECT e.pe_id, e.pe_nik, e.pe_nama FROM payroll.pyr_employee e
  WHERE e.pe_company_id = $1 AND e.pe_division = $2 AND e.pe_nik = ANY($3::text[])
), r AS (
  SELECT pe_id FROM t
  UNION SELECT o.pe_id FROM payroll.pyr_employee o JOIN t ON o.pe_prev_employee_id = t.pe_id WHERE o.pe_company_id = $1
), s AS (
  SELECT root_id, m_id, c_members FROM payroll.fn_ytd_subject($1::smallint, ARRAY(SELECT pe_id FROM r), $4, true)
), c AS (
  SELECT DISTINCT m_id FROM payroll.fn_ytd_members($1::smallint, ARRAY(SELECT root_id FROM s WHERE c_members > 0), $4, true)
)
SELECT t.pe_nik, t.pe_nama, EXISTS (SELECT 1 FROM s WHERE s.root_id = t.pe_id AND s.m_id <> s.root_id)
  OR EXISTS (SELECT 1 FROM payroll.pyr_employee o WHERE o.pe_company_id = $1 AND o.pe_prev_employee_id = t.pe_id),
  EXISTS (SELECT 1 FROM c WHERE c.m_id = t.pe_id)
FROM t`, q.CompanyID, q.Division, textArray(niks), a1Depth)
	if err != nil {
		return fmt.Errorf("read employees: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik string
		var id pphIdent
		if err := rows.Scan(&nik, &id.Nama, &id.Other, &id.Conflict); err != nil {
			return fmt.Errorf("scan employee: %w", err)
		}
		in.Ident[nik] = id
	}
	return rows.Err()
}

// ExportPPHAnnual loads the year of q.YYMM/100 and lets build write it; the audit row (jenis=pph_annual, counts,
// months_closed, run_kinds; no NIK, no amount) is written in the same transaction.
func (s *Service) ExportPPHAnnual(ctx context.Context, q Query, build func(PPHAnnualData) (rows int, err error)) error {
	q.AllowOpen, q.AllowLegacy = false, true // CLOSED months only; ENGINE or LEGACY run (D-92 (4))
	return s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		d, err := loadPPHAnnual(ctx, tx, q)
		if err != nil {
			return err
		}
		rows, err := build(d)
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, tx, q, "pph_annual", rows, map[string]any{"months_closed": d.MonthsClosed(),
			"run_kinds": d.RunKinds(), keySkippedNoHead: d.SkippedNoHead})
	})
}

// int64Array is the Postgres array literal of ids (passed as text, cast in SQL).
func int64Array(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// textArray is the Postgres array literal of strings, each quoted and escaped.
func textArray(vals []string) string {
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = `"` + esc.Replace(v) + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}
