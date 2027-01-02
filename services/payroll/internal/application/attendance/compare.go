package attendance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/recon"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/attcol"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
)

// CompareAttendance (05§9, D-103 (5), T150): staging pyr_stg_att_rekap_hm vs the active payroll master (pe_sts_payroll = 2)
// vs the newest SYNC snapshot of (company, yymm, division). Read only (run.SnapshotTx); one audit row with counts only.
//
// The categories are independent checks, not a partition: a NIK of the staging whose master row sits in another division is
// both NEW_IN_HRIS (no active master row in this division) and DIVISION_MISMATCH, so the MISSING_IN_HRIS count that guards a
// commit (05§9) never hides behind another category. Other divisions are only seen inside the caller's scope (RLS on
// staging and master): a mismatch with a division outside the scope is not reported, so its existence does not leak.
// NIK_CHANGED is deferred (staging has no hris_sys_id yet, 05§2).

// Compare categories in the order of the proto enum (AttCompareCategory 1..5).
const (
	CatNewInHRIS        = "NEW_IN_HRIS"
	CatMissingInHRIS    = "MISSING_IN_HRIS"
	CatChanged          = "CHANGED"
	CatDivisionMismatch = "DIVISION_MISMATCH"
	CatDerivedDiff      = "DERIVED_DIFF"

	// MaxCompareItems is the item cap per category; Count keeps the full number.
	MaxCompareItems = 2000

	auditCompare = "ATT_COMPARE_VIEW"
)

// CompareCategories lists the categories in enum order; the result always has one group per entry.
var CompareCategories = []string{CatNewInHRIS, CatMissingInHRIS, CatChanged, CatDivisionMismatch, CatDerivedDiff}

// CompareQuery selects the period: all three fields are required.
type CompareQuery struct {
	CompanyID int16
	YYMM      int
	Division  string
}

// ColumnDiff is one differing column: Old = snapshot / view (MPAR_*), New = staging / payroll-derived. "" = absent or NULL.
type ColumnDiff struct {
	Column string
	Old    string
	New    string
}

// CompareItem is one NIK in a category.
type CompareItem struct {
	NIK           string
	Nama          string
	Diffs         []ColumnDiff // CHANGED, DERIVED_DIFF
	OtherDivision string       // DIVISION_MISMATCH: the other division(s), comma separated
}

// CompareGroup is one category: Count is the full number, Items at most MaxCompareItems (Truncated when cut).
type CompareGroup struct {
	Category  string
	Count     int
	Truncated bool
	Items     []CompareItem
}

// CompareResult has one group per category in CompareCategories order. SnapshotID is the SYNC snapshot of CHANGED (0 = none).
type CompareResult struct {
	SnapshotID int64
	Groups     []CompareGroup
}

// stagingRow is one recap row of the staging (any division visible to the caller). Values: column -> trim_scale text, NULL
// absent.
type stagingRow struct {
	NIK      string
	Division string
	Nama     string
	Values   map[string]string
}

// masterRow is one active payroll employee (any division visible to the caller).
type masterRow struct {
	NIK      string
	Division string
	Nama     string
}

// compareInput is everything classify needs; the loading is separate so the rules are unit tested without a database.
type compareInput struct {
	Division string
	Staging  []stagingRow
	Master   []masterRow
	// Snapshot is the REKAP rows of the newest SYNC snapshot (NIK -> pasr_data as column -> string); nil = no snapshot.
	Snapshot map[string]map[string]string
	Derived  []recon.AttDerivedRow
}

// classifier holds the loaded data split into this division and the other divisions, plus the items per category.
type classifier struct {
	in      compareInput
	stgHere map[string]stagingRow
	stgElse map[string][]string
	mstHere map[string]masterRow
	mstElse map[string][]string
	byCat   map[string][]CompareItem
}

