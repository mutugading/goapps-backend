package report

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
)

// Loading of the 1721-A1 year (T228): see a1.go for the grouping and the sums.

const (
	keyFormat     = "format"
	keySkipped    = "skipped"
	keyOpenMonths = "bulan_belum_closed" // D-127 (3): count only
	keyWider      = "subjek_lebih_luas"  // D-127 (6): count only
	keyIDConflict = "konflik_identitas"  // D-134 (5): rows split off a conflicting subject, count only
	keySigned     = "peta_disetujui"
)

// loadA1 reads the year inside tx (RLS scope of the caller).
func loadA1(ctx context.Context, tx *sql.Tx, q Query, year int, cfg A1Config) (A1Data, error) {
	if cfg.PIIKey == "" {
		return A1Data{}, ErrNoPIIKey
	}
	in := a1Input{CompanyID: q.CompanyID, Year: year, Unmasked: cfg.Unmasked, Emps: map[int64]*a1Emp{}, OutOfScope: map[int64]bool{}}
	if err := loadA1Closed(ctx, tx, q.CompanyID, year, &in); err != nil {
		return A1Data{}, err
	}
	if err := loadA1Map(ctx, tx, q.CompanyID, year, &in); err != nil {
		return A1Data{}, err
	}
	if err := loadA1Salary(ctx, tx, q.CompanyID, year, &in); err != nil {
		return A1Data{}, err
	}
	if err := loadA1ThrAdj(ctx, tx, q.CompanyID, year, &in); err != nil {
		return A1Data{}, err
	}
	if err := loadA1Members(ctx, tx, q.CompanyID, year, cfg.PIIKey, &in); err != nil {
		return A1Data{}, err
	}
	return buildA1(in), nil
}

// loadA1Closed reads every period of the year of the in-scope divisions (RLS) and whether it has an ACTIVE top-level run.
// A division takes part when at least one of its periods has such a run. Its last month is its last PERIOD of the year, with
// or without a run (T233): December, or the month a division stopped when no later period exists (D-127 (4)); that month must
// be CLOSED, else ErrA1NotClosed. Earlier periods that are not CLOSED are not summed but kept in OpenMonths (D-127 (3)).
// No such division = ErrNoRun.
func loadA1Closed(ctx context.Context, tx *sql.Tx, company int16, year int, in *a1Input) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.pp_division, p.pp_yymm, p.pp_status::text,
  EXISTS (SELECT 1 FROM payroll.pyr_run r WHERE r.pr_company_id = p.pp_company_id AND r.pr_yymm = p.pp_yymm
    AND r.pr_division = p.pp_division AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL)
FROM payroll.pyr_period p
WHERE p.pp_company_id = $1 AND p.pp_yymm BETWEEN $2 AND $3
ORDER BY 1, 2`, company, year*100+1, year*100+12)
	if err != nil {
		return fmt.Errorf("read periods of the year: %w", err)
	}
	defer closeRows(rows)
	var periods []a1Period
	for rows.Next() {
		var p a1Period
		if err := rows.Scan(&p.Div, &p.YYMM, &p.Status, &p.HasRun); err != nil {
			return fmt.Errorf("scan period: %w", err)
		}
		periods = append(periods, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	open := a1SplitMonths(periods, in)
	if len(in.Divisions) == 0 {
		return fmt.Errorf("%w: tidak ada run tahun %d", ErrNoRun, year)
	}
	if len(open) > 0 {
		return fmt.Errorf("%w (tahun %d, divisi %s)", ErrA1NotClosed, year, strings.Join(open, ", "))
	}
	return nil
}

// a1Period is one period of the year and whether it has an ACTIVE top-level run.
type a1Period struct {
	A1OpenMonth
	HasRun bool
}

// a1SplitMonths takes periods sorted by division then month, one division at a time (a1SplitDivision), and returns the
// divisions whose last period is not CLOSED.
func a1SplitMonths(periods []a1Period, in *a1Input) (lastOpen []string) {
	for start := 0; start < len(periods); {
		end := start + 1
		for end < len(periods) && periods[end].Div == periods[start].Div {
			end++
		}
		if a1SplitDivision(periods[start:end], in) {
			lastOpen = append(lastOpen, periods[start].Div)
		}
		start = end
	}
	return lastOpen
}

// a1SplitDivision handles the periods of one division: skipped when none has a run; otherwise the division and its last month
// are recorded, earlier periods not CLOSED go to OpenMonths, and it reports whether the last period is not CLOSED.
func a1SplitDivision(ps []a1Period, in *a1Input) bool {
	withRun := false
	for _, p := range ps {
		withRun = withRun || p.HasRun
	}
	if !withRun {
		return false
	}
	last := ps[len(ps)-1]
	in.Divisions = append(in.Divisions, last.Div)
	if in.LastMonths == nil {
		in.LastMonths = map[string]int{}
	}
	in.LastMonths[last.Div] = last.YYMM
	for _, p := range ps[:len(ps)-1] {
		if p.Status != statusClosed {
			in.OpenMonths = append(in.OpenMonths, p.A1OpenMonth)
		}
	}
	return last.Status != statusClosed
}

func loadA1Map(ctx context.Context, tx *sql.Tx, company int16, year int, in *a1Input) error {
	rows, err := tx.QueryContext(ctx, `SELECT pam_comp_type::text, pam_comp_id, pam_line, pam_sign = -1, pam_signed_off_at IS NOT NULL
