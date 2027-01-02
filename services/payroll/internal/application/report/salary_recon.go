package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
)

// SALARY005 master reconciliation (11§2.3, D-87 (3)): the fixed-income components (pc_fix_income Y/A/H) of two
// periods of one division are compared per NIK and component on ROUND(basis_amount). A derived component
// (pc_base_component_sysid set) is merged into its base component; legacy variants without a mapping (e.g. 101 vs 01)
// stay separate rows and are listed in the Ringkasan sheet. No `substr(2,2)` string mapping (11§3).

// Recon statuses.
const (
	ReconChange   = "Change"
	ReconAdd      = "Add"
	ReconResigned = "Resigned"
)

// ErrReconBefore is returned when yymm_before is 0 or not before yymm.
var ErrReconBefore = errors.New("report: yymm_before wajib diisi dan lebih awal dari yymm")

// ReconSide is one period of the comparison: the NIKs of the run (head rows) and the summed basis of their
// fixed-income components (already merged into the base component); every line is ROUND'ed to rupiah before it is
// summed (legacy ROUND(PD_BASIS_AMOUNT) per row, D-87 (6c)).
type ReconSide struct {
	YYMM   int
	Status string // period status
	Emps   map[string]Emp
	Basis  map[string]map[string]decimal.Decimal // NIK → Comp.Key → Σ ROUND(basis_amount)
	Comps  map[string]Comp
	Merged int // lines folded into a base component (pc_base_component_sysid)
}

// ReconRow is one line of the Recon sheet; Before/After are ROUND(basis) half-up to rupiah (D-07).
type ReconRow struct {
	NIK, Nama, Dept string
	Comp            Comp
	Before, After   decimal.Decimal
	HasBefore       bool
	HasAfter        bool
	Status          string
}

// Diff is After − Before.
func (r ReconRow) Diff() decimal.Decimal { return r.After.Sub(r.Before) }

// ReconOnlyComp is a component that has lines in only one of the two periods: a candidate legacy variant without a
// base-component mapping (D-87 (3)), listed in the Ringkasan sheet.
type ReconOnlyComp struct {
	Comp Comp
	YYMM int
	NIK  int
}

// ReconData is the comparison result.
type ReconData struct {
	YYMMBefore, YYMM int
	Rows             []ReconRow
	OnlyOne          []ReconOnlyComp
	Merged           int
}

// roundRupiah is Oracle ROUND(x) (half away from zero, D-07) to whole rupiah.
func roundRupiah(d decimal.Decimal) decimal.Decimal { return d.Round(0) }

// CompareRecon builds the recon rows with the status rules of the legacy query (see compareNIK): a NIK missing from the
// new run resigns each of its components whose old value is not 0. Rows are ordered by NIK, then component
// serial/type/id.
func CompareRecon(before, after ReconSide) ReconData {
	d := ReconData{YYMMBefore: before.YYMM, YYMM: after.YYMM, Merged: before.Merged + after.Merged}
	niks := map[string]struct{}{}
	for n := range before.Basis {
		niks[n] = struct{}{}
	}
	for n := range after.Basis {
		niks[n] = struct{}{}
	}
	for nik := range niks {
		d.Rows = append(d.Rows, compareNIK(nik, before, after)...)
	}
	sort.Slice(d.Rows, func(i, j int) bool {
		a, b := d.Rows[i], d.Rows[j]
		if a.NIK != b.NIK {
			return a.NIK < b.NIK
		}
		return compLess(a.Comp, b.Comp)
	})
	d.OnlyOne = onlyOnePeriod(before, after)
	return d
}

func compareNIK(nik string, before, after ReconSide) []ReconRow {
	emp, inAfter := after.Emps[nik]
	if !inAfter {
		emp = before.Emps[nik]
	}
	keys := map[string]Comp{}
	for k := range before.Basis[nik] {
		keys[k] = before.Comps[k]
	}
	for k := range after.Basis[nik] {
		keys[k] = after.Comps[k]
	}
	out := make([]ReconRow, 0, len(keys))
	for k, c := range keys {
		ob, hasB := before.Basis[nik][k]
		na, hasA := after.Basis[nik][k]
		r := ReconRow{NIK: nik, Nama: emp.Nama, Dept: emp.Dept, Comp: c, HasBefore: hasB, HasAfter: hasA && inAfter,
			Before: roundRupiah(ob), After: roundRupiah(na)}
		if !inAfter {
			r.HasAfter, r.After = false, decimal.Zero
		}
		// Legacy CASE order (SALARY005.queries.sql, D-87 (6b)): both rows present and ROUND(basis) differs → Change
		// (a 0 on one side counts); else before empty/0 and after ≠ 0 → Add; before ≠ 0 and after empty/0 → Resigned;
		// anything else (equal, empty→0, 0→empty) is not shown.
		switch {
		case r.HasBefore && r.HasAfter && !r.Before.Equal(r.After):
			r.Status = ReconChange
		case r.Before.IsZero() && !r.After.IsZero():
			r.Status = ReconAdd
		case !r.Before.IsZero() && r.After.IsZero():
			r.Status = ReconResigned
		default:
			continue
		}
		out = append(out, r)
	}
	return out
}

