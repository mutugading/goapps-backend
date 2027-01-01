package run

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
)

// T016c: the tax inputs of a run, read from the DETAIL of ACTIVE runs (ENGINE and LEGACY alike).
// T024c (D-56): December YTD also sums the THR/Bonus of CLOSED events (v_pyr_thr_detail). Input.Thr
// stays empty until B-THR (D-28c): the THR/Bonus of the run month itself only reaches P5 (ThrBonus).

// ErrYTDOutOfScope rejects a v2 run whose YTD would miss placements in divisions outside the scope.
var ErrYTDOutOfScope = errors.New("run: YTD_PLACEMENT_OUT_OF_SCOPE: YTD placement in a division outside app.scopes")

const (
	// CodeThrNotLoaded warns that the December run month has its own THR/Bonus event, which P1 does not
	// see (Input.Thr stays empty until B-THR, D-28c/D-56).
	CodeThrNotLoaded = "THR_NOT_LOADED"
	// CodeYTDOutOfScope flags a placement of the tax subject in a division outside app.scopes whose
	// YTD is not summed (v1 warning, v2 error; T016e).
	CodeYTDOutOfScope = "YTD_PLACEMENT_OUT_OF_SCOPE"
	// CodeYTDNoNPWP warns that the YTD of an employee without NPWP follows pe_prev_employee_id (13§3.3).
	CodeYTDNoNPWP = "YTD_NO_NPWP" //nolint:gosec // issue code, not a credential
	// CodeYTDIDConflict warns that the tax subject of an employee holds two different 16-digit NPWPs or two different KTPs
	// (D-134 (5)): the subject is split, every placement keeps its own YTD, and the 1721-A1 marks it CEK TAX. It replaced
	// the run failure ErrYTDNPWPConflict (T248a).
	CodeYTDIDConflict = "YTD_ID_CONFLICT"

	ytdChainDepth = 20 // guard against a cyclic pe_prev_employee_id chain
)

// taxInput is the per-employee tax part of engine.Input.
type taxInput struct {
	ytd        engine.YTDTax
	ytdCompany engine.YTDCompanyTax
	taxAdj     engine.TaxAdj
	basis      *decimal.Decimal
	prevBasis  *decimal.Decimal
	locked     *decimal.Decimal
	lockedYYMM int
}

// loadTax reads the YTD and TaxAdj (December, and outside December the annual NIKs: tax v2 leavers,
// D-80 (4a)) and the P0 basis of the rule version.
func loadTax(ctx context.Context, tx *sql.Tx, q Query, legacy bool, basisPeriod int, annual []string) (map[string]*taxInput, []Issue, error) {
	out := map[string]*taxInput{}
	get := func(nik string) *taxInput {
		if out[nik] == nil {
			out[nik] = &taxInput{}
		}
		return out[nik]
	}
	var issues []Issue
	var err error
	switch {
	case q.YYMM%100 == 12:
		issues, err = loadDecember(ctx, tx, q, !legacy, get)
	case len(annual) > 0:
		issues, err = loadLeavers(ctx, tx, q, annual, get)
	}
	if err != nil {
		return nil, nil, err
	}
	switch {
	case !legacy:
		err = loadSubsidyLock(ctx, tx, q, get)
	case basisPeriod > 0:
		err = loadSubsidyBasisV1(ctx, tx, q, basisPeriod, get)
	}
	if err != nil {
		return nil, nil, err
	}
	return out, issues, nil
}