FROM payroll.pyr_a1_line_map WHERE pam_company_id = $1 AND pam_year = $2`, company, year)
	if err != nil {
		return fmt.Errorf("read A1 line map: %w", err)
	}
	defer closeRows(rows)
	in.Map, in.Neg, in.Signed = map[a1Key]string{}, map[a1Key]bool{}, true
	for rows.Next() {
		var k a1Key
		var line string
		var neg, signed bool
		if err := rows.Scan(&k.Type, &k.ID, &line, &neg, &signed); err != nil {
			return fmt.Errorf("scan A1 line map: %w", err)
		}
		in.Map[k] = line
		if neg {
			in.Neg[k] = true
		}
		in.Signed = in.Signed && signed
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(in.Map) == 0 {
		return fmt.Errorf("%w (tahun %d)", ErrA1NoMap, year)
	}
	return nil
}

// a1Months joins the CLOSED periods of the year with their ACTIVE top-level run (ENGINE or LEGACY).
const a1Months = `payroll.pyr_period p
JOIN payroll.pyr_run r ON r.pr_company_id = p.pp_company_id AND r.pr_yymm = p.pp_yymm AND r.pr_division = p.pp_division
  AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL AND r.pr_kind IN ('ENGINE', 'LEGACY')`

func (in *a1Input) emp(id int64, nik, div string) *a1Emp {
	e, ok := in.Emps[id]
	if !ok {
		e = &a1Emp{ID: id, NIK: nik, Div: div}
		in.Emps[id] = e
	}
	return e
}

func (e *a1Emp) month(yymm int) {
	e.HasData = true
	if e.First == 0 || yymm < e.First {
		e.First = yymm
	}
	if yymm > e.Last {
		e.Last = yymm
	}
}

// loadA1Salary reads the salary lines of the CLOSED months: bruto (tax=2), P1/P4/P8, and every mapped component. Lines without
// a head row are left out and counted (D-70); lines of a NIK without a pyr_employee row cannot be grouped and are counted too.
func loadA1Salary(ctx context.Context, tx *sql.Tx, company int16, year int, in *a1Input) error {
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(e.pe_id, 0), d.psd_nik, p.pp_division, r.pr_yymm, d.psd_type::text, d.psd_id,
  COALESCE(d.psd_tax, 0) = 2, COALESCE(d.psd_tax_paid_company, 'N') = 'Y', COALESCE(d.psd_amount, 0)::text, h.psh_nik IS NOT NULL
FROM `+a1Months+`
JOIN payroll.pyr_salary_detail d ON d.psd_run_id = r.pr_id
LEFT JOIN payroll.pyr_salary_head h ON h.psh_run_id = d.psd_run_id AND h.psh_nik = d.psd_nik
LEFT JOIN payroll.pyr_employee e ON e.pe_company_id = p.pp_company_id AND e.pe_division = p.pp_division AND e.pe_nik = d.psd_nik
WHERE p.pp_company_id = $1 AND p.pp_status = 'CLOSED' AND p.pp_yymm BETWEEN $2 AND $3
  AND (COALESCE(d.psd_tax, 0) = 2 OR (d.psd_type = 'Potongan' AND d.psd_id IN (1, 4, 8))
    OR EXISTS (SELECT 1 FROM payroll.pyr_a1_line_map m WHERE m.pam_company_id = $1 AND m.pam_year = $4
      AND m.pam_comp_type = d.psd_type AND m.pam_comp_id = d.psd_id))`, company, year*100+1, year*100+12, year)
	if err != nil {
		return fmt.Errorf("read A1 salary lines: %w", err)
	}
	defer closeRows(rows)
	orphans := map[string]struct{}{}
	for rows.Next() {
		var s a1Salary
		var nik, div, amt string
		var head bool
		if err := rows.Scan(&s.EmpID, &nik, &div, &s.YYMM, &s.Type, &s.ID, &s.Tax2, &s.TPC, &amt, &head); err != nil {
			return fmt.Errorf("scan A1 salary line: %w", err)
		}
		if !head || s.EmpID == 0 {
			orphans[strconv.Itoa(s.YYMM)+"|"+div+"|"+nik] = struct{}{} // D-70: counted only, never logged (PII)
			continue
		}
		if s.Amount, err = decimal.NewFromString(amt); err != nil {
			return fmt.Errorf("A1 salary amount: %w", err)
		}
		in.emp(s.EmpID, nik, div).month(s.YYMM)
		in.Salary = append(in.Salary, s)
	}
	in.NoHead = len(orphans)
	return rows.Err()
}