// classify applies the five rules of 05§9 to the loaded data.
func classify(in compareInput) ([]CompareGroup, error) {
	c := &classifier{in: in, stgHere: map[string]stagingRow{}, stgElse: map[string][]string{}, mstHere: map[string]masterRow{},
		mstElse: map[string][]string{}, byCat: map[string][]CompareItem{}}
	for _, r := range in.Staging {
		if r.Division == in.Division {
			c.stgHere[r.NIK] = r
		} else {
			c.stgElse[r.NIK] = append(c.stgElse[r.NIK], r.Division)
		}
	}
	for _, m := range in.Master {
		if m.Division == in.Division {
			c.mstHere[m.NIK] = m
		} else {
			c.mstElse[m.NIK] = append(c.mstElse[m.NIK], m.Division)
		}
	}
	c.presence()
	if err := c.changed(); err != nil {
		return nil, err
	}
	c.derived()
	return c.groups(), nil
}

func (c *classifier) add(cat string, it CompareItem) { c.byCat[cat] = append(c.byCat[cat], it) }

// nama prefers the master name, then the staging name, then the snapshot name.
func (c *classifier) nama(nik string) string {
	if m, ok := c.mstHere[nik]; ok && m.Nama != "" {
		return m.Nama
	}
	if s, ok := c.stgHere[nik]; ok {
		return s.Nama
	}
	return c.in.Snapshot[nik]["MPAR_NAMA"]
}

// presence: NEW_IN_HRIS, MISSING_IN_HRIS and, for either, DIVISION_MISMATCH when the other side has the NIK elsewhere.
func (c *classifier) presence() {
	for nik, s := range c.stgHere {
		if _, ok := c.mstHere[nik]; ok {
			continue
		}
		c.add(CatNewInHRIS, CompareItem{NIK: nik, Nama: c.nama(nik)})
		if other := c.mstElse[nik]; len(other) > 0 {
			c.add(CatDivisionMismatch, CompareItem{NIK: nik, Nama: s.Nama, OtherDivision: joinDivs(other)})
		}
	}
	for nik, m := range c.mstHere {
		if _, ok := c.stgHere[nik]; ok {
			continue
		}
		c.add(CatMissingInHRIS, CompareItem{NIK: nik, Nama: m.Nama})
		if other := c.stgElse[nik]; len(other) > 0 {
			c.add(CatDivisionMismatch, CompareItem{NIK: nik, Nama: m.Nama, OtherDivision: joinDivs(other)})
		}
	}
}

// changed: per-column diff of staging vs the newest SYNC snapshot; without a snapshot there is nothing to compare.
func (c *classifier) changed() error {
	if c.in.Snapshot == nil {
		return nil
	}
	niks := map[string]struct{}{}
	for nik := range c.stgHere {
		niks[nik] = struct{}{}
	}
	for nik := range c.in.Snapshot {
		niks[nik] = struct{}{}
	}
	for nik := range niks {
		diffs, err := columnDiffs(c.in.Snapshot[nik], c.stgHere[nik].Values)
		if err != nil {
			return fmt.Errorf("%s: %w", nik, err)
		}
		if len(diffs) > 0 {
			c.add(CatChanged, CompareItem{NIK: nik, Nama: c.nama(nik), Diffs: diffs})
		}
	}
	return nil
}

// derived: DERIVED_DIFF from recon.LoadAttDerived (one source with recon ATT_DERIVED); NULL counts as 0.
func (c *classifier) derived() {
	byNIK := map[string][]ColumnDiff{}
	for _, d := range c.in.Derived {
		if zeroIfNil(d.Derived).Equal(zeroIfNil(d.MPAR)) {
			continue
		}
		byNIK[d.NIK] = append(byNIK[d.NIK], ColumnDiff{Column: attcol.Key(attcol.PrefixRekap, d.Field), Old: decText(d.MPAR), New: decText(d.Derived)})
	}
	for nik, diffs := range byNIK {
		sort.Slice(diffs, func(i, j int) bool { return diffs[i].Column < diffs[j].Column })
		c.add(CatDerivedDiff, CompareItem{NIK: nik, Nama: c.nama(nik), Diffs: diffs})
	}
}