// loadLeavers reads the annual inputs of the tax v2 leavers outside December (D-80 (4a)): YTD, scope, TaxAdj. A YTD
// placement outside the scope fails the load (no legacy parity to keep; the true-up would miss that gross and PPh
// paid, D-81 (4)). A THR/Bonus event of the run month is not loaded into P1 (D-28c), so each leaver gets THR_NOT_LOADED.
func loadLeavers(ctx context.Context, tx *sql.Tx, q Query, niks []string, get func(string) *taxInput) ([]Issue, error) {
	q.NIKs = niks
	issues, err := loadYTD(ctx, tx, q, get)
	if err != nil {
		return nil, err
	}
	scopeIssues, err := ytdOutOfScope(ctx, tx, q, true)
	if err != nil {
		return nil, err
	}
	thr, err := thrEventsOfMonth(ctx, tx, q)
	if err != nil {
		return nil, err
	}
	issues = append(issues, scopeIssues...)
	if thr != "" {
		for _, n := range niks {
			issues = append(issues, Issue{NIK: n, Code: CodeThrNotLoaded, Message: "masa pajak terakhir (resign): event " + thr +
				" di bulan ini belum masuk PPh P1 tahunan (Input.Thr menunggu B-THR); periksa THR/Bonus slip terakhir"})
		}
	}
	if err := loadTaxAdj(ctx, tx, q, get); err != nil {
		return nil, err
	}
	return issues, nil
}

// loadDecember reads the December annual inputs: YTD (with THR/Bonus, D-56), scope and THR warnings, TaxAdj.
func loadDecember(ctx context.Context, tx *sql.Tx, q Query, strict bool, get func(string) *taxInput) ([]Issue, error) {
	issues, err := loadYTD(ctx, tx, q, get)
	if err != nil {
		return nil, err
	}
	scopeIssues, err := ytdOutOfScope(ctx, tx, q, strict)
	if err != nil {
		return nil, err
	}
	thrIssues, err := thrInRunMonth(ctx, tx, q)
	if err != nil {
		return nil, err
	}
	issues = append(append(issues, scopeIssues...), thrIssues...)
	if err := loadTaxAdj(ctx, tx, q, get); err != nil {
		return nil, err
	}
	return issues, nil
}

// apply copies the tax part into in.
func (t *taxInput) apply(in *engine.Input) {
	if t == nil {
		return
	}
	in.YTD, in.YTDCompany, in.TaxAdj = t.ytd, t.ytdCompany, t.taxAdj
	in.Subsidy.Basis, in.Subsidy.PrevBasis = t.basis, t.prevBasis
	in.Subsidy.Locked, in.Subsidy.LockedYYMM = t.locked, t.lockedYYMM
}

// NPWP16HashE is pe_npwp_hash of the pyr_employee alias e when it is a 16-digit NPWP (D-134 (1)), else NULL. A NULL
// pe_npwp_kind next to a hash (not backfilled yet, sync backfill-npwp-kind) counts as 16 digits: the strict side of
// the identity conflict. Used by the run warnings (taxIDSQL) and the 1721-A1 recheck on the union; the conflict that splits a
// subject (D-134 (5)) is decided in payroll.fn_ytd_conflicts (migration 20270101054013) with the same expression: keep them equal.
const NPWP16HashE = "CASE WHEN COALESCE(e.pe_npwp_kind, 16) = 16 THEN e.pe_npwp_hash END" //nolint:gosec // column names, not a credential