// loadA1ThrAdj reads the THR/Bonus lines of CLOSED events of the year (D-56, matched by pe_id like ytdSQL) and pyr_tax_adj of
// the CLOSED months.
func loadA1ThrAdj(ctx context.Context, tx *sql.Tx, company int16, year int, in *a1Input) error {
	rows, err := tx.QueryContext(ctx, `SELECT e.pe_id, e.pe_nik, e.pe_division, d.td_type, d.td_jenis, d.td_no, d.td_amount::text
FROM payroll.v_pyr_thr_detail d
JOIN payroll.pyr_employee e ON e.pe_id = d.ptd_employee_id AND e.pe_company_id = $1 AND d.td_division = e.pe_division
WHERE d.is_closed AND d.td_type IN ('Thr', 'Bonus') AND d.td_yymm BETWEEN $2 AND $3`, company, year*100+1, year*100+12)
	if err != nil {
		return fmt.Errorf("read A1 THR/Bonus: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var t a1Thr
		var nik, div, amt string
		if err := rows.Scan(&t.EmpID, &nik, &div, &t.Kind, &t.Type, &t.No, &amt); err != nil {
			return fmt.Errorf("scan A1 THR/Bonus: %w", err)
		}
		if t.Amount, err = decimal.NewFromString(amt); err != nil {
			return fmt.Errorf("A1 THR/Bonus amount: %w", err)
		}
		in.emp(t.EmpID, nik, div).HasData = true
		in.Thr = append(in.Thr, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	closeRows(rows)
	rows, err = tx.QueryContext(ctx, `SELECT e.pe_id, e.pe_nik, e.pe_division, a.pta_type, COALESCE(a.pta_amount, 0)::text
FROM payroll.pyr_tax_adj a
JOIN payroll.pyr_period p ON p.pp_company_id = a.pta_company_id AND p.pp_yymm = a.pta_yymm AND p.pp_division = a.pta_division
  AND p.pp_status = 'CLOSED'
JOIN payroll.pyr_employee e ON e.pe_company_id = a.pta_company_id AND e.pe_division = a.pta_division AND e.pe_nik = a.pta_nik
WHERE a.pta_company_id = $1 AND a.pta_yymm BETWEEN $2 AND $3`, company, year*100+1, year*100+12)
	if err != nil {
		return fmt.Errorf("read A1 tax adjustments: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var x a1Adj
		var nik, div, amt string
		if err := rows.Scan(&x.EmpID, &nik, &div, &x.Type, &amt); err != nil {
			return fmt.Errorf("scan A1 tax adjustment: %w", err)
		}
		if x.Amount, err = decimal.NewFromString(amt); err != nil {
			return fmt.Errorf("A1 tax adjustment amount: %w", err)
		}
		in.emp(x.EmpID, nik, div).HasData = true
		in.Adj = append(in.Adj, x)
	}
	return rows.Err()
}

// a1Depth guards the pe_prev_employee_id chain like the run loader.
const a1Depth = 20

// loadA1Members reads the subject links (fn_ytd_subject, in-scope rows only; a conflicting root keeps only itself and is marked
// in in.Conflict, D-134 (5)), the out-of-scope signal per placement with data
// (fn_ytd_ids_out_of_scope, counts only), and name, NPWP hash and decrypted NPWP/KTP of every member (in memory only).
func loadA1Members(ctx context.Context, tx *sql.Tx, company int16, year int, key string, in *a1Input) error {
	ids := make([]int64, 0, len(in.Emps))
	for id := range in.Emps {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	arr := int64Array(ids)
	memberIDs, err := loadA1Subjects(ctx, tx, company, arr, in)
	if err != nil {
		return err
	}
	if err := loadA1InConflict(ctx, tx, company, in); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT out_id FROM payroll.fn_ytd_ids_out_of_scope($1::smallint, $2::bigint[], $3, $4, $5)
WHERE out_placements > 0`, company, arr, year*100+1, year*100+12, a1Depth)
	if err != nil {
		return fmt.Errorf("read YTD out of scope: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan YTD out of scope: %w", err)
		}
		in.OutOfScope[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	closeRows(rows)
	all := make([]int64, 0, len(memberIDs)+len(ids))
	all = append(all, ids...)
	for id := range memberIDs {
		if in.Emps[id] == nil {
			all = append(all, id)
		}
	}
	return loadA1People(ctx, tx, company, key, all, in)
}

// loadA1Subjects reads the (root, member) links of fn_ytd_subject into in.Edges, marks the conflicting roots in in.Conflict
// (D-134 (5)) and returns the member ids.
func loadA1Subjects(ctx context.Context, tx *sql.Tx, company int16, arr string, in *a1Input) (map[int64]struct{}, error) {
	rows, err := tx.QueryContext(ctx, `SELECT root_id, m_id, c_members > 0 FROM payroll.fn_ytd_subject($1::smallint, $2::bigint[], $3, true)`,
		company, arr, a1Depth)
	if err != nil {
		return nil, fmt.Errorf("read YTD members: %w", err)
	}
	defer closeRows(rows)
	memberIDs := map[int64]struct{}{}
	for rows.Next() {
		var e [2]int64
		var conflict bool
		if err := rows.Scan(&e[0], &e[1], &conflict); err != nil {
			return nil, fmt.Errorf("scan YTD member: %w", err)
		}
		in.Edges = append(in.Edges, e)
		if conflict {
			if in.Conflict == nil {
				in.Conflict = map[int64]bool{}
			}
			in.Conflict[e[0]] = true
		}
		memberIDs[e[1]] = struct{}{}
	}
	return memberIDs, rows.Err()
}

// loadA1InConflict reads the in-scope members of the subjects fn_ytd_subject split (in.Conflict roots) into in.InConflict.
func loadA1InConflict(ctx context.Context, tx *sql.Tx, company int16, in *a1Input) error {
	if len(in.Conflict) == 0 {
		return nil
	}
	roots := make([]int64, 0, len(in.Conflict))
	for id := range in.Conflict {
		roots = append(roots, id)
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i] < roots[j] })
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT m_id FROM payroll.fn_ytd_members($1::smallint, $2::bigint[], $3, true)`,
		company, int64Array(roots), a1Depth)
	if err != nil {
		return fmt.Errorf("read conflicting subjects: %w", err)
	}
	defer closeRows(rows)
	in.InConflict = map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan conflicting subject: %w", err)
		}
		in.InConflict[id] = true
	}
	return rows.Err()
}

func loadA1People(ctx context.Context, tx *sql.Tx, company int16, key string, ids []int64, in *a1Input) error {
	if err := setPIIKey(ctx, tx, key); err != nil {
		return err
	}
	//nolint:gosec // G202: only the constant column expression run.NPWP16HashE is concatenated
	rows, err := tx.QueryContext(ctx, `WITH k AS (SELECT COALESCE(current_setting('app.pii_key', true), '') AS v)
SELECT e.pe_id, e.pe_nik, e.pe_division, COALESCE(e.pe_nama, ''), COALESCE(`+run.NPWP16HashE+`, ''::bytea),
  COALESCE(e.pe_ktp_hash, ''::bytea), e.pe_birth_date,
  CASE WHEN k.v = '' OR e.pe_npwp_enc IS NULL THEN '' ELSE payroll.pgp_sym_decrypt(e.pe_npwp_enc, k.v) END,
  CASE WHEN k.v = '' OR e.pe_ktp_enc IS NULL THEN '' ELSE payroll.pgp_sym_decrypt(e.pe_ktp_enc, k.v) END
FROM k, payroll.pyr_employee e
WHERE e.pe_company_id = $1 AND e.pe_id = ANY($2::bigint[])`, company, int64Array(ids))
	if err != nil {
		return redact("read A1 PII", err, key)
	}
	defer closeRows(rows)
	for rows.Next() {
		var id int64
		var nik, div, nama, npwp, ktp string
		var hash, ktpHash []byte
		var dob sql.NullTime
		if err := rows.Scan(&id, &nik, &div, &nama, &hash, &ktpHash, &dob, &npwp, &ktp); err != nil {
			return redact("scan A1 PII", err, key)
		}
		e := in.emp(id, nik, div)
		e.Nama, e.NPWP, e.KTP = nama, strings.TrimSpace(npwp), strings.TrimSpace(ktp)
		if dob.Valid {
			t := dob.Time
			e.DOB = &t
		}
		if len(hash) > 0 {
			e.NPWP16Hash = hex.EncodeToString(hash)
		}
		if len(ktpHash) > 0 {
			e.KTPHash = hex.EncodeToString(ktpHash)
		}
	}
	if err := rows.Err(); err != nil {
		return redact("read A1 PII", err, key)
	}
	return nil
}

// A1Annual loads the 1721-A1 data of company q.CompanyID for year q.YYMM/100 and lets build write it; the audit row
// (jenis=a1_annual, rows, rejected count, DRAFT/FINAL, masked or full NPWP; no NIK, no amount, no NPWP) is written in the
// same transaction.
func (s *Service) A1Annual(ctx context.Context, q Query, cfg A1Config, build func(A1Data) (rows int, err error)) error {
	return s.a1Tx(ctx, q, cfg, jenisA1, func(_ *sql.Tx, d A1Data) (int, map[string]any, error) {
		n, err := build(d)
		return n, nil, err
	})
}

// a1Tx loads the year in one snapshot transaction, lets build produce the output (rows + extra audit fields) and writes the
// audit row of kind jenis in the same transaction.
func (s *Service) a1Tx(ctx context.Context, q Query, cfg A1Config, jenis string,
	build func(tx *sql.Tx, d A1Data) (rows int, extra map[string]any, err error)) error {
	year := q.YYMM / 100
	q.YYMM = year*100 + 12
	return s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		d, err := loadA1(ctx, tx, q, year, cfg)
		if err != nil {
			return err
		}
		rows, extra, err := build(tx, d)
		if err != nil {
			return err
		}
		status, format := a1Final, "npwp_mask"
		if d.Draft {
			status = "DRAFT"
		}
		if d.Unmasked {
			format = "npwp_full"
		}
		audit := map[string]any{"status": status, keyFormat: format, keySkipped: len(d.Rejected), keySkippedNoHead: d.SkippedNoHead,
			keyOpenMonths: len(d.OpenMonths), keyWider: d.Wider(), keyIDConflict: d.Conflicts(), keySigned: d.Signed}
		for k, v := range extra {
			audit[k] = v
		}
		return s.writeAudit(ctx, tx, q, jenis, rows, audit)
	})
}

const (
	jenisA1 = "a1_annual"
	a1Final = "FINAL"
)