// groups returns one group per category in enum order, items by NIK, cut at MaxCompareItems.
func (c *classifier) groups() []CompareGroup {
	out := make([]CompareGroup, 0, len(CompareCategories))
	for _, cat := range CompareCategories {
		items := c.byCat[cat]
		sort.Slice(items, func(i, j int) bool { return items[i].NIK < items[j].NIK })
		g := CompareGroup{Category: cat, Count: len(items), Items: items}
		if len(items) > MaxCompareItems {
			g.Items, g.Truncated = items[:MaxCompareItems], true
		}
		if g.Items == nil {
			g.Items = []CompareItem{}
		}
		out = append(out, g)
	}
	return out
}

// columnDiffs compares the MPAR_* columns of a snapshot row (pasr_data) with the staging values, as decimals (25.50 = 25.5).
// A missing row on either side compares as all columns absent. Columns in attcol.Rekap order.
func columnDiffs(snap, stg map[string]string) ([]ColumnDiff, error) {
	var out []ColumnDiff
	for _, c := range attcol.Rekap {
		key := attcol.Key(attcol.PrefixRekap, c)
		o, n := snap[key], stg[c]
		same, err := sameValue(o, n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		if !same {
			out = append(out, ColumnDiff{Column: key, Old: o, New: n})
		}
	}
	return out, nil
}

// sameValue: both absent, or both decimals and equal. Absent (NULL) differs from 0: the snapshot keeps NULL as null.
func sameValue(a, b string) (bool, error) {
	if a == "" || b == "" {
		return a == b, nil
	}
	da, err := decimal.NewFromString(a)
	if err != nil {
		return false, err
	}
	db, err := decimal.NewFromString(b)
	if err != nil {
		return false, err
	}
	return da.Equal(db), nil
}

func joinDivs(d []string) string {
	sort.Strings(d)
	return strings.Join(d, ",")
}

func zeroIfNil(d *decimal.Decimal) decimal.Decimal {
	if d == nil {
		return decimal.Zero
	}
	return *d
}

func decText(d *decimal.Decimal) string {
	if d == nil {
		return ""
	}
	return d.String()
}

// stagingSQL reads the recap staging of the period over every division visible to the caller; the column list is attcol's.
var stagingSQL = func() string {
	cols := make([]string, 0, len(attcol.Rekap))
	for _, c := range attcol.Rekap {
		cols = append(cols, "trim_scale(psar_"+c+")::text")
	}
	return `SELECT psar_nik, psar_division, COALESCE(psar_nama,''), ` + strings.Join(cols, ", ") + `
FROM payroll_stg.pyr_stg_att_rekap_hm WHERE psar_company_id = $1 AND psar_yymm = $2`
}()

const masterSQL = `SELECT pe_nik, pe_division::text, COALESCE(pe_nama,'') FROM payroll.pyr_employee
WHERE pe_company_id = $1 AND pe_sts_payroll = 2`

const latestSyncSQL = `SELECT pas_snapshot_id FROM payroll.pyr_att_snapshot
WHERE pas_company_id = $1 AND pas_yymm = $2 AND pas_division::text = $3 AND pas_source_batch_ids <> '{}'
ORDER BY pas_snapshot_id DESC LIMIT 1`

const snapRowsSQL = `SELECT pasr_nik, pasr_data::text FROM payroll.pyr_att_snapshot_row WHERE pasr_snapshot_id = $1 AND pasr_kind = 'REKAP'`

// Compare runs the 05§9 comparison for one (company, yymm, division) in the caller's scope.
func (s *Service) Compare(ctx context.Context, q CompareQuery) (CompareResult, error) {
	switch {
	case q.CompanyID <= 0:
		return CompareResult{}, validation("company_id", "company_id wajib diisi")
	case q.YYMM < 190001 || q.YYMM > 999912 || q.YYMM%100 < 1 || q.YYMM%100 > 12:
		return CompareResult{}, validation("yymm", "yymm tidak valid")
	case q.Division == "" || len(q.Division) > 30:
		return CompareResult{}, validation("division", "division wajib diisi")
	}
	if err := run.InScope(ctx, q.CompanyID, q.Division); err != nil {
		return CompareResult{}, err
	}
	var res CompareResult
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		in, snap, e := loadCompare(ctx, tx, q)
		if e != nil {
			return e
		}
		groups, e := classify(in)
		if e != nil {
			return e
		}
		res = CompareResult{SnapshotID: snap, Groups: groups}
		counts := make([]int, len(groups))
		for i, g := range groups {
			counts[i] = g.Count
		}
		// Counts only, in CompareCategories order; never a NIK or a name.
		return s.Audit.Write(ctx, tx, auditEntryCompare(q, snap, counts))
	})
	if err != nil {
		return CompareResult{}, err
	}
	return res, nil
}