// ytdSQL aggregates January up to the previous period per target NIK over every placement of the same tax subject in the
// company (13§3.3, D-N4, D-134 (1)). The members come from payroll.fn_ytd_members (migration 20270101044646), the one source
// of the subject shared with fn_ytd_out_of_scope, the 1721-A1 report and the PPh annual report: the pe_prev_employee_id chain
// of the target closed transitively over every placement that shares any identity hash (NPWP 16 or 15 digits, KTP; a 16-digit
// NPWP equal to a KTP hashes the same) or is the pe_prev_employee_id of a member. They are read through payroll.fn_ytd_subject
// (migration 20270101054013, D-134 (5)), the one place that decides the conflict for run, fn_ytd_out_of_scope, A1 and the PPh
// annual report: two different 16-digit NPWP hashes (same rule as NPWP16HashE) or two different KTP hashes over the whole
// subject, whatever the caller scope; two different 15-digit NPWPs alone never conflict. A conflicting subject is split: the
// target keeps only itself (c_members > 0, YTD_ID_CONFLICT warning), like a placement without a partner.
// In-scope placements only: every employee join filters fn_in_scope (same rows as RLS for payroll_app; for payroll_ro,
// which reads across divisions since T033g2, the app.scopes set by cmd/recon), so a placement in a division outside the
// scope is not summed (legacy sums per NIK + division too).
// Compositions (D-29 P1, D-31 P5, D-56 THR/Bonus of CLOSED events, matched by pe_id, not component sysid):
//
//	YTD.Gross    = Σ tax=2 tax_paid_company=N id<>75 − Σ P4, P8 + Σ THR/Bonus Tunjangan ≠ 0 (Jan..prev)
//	YTD.Deduct   = Σ P14, P18, P22, P23
//	YTD.TaxPaid  = Σ P1 + Σ addition P7 + Σ THR Potongan no 1 + Bonus Potongan no 1, 3 (Jan..prev)
//	YTD.Months   = distinct months with a salary run (Jan..prev); caps the tax v2 job cost (D-80 (4b))
//	YTDCompany   = Gross Σ tax=2 · CompanyPaid Σ tax=2 tax_paid_company=Y · Deduct Σ P4, P14, P18 · P5Paid Σ P5
//	               · ThrBonus Σ THR/Bonus Tunjangan Jan..run month (December included)
//
// td_tax is not filtered on the THR/Bonus lines: the legacy PL/SQL December branch does not either (D-56).
const ytdSQL = `WITH tgt AS (
  SELECT pe_nik nik, pe_id id, pe_npwp_hash IS NULL no_npwp FROM payroll.pyr_employee
  WHERE pe_company_id = $1 AND pe_division = $2 AND pe_sts_payroll = 2 AND ($5::text[] = '{}' OR pe_nik = ANY($5::text[]))
    AND payroll.fn_in_scope(pe_company_id, pe_division)
), mem AS (
  SELECT t.nik, e.pe_id m_id, e.pe_nik m_nik, e.pe_division m_div, k.in_chain, k.c_members, k.c_npwp16, k.c_ktp, k.c_kind_null
  FROM tgt t
  JOIN payroll.fn_ytd_subject($1::smallint, ARRAY(SELECT id FROM tgt), $6::int, true) k ON k.root_id = t.id
  JOIN payroll.pyr_employee e ON e.pe_id = k.m_id
), det AS (
  SELECT m.nik, r.pr_yymm yymm, d.psd_type::text typ, d.psd_id id, COALESCE(d.psd_tax, 0) = 2 tax,
         COALESCE(d.psd_tax_paid_company, 'N') = 'Y' tpc, d.psd_amount amt
  FROM mem m
  JOIN payroll.pyr_run r ON r.pr_company_id = $1 AND r.pr_division = m.m_div AND r.pr_status = 'ACTIVE'
   AND r.pr_parent_run_id IS NULL AND r.pr_yymm BETWEEN $3 AND $4
  JOIN payroll.pyr_salary_detail d ON d.psd_run_id = r.pr_id AND d.psd_nik = m.m_nik
), agg AS (
  SELECT nik,
    COALESCE(SUM(amt) FILTER (WHERE tax AND NOT tpc AND id <> 75), 0)
      - COALESCE(SUM(amt) FILTER (WHERE typ = 'Potongan' AND id IN (4, 8)), 0) gross,
    COALESCE(SUM(amt) FILTER (WHERE typ = 'Potongan' AND id IN (14, 18, 22, 23)), 0) deduct,
    COALESCE(SUM(amt) FILTER (WHERE typ = 'Potongan' AND id = 1), 0) p1,
    COALESCE(SUM(amt) FILTER (WHERE tax), 0) c_gross,
    COALESCE(SUM(amt) FILTER (WHERE tax AND tpc), 0) c_paid,
    COALESCE(SUM(amt) FILTER (WHERE typ = 'Potongan' AND id IN (4, 14, 18)), 0) c_deduct,
    COALESCE(SUM(amt) FILTER (WHERE typ = 'Potongan' AND id = 5), 0) p5,
    COUNT(DISTINCT yymm) months
  FROM det GROUP BY nik
), p7 AS (
  SELECT m.nik, SUM(a.pa_amount) amt
  FROM mem m JOIN payroll.pyr_addition a ON a.pa_company_id = $1 AND a.pa_division = m.m_div AND a.pa_nik = m.m_nik
   AND a.pa_type = 'Potongan' AND a.pa_id = 7 AND a.pa_yymm BETWEEN $3 AND $4
  GROUP BY m.nik
), thr AS (
  SELECT m.nik,
    COALESCE(SUM(d.td_amount) FILTER (WHERE d.td_jenis = 'Tunjangan' AND d.td_yymm <= $4 AND d.td_amount <> 0), 0) gross,
    COALESCE(SUM(d.td_amount) FILTER (WHERE d.td_jenis = 'Potongan' AND d.td_yymm <= $4
      AND (d.td_no = 1 OR (d.td_type = 'Bonus' AND d.td_no = 3))), 0) paid,
    COALESCE(SUM(d.td_amount) FILTER (WHERE d.td_jenis = 'Tunjangan'), 0) year_gross
  FROM mem m JOIN payroll.v_pyr_thr_detail d ON d.ptd_employee_id = m.m_id AND d.td_division = m.m_div
   AND d.is_closed AND d.td_type IN ('Thr', 'Bonus') AND d.td_yymm BETWEEN $3 AND $7
  GROUP BY m.nik
)
SELECT t.nik, t.no_npwp,
  COALESCE(c.members, 0), COALESCE(c.npwp16, 0), COALESCE(c.ktp, 0), COALESCE(c.kind_null, 0),
  (SELECT count(*) FROM mem m WHERE m.nik = t.nik AND m.in_chain) > 1,
  (SELECT count(*) FROM mem m WHERE m.nik = t.nik AND NOT m.in_chain) > 0,
  (COALESCE(a.gross, 0) + COALESCE(thr.gross, 0))::text, COALESCE(a.deduct, 0)::text,
  (COALESCE(a.p1, 0) + COALESCE(p7.amt, 0) + COALESCE(thr.paid, 0))::text,
  COALESCE(a.c_gross, 0)::text, COALESCE(a.c_paid, 0)::text, COALESCE(a.c_deduct, 0)::text, COALESCE(a.p5, 0)::text,
  COALESCE(thr.year_gross, 0)::text, COALESCE(a.months, 0)
FROM tgt t LEFT JOIN agg a ON a.nik = t.nik LEFT JOIN p7 ON p7.nik = t.nik LEFT JOIN thr ON thr.nik = t.nik
LEFT JOIN LATERAL (SELECT max(m.c_members) members, max(m.c_npwp16) npwp16, max(m.c_ktp) ktp, max(m.c_kind_null) kind_null
  FROM mem m WHERE m.nik = t.nik) c ON true
ORDER BY t.nik`