func compLess(a, b Comp) bool {
	if a.Serial != b.Serial {
		return a.Serial < b.Serial
	}
	if a.Type != b.Type {
		return a.Type == "T"
	}
	return a.ID < b.ID
}

func onlyOnePeriod(before, after ReconSide) []ReconOnlyComp {
	count := func(s ReconSide, key string) int {
		n := 0
		for _, m := range s.Basis {
			if _, ok := m[key]; ok {
				n++
			}
		}
		return n
	}
	var out []ReconOnlyComp
	for k, c := range before.Comps {
		if _, ok := after.Comps[k]; !ok {
			out = append(out, ReconOnlyComp{Comp: c, YYMM: before.YYMM, NIK: count(before, k)})
		}
	}
	for k, c := range after.Comps {
		if _, ok := before.Comps[k]; !ok {
			out = append(out, ReconOnlyComp{Comp: c, YYMM: after.YYMM, NIK: count(after, k)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].YYMM != out[j].YYMM {
			return out[i].YYMM < out[j].YYMM
		}
		return compLess(out[i].Comp, out[j].Comp)
	})
	return out
}

// ReconCounts is the number of rows and distinct NIKs per status, plus Σ difference.
type ReconCounts struct {
	Rows, NIK int
	Diff      decimal.Decimal
}

// CountRecon totals the rows per status.
func CountRecon(rows []ReconRow) map[string]ReconCounts {
	out := map[string]ReconCounts{}
	seen := map[string]map[string]bool{}
	for _, r := range rows {
		c := out[r.Status]
		c.Rows++
		c.Diff = c.Diff.Add(r.Diff())
		if seen[r.Status] == nil {
			seen[r.Status] = map[string]bool{}
		}
		if !seen[r.Status][r.NIK] {
			seen[r.Status][r.NIK] = true
			c.NIK++
		}
		out[r.Status] = c
	}
	return out
}

// loadReconSide reads the fixed-income lines of a run. The component is resolved by psd_component_sysid, else by
// pc_code (type + 3-digit id, as loader_tax); pc_fix_income falls back to pcm_fix_income for a line without a
// pyr_component row. A base component whose pc_code has no digits keeps the line on its own component.
func loadReconSide(ctx context.Context, tx *sql.Tx, q Query, d RunData) (ReconSide, error) {
	s := ReconSide{YYMM: q.YYMM, Status: d.Status, Emps: make(map[string]Emp, len(d.Emps)),
		Basis: map[string]map[string]decimal.Decimal{}, Comps: map[string]Comp{}}
	for _, e := range d.Emps {
		s.Emps[e.NIK] = e
	}
	rows, err := tx.QueryContext(ctx, `WITH l AS (
  SELECT d.psd_nik nik, d.psd_type, d.psd_id, COALESCE(d.psd_basis_amount, 0) basis,
    COALESCE(c.pc_fix_income, cc.pc_fix_income, m.pcm_fix_income) fix,
    COALESCE(c.pc_base_component_sysid, cc.pc_base_component_sysid) base_sysid,
    COALESCE(m.pcm_name, c.pc_name, cc.pc_name, d.psd_description, '') name, COALESCE(m.pcm_serial, c.pc_serial, cc.pc_serial, $3) serial
  FROM payroll.pyr_salary_detail d
  LEFT JOIN payroll.pyr_component c ON c.pc_sysid = d.psd_component_sysid
  LEFT JOIN payroll.pyr_component cc ON d.psd_component_sysid IS NULL AND cc.pc_company_id = $2
   AND cc.pc_code = CASE d.psd_type WHEN 'Tunjangan' THEN 'T' ELSE 'P' END || lpad(d.psd_id::text, 3, '0')
  LEFT JOIN payroll.pyr_component_master m ON m.pcm_type = d.psd_type AND m.pcm_id = d.psd_id
  WHERE d.psd_run_id = $1
)
SELECT l.nik, COALESCE(b.pc_type, l.psd_type)::text,
  COALESCE(NULLIF(regexp_replace(b.pc_code, '\D', '', 'g'), '')::int, l.psd_id),
  CASE WHEN NULLIF(regexp_replace(b.pc_code, '\D', '', 'g'), '') IS NULL THEN l.name ELSE b.pc_name END,
  CASE WHEN NULLIF(regexp_replace(b.pc_code, '\D', '', 'g'), '') IS NULL THEN l.serial ELSE COALESCE(b.pc_serial, $3) END,
  NULLIF(regexp_replace(b.pc_code, '\D', '', 'g'), '') IS NOT NULL, l.basis::text
FROM l LEFT JOIN payroll.pyr_component b ON b.pc_sysid = l.base_sysid
WHERE l.fix IN ('Y','A','H')`, d.RunID, q.CompanyID, unknownSerial)
	if err != nil {
		return s, fmt.Errorf("read recon lines: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik, typ, basis string
		var c Comp
		var merged bool
		if err := rows.Scan(&nik, &typ, &c.ID, &c.Name, &c.Serial, &merged, &basis); err != nil {
			return s, fmt.Errorf("scan recon line: %w", err)
		}
		if err := s.add(nik, typ, c, merged, basis); err != nil {
			return s, err
		}
	}
	return s, rows.Err()
}

func (s *ReconSide) add(nik, typ string, c Comp, merged bool, basis string) error {
	c.Type = "T"
	if typ == typePotongan || typ == "P" {
		c.Type = "P"
	}
	v, err := decimal.NewFromString(basis)
	if err != nil {
		return fmt.Errorf("recon basis %s: %w", c.Key(), err)
	}
	if _, ok := s.Emps[nik]; !ok {
		return nil // detail without head (D-70): left out, as in the other reports
	}
	if merged {
		s.Merged++
	}
	if _, ok := s.Comps[c.Key()]; !ok || merged {
		s.Comps[c.Key()] = c
	}
	if s.Basis[nik] == nil {
		s.Basis[nik] = map[string]decimal.Decimal{}
	}
	s.Basis[nik][c.Key()] = s.Basis[nik][c.Key()].Add(roundRupiah(v)) // per line, before the merge sum (D-87 (6c))
	return nil
}

// ExportSalaryRecon loads the ACTIVE runs of yymm_before and yymm (report.Load with AllowLegacy, so either side may be
// the LEGACY run of the initial load, D-87 (6a); same division, both must exist), compares them, and lets build write
// the result; the audit row (jenis=salary_recon, counts and the run kind of each side only) is written in the same
// transaction. An empty comparison is a valid (headers-only) workbook.
func (s *Service) ExportSalaryRecon(ctx context.Context, q Query, yymmBefore int, build func(ReconData) (rows int, err error)) error {
	if yymmBefore <= 0 || yymmBefore >= q.YYMM {
		return ErrReconBefore
	}
	q.AllowLegacy = true
	return s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		qb := q
		qb.YYMM = yymmBefore
		db, err := Load(ctx, tx, qb)
		if err != nil {
			return err
		}
		da, err := Load(ctx, tx, q)
		if err != nil {
			return err
		}
		before, err := loadReconSide(ctx, tx, qb, db)
		if err != nil {
			return err
		}
		after, err := loadReconSide(ctx, tx, q, da)
		if err != nil {
			return err
		}
		rd := CompareRecon(before, after)
		rows, err := build(rd)
		if err != nil {
			return err
		}
		cnt := CountRecon(rd.Rows)
		return s.writeAudit(ctx, tx, q, "salary_recon", rows, map[string]any{"yymm_before": yymmBefore,
			"recon_change": cnt[ReconChange].Rows, "recon_add": cnt[ReconAdd].Rows, "recon_resigned": cnt[ReconResigned].Rows,
			"komponen_satu_periode": len(rd.OnlyOne), "digabung_base": rd.Merged,
			keyPeriodStatus: da.Status, "period_status_before": db.Status,
			"run_kind_before": db.Kind, "run_kind_after": da.Kind})
	})
}