// auditEntryCompare: counts only (jumlah = one count per category in CompareCategories order, baris = their sum), the
// snapshot used and the period; never a NIK or a name. Keys are on the audit allowlist.
func auditEntryCompare(q CompareQuery, snap int64, counts []int) audit.Entry {
	total := 0
	for _, n := range counts {
		total += n
	}
	return audit.Entry{CompanyID: q.CompanyID, Division: q.Division, Action: auditCompare, Entity: auditEntity,
		EntityKey: strconv.FormatInt(snap, 10), After: map[string]any{"jenis": "compare", "yymm": q.YYMM, "snapshot_id": snap,
			"jumlah": counts, "baris": total}}
}

func loadCompare(ctx context.Context, tx *sql.Tx, q CompareQuery) (compareInput, int64, error) {
	in := compareInput{Division: q.Division}
	var err error
	if in.Staging, err = loadStaging(ctx, tx, q); err != nil {
		return in, 0, fmt.Errorf("staging: %w", err)
	}
	if in.Master, err = loadMaster(ctx, tx, q.CompanyID); err != nil {
		return in, 0, fmt.Errorf("master: %w", err)
	}
	var snap int64
	switch err = tx.QueryRowContext(ctx, latestSyncSQL, q.CompanyID, q.YYMM, q.Division).Scan(&snap); {
	case errors.Is(err, sql.ErrNoRows):
		snap = 0
	case err != nil:
		return in, 0, fmt.Errorf("snapshot SYNC: %w", err)
	default:
		if in.Snapshot, err = loadSnapRows(ctx, tx, snap); err != nil {
			return in, 0, fmt.Errorf("snapshot rows: %w", err)
		}
	}
	if _, in.Derived, err = recon.LoadAttDerived(ctx, tx, q.CompanyID, q.Division, q.YYMM); err != nil {
		return in, 0, err
	}
	return in, snap, nil
}

func loadStaging(ctx context.Context, tx *sql.Tx, q CompareQuery) ([]stagingRow, error) {
	rows, err := tx.QueryContext(ctx, stagingSQL, q.CompanyID, q.YYMM)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var out []stagingRow
	vals := make([]sql.NullString, len(attcol.Rekap))
	dest := make([]any, 3+len(vals))
	for rows.Next() {
		var r stagingRow
		dest[0], dest[1], dest[2] = &r.NIK, &r.Division, &r.Nama
		for i := range vals {
			dest[3+i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.Values = make(map[string]string, len(vals))
		for i, c := range attcol.Rekap {
			if vals[i].Valid {
				r.Values[c] = vals[i].String
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadMaster(ctx context.Context, tx *sql.Tx, company int16) ([]masterRow, error) {
	rows, err := tx.QueryContext(ctx, masterSQL, company)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var out []masterRow
	for rows.Next() {
		var m masterRow
		if err := rows.Scan(&m.NIK, &m.Division, &m.Nama); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func loadSnapRows(ctx context.Context, tx *sql.Tx, id int64) (map[string]map[string]string, error) {
	rows, err := tx.QueryContext(ctx, snapRowsSQL, id)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	out := map[string]map[string]string{}
	for rows.Next() {
		var nik, data string
		if err := rows.Scan(&nik, &data); err != nil {
			return nil, err
		}
		if out[nik], err = DataMap(data); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}