// loadYTD fills YTD and YTDCompany (1 query). A conflicting tax subject is split by fn_ytd_subject (D-134 (5)): the NIK gets
// its own YTD and a YTD_ID_CONFLICT warning, the run goes on.
func loadYTD(ctx context.Context, tx *sql.Tx, q Query, get func(string) *taxInput) ([]Issue, error) {
	year := q.YYMM / 100 * 100
	rows, err := tx.QueryContext(ctx, ytdSQL, q.CompanyID, q.Division, year+1, q.YYMM-1, nikArray(q.NIKs), ytdChainDepth, q.YYMM)
	if err != nil {
		return nil, fmt.Errorf("load YTD: %w", err)
	}
	defer closeRows(rows)
	var issues []Issue
	for rows.Next() {
		var nik string
		var noNPWP, byChain, byKey bool
		var c IDConflict
		var v [8]string
		var months int
		if err := rows.Scan(&nik, &noNPWP, &c.Members, &c.NPWP16, &c.KTP, &c.KindNull, &byChain, &byKey,
			&v[0], &v[1], &v[2], &v[3], &v[4], &v[5], &v[6], &v[7], &months); err != nil {
			return nil, fmt.Errorf("scan YTD: %w", err)
		}
		d, err := decimals(v[:])
		if err != nil {
			return nil, fmt.Errorf("YTD %s: %w", nik, err)
		}
		t := get(nik)
		t.ytd = engine.YTDTax{Gross: d[0], Deduct: d[1], TaxPaid: d[2], Months: months}
		t.ytdCompany = engine.YTDCompanyTax{Gross: d[3], CompanyPaid: d[4], Deduct: d[5], ThrBonus: d[7], P5Paid: d[6]}
		if c.Members > 0 {
			issues = append(issues, Issue{NIK: nik, Code: CodeYTDIDConflict, Message: c.Message(q.CompanyID)})
		}
		if noNPWP {
			issues = append(issues, Issue{NIK: nik, Code: CodeYTDNoNPWP, Message: noNPWPMessage(byChain, byKey)})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return issues, nil
}

// noNPWPMessage names the merge path of a YTD without NPWP: KTP/NPWP key, pe_prev_employee_id chain, or none.
func noNPWPMessage(byChain, byKey bool) string {
	var via []string
	if byKey {
		via = append(via, "KTP/NPWP sama")
	}
	if byChain {
		via = append(via, "rantai pe_prev_employee_id")
	}
	if len(via) == 0 {
		return "NPWP kosong; YTD tidak tergabung dengan penempatan lain, lengkapi NPWP"
	}
	return "NPWP kosong; YTD digabung lewat " + strings.Join(via, " dan ") + ", lengkapi NPWP"
}

// thrInRunMonth warns once when the division has a THR/Bonus event in the run month itself: P1 does
// not see it (Input.Thr stays empty, D-28c), while P5 does once the event is CLOSED (ThrBonus, D-31).
func thrInRunMonth(ctx context.Context, tx *sql.Tx, q Query) ([]Issue, error) {
	kinds, err := thrEventsOfMonth(ctx, tx, q)
	if err != nil || kinds == "" {
		return nil, err
	}
	return []Issue{{Code: CodeThrNotLoaded, Message: "event " + kinds +
		" di bulan run belum masuk PPh P1 Desember (Input.Thr menunggu B-THR); P5 memuatnya hanya bila event CLOSED"}}, nil
}

// thrEventsOfMonth lists the GIVEN, not cancelled THR/Bonus events of the division in the run month ("" = none).
func thrEventsOfMonth(ctx context.Context, tx *sql.Tx, q Query) (string, error) {
	var kinds sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT string_agg(pte_kind || ' ' || pte_status, ', ' ORDER BY pte_kind)
FROM payroll.pyr_thr_event WHERE pte_company_id = $1 AND pte_division = $2 AND pte_yymm = $3
 AND pte_decision = 'GIVEN' AND pte_status <> 'CANCELLED'`, q.CompanyID, q.Division, q.YYMM).Scan(&kinds)
	if err != nil {
		return "", fmt.Errorf("load THR events of the run month: %w", err)
	}
	return kinds.String, nil
}

// ytdOutOfScope detects placements outside app.scopes through the SECURITY DEFINER function
// fn_ytd_out_of_scope (counts only, no amounts). Legacy tax warns per NIK; strict (rule v2 or tax v2, D-81) fails the load (T016e).
func ytdOutOfScope(ctx context.Context, tx *sql.Tx, q Query, strict bool) ([]Issue, error) {
	year := q.YYMM / 100 * 100
	rows, err := tx.QueryContext(ctx,
		`SELECT out_nik, out_placements FROM payroll.fn_ytd_out_of_scope($1, $2, $3, $4, $5::text[], $6) ORDER BY 1`,
		q.CompanyID, q.Division, year+1, q.YYMM-1, nikArray(q.NIKs), ytdChainDepth)
	if err != nil {
		return nil, fmt.Errorf("load YTD out of scope: %w", err)
	}
	defer closeRows(rows)
	var issues []Issue
	var niks []string
	for rows.Next() {
		var nik string
		var n int
		if err := rows.Scan(&nik, &n); err != nil {
			return nil, fmt.Errorf("scan YTD out of scope: %w", err)
		}
		niks = append(niks, nik)
		issues = append(issues, Issue{NIK: nik, Code: CodeYTDOutOfScope,
			Message: fmt.Sprintf("%d penempatan di divisi di luar scope tidak masuk YTD; tambahkan scope divisi itu", n)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if strict && len(niks) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrYTDOutOfScope, strings.Join(niks, ", "))
	}
	return issues, nil
}

// loadTaxAdj reads pyr_tax_adj of the period (1 query): Tunjangan → Earn, Potongan → Deduct.
func loadTaxAdj(ctx context.Context, tx *sql.Tx, q Query, get func(string) *taxInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT pta_nik,
  COALESCE(SUM(pta_amount) FILTER (WHERE pta_type = 'Tunjangan'), 0)::text,
  COALESCE(SUM(pta_amount) FILTER (WHERE pta_type = 'Potongan'), 0)::text
FROM payroll.pyr_tax_adj
WHERE pta_company_id = $1 AND pta_division = $2 AND pta_yymm = $3 AND ($4::text[] = '{}' OR pta_nik = ANY($4::text[]))
GROUP BY pta_nik`, q.CompanyID, q.Division, q.YYMM, nikArray(q.NIKs))
	if err != nil {
		return fmt.Errorf("load tax adj: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik string
		var v [2]string
		if err := rows.Scan(&nik, &v[0], &v[1]); err != nil {
			return fmt.Errorf("scan tax adj: %w", err)
		}
		d, err := decimals(v[:])
		if err != nil {
			return fmt.Errorf("tax adj %s: %w", nik, err)
		}
		get(nik).taxAdj = engine.TaxAdj{Earn: d[0], Deduct: d[1]}
	}
	return rows.Err()
}

// loadSubsidyBasisV1 reads the legacy P0 basis (D-30, 1 query): Σ DETAIL Tunjangan with
// tax_subsidy = Y of the basis period (Basis) and of the latest period after it and before the run
// that has any DETAIL of the NIK (PrevBasis). The run period itself is never read: a re-run of the
// basis period falls back to its current lines. No row = nil; the engine treats nil and 0 alike.
func loadSubsidyBasisV1(ctx context.Context, tx *sql.Tx, q Query, basisPeriod int, get func(string) *taxInput) error {
	rows, err := tx.QueryContext(ctx, `WITH det AS (
  SELECT d.psd_nik nik, r.pr_yymm yymm, d.psd_amount amt,
    d.psd_type = 'Tunjangan' AND COALESCE(c.pc_subsidy_eligible, cc.pc_subsidy_eligible, false) sub
  FROM payroll.pyr_run r
  JOIN payroll.pyr_salary_detail d ON d.psd_run_id = r.pr_id
  LEFT JOIN payroll.pyr_component c ON c.pc_sysid = d.psd_component_sysid
  LEFT JOIN payroll.pyr_component cc ON d.psd_component_sysid IS NULL AND cc.pc_company_id = $1
   AND cc.pc_code = CASE d.psd_type WHEN 'Tunjangan' THEN 'T' ELSE 'P' END || lpad(d.psd_id::text, 3, '0')
  WHERE r.pr_company_id = $1 AND r.pr_division = $2 AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL
    AND r.pr_yymm >= $3 AND r.pr_yymm < $4 AND ($5::text[] = '{}' OR d.psd_nik = ANY($5::text[]))
), prev AS (
  SELECT nik, MAX(yymm) yymm FROM det WHERE yymm > $3 GROUP BY nik
)
SELECT d.nik, (SUM(d.amt) FILTER (WHERE d.yymm = $3 AND d.sub))::text, (SUM(d.amt) FILTER (WHERE d.yymm = p.yymm AND d.sub))::text
FROM det d LEFT JOIN prev p ON p.nik = d.nik
GROUP BY d.nik`, q.CompanyID, q.Division, basisPeriod, q.YYMM, nikArray(q.NIKs))
	if err != nil {
		return fmt.Errorf("load subsidy basis: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik string
		var basis, prev sql.NullString
		if err := rows.Scan(&nik, &basis, &prev); err != nil {
			return fmt.Errorf("scan subsidy basis: %w", err)
		}
		t := get(nik)
		if t.basis, err = decimalPtr(basis); err != nil {
			return fmt.Errorf("subsidy basis %s: %w", nik, err)
		}
		if t.prevBasis, err = decimalPtr(prev); err != nil {
			return fmt.Errorf("subsidy prev basis %s: %w", nik, err)
		}
	}
	return rows.Err()
}

// loadSubsidyLock reads the rule v2 lock (D-30, 1 query): the earliest P0 line of the tax year,
// before the run period, whose basis source is LOCK_NOW (the runner keeps it in psd_meta, T017).
// LEGACY runs carry no meta, so a mid-year cut-over has no lock yet (D-38).
func loadSubsidyLock(ctx context.Context, tx *sql.Tx, q Query, get func(string) *taxInput) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (d.psd_nik) d.psd_nik, r.pr_yymm, d.psd_meta->>$6
FROM payroll.pyr_run r JOIN payroll.pyr_salary_detail d ON d.psd_run_id = r.pr_id
WHERE r.pr_company_id = $1 AND r.pr_division = $2 AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL
  AND r.pr_yymm BETWEEN $3 AND $4 AND d.psd_type = 'Potongan' AND d.psd_id = 0
  AND d.psd_meta->>$7 = $8 AND ($5::text[] = '{}' OR d.psd_nik = ANY($5::text[]))
ORDER BY d.psd_nik, r.pr_yymm`, q.CompanyID, q.Division, q.YYMM/100*100+1, q.YYMM-1, nikArray(q.NIKs),
		engine.MetaSubsidyBasis, engine.MetaSubsidySource, engine.SubsidySrcLockNow)
	if err != nil {
		return fmt.Errorf("load subsidy lock: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik string
		var yymm int
		var basis sql.NullString
		if err := rows.Scan(&nik, &yymm, &basis); err != nil {
			return fmt.Errorf("scan subsidy lock: %w", err)
		}
		v, err := decimalPtr(basis)
		if err != nil {
			return fmt.Errorf("subsidy lock %s: %w", nik, err)
		}
		if v != nil {
			t := get(nik)
			t.locked, t.lockedYYMM = v, yymm
		}
	}
	return rows.Err()
}

func decimals(ss []string) ([]decimal.Decimal, error) {
	out := make([]decimal.Decimal, len(ss))
	for i, s := range ss {
		d, err := decimal.NewFromString(s)
		if err != nil {
			return nil, err
		}
		out[i] = d
	}
	return out, nil
}

func decimalPtr(s sql.NullString) (*decimal.Decimal, error) {
	if !s.Valid {
		return nil, nil //nolint:nilnil // NULL sum = no DETAIL row
	}
	d, err := decimal.NewFromString(s.String)
	if err != nil {
		return nil, err
	}
	return &d, nil
}
