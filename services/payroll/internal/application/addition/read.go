// Package addition is the read side of pyr_addition (D-104 (5), T157): the monthly input of allowances and deductions per NIK.
// Read only: manual entry and upload wait for G1 (D-62). Nominals (amount, totals) are returned raw (decimal text); masking
// without payroll.salary.amount.view is the handler's job. Totals per component are summed in SQL (numeric, no float) over the
// whole filtered result, not only the page. One ADDITION_VIEW audit row per call: row count only, no NIK or nominal.
package addition

import (
	"context"
	"database/sql"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
)

const (
	auditView     = "ADDITION_VIEW"
	auditEntity   = "pyr_addition"
	defaultLimit  = 50
	maxLimit      = 200
	cursorSep     = "|"
	typeAllowance = "T"
	typeDeduction = "P"
)

// Service reads additions.
type Service struct {
	DB    run.TxRunner
	Audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{DB: db, Audit: w} }

// Filter filters List. CompanyID, YYMM and Division are required and the division must be in the caller's scope. NIK, Type
// ("T" tunjangan / "P" potongan), ComponentID (0 = all) and Source ("" = all) narrow the result. Rows are ascending
// (nik, type T before P, component id); Cursor is "nik|type|id" of the last row of the previous page.
type Filter struct {
	CompanyID   int16
	YYMM        int
	Division    string
	NIK         string
	Type        string
	ComponentID int
	Source      string
	Limit       int
	Cursor      string
}

// Addition is one pyr_addition row. Amount is decimal text.
type Addition struct {
	YYMM          int32
	NIK           string
	Nama          string
	Division      string
	Type          string // "T" or "P"
	ComponentID   int32
	ComponentName string
	Amount        string
	Remarks       string
	Source        string
	Generated     bool
	CreatedBy     string
	CreatedAt     string // RFC 3339
}

// Total is the sum of one component over the whole filtered result. Total is decimal text.
type Total struct {
	Type          string
	ComponentID   int32
	ComponentName string
	Count         int32
	Total         string
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func validYYMM(v int) bool { return v >= 190001 && v <= 999912 && v%100 >= 1 && v%100 <= 12 }

func validSource(v string) bool {
	switch v {
	case "", "MANUAL", "UPLOAD", "LOAN", "MIGRASI":
		return true
	}
	return false
}

func (f Filter) validate() error {
	switch {
	case f.CompanyID <= 0:
		return validation("company_id", "company_id wajib diisi")
	case !validYYMM(f.YYMM):
		return validation("yymm", "yymm tidak valid")
	case f.Division == "" || len(f.Division) > 30:
		return validation("division", "division wajib diisi (maks 30 karakter)")
	case len(f.NIK) > 15:
		return validation("nik", "nik terlalu panjang")
	}
	return f.validateRest()
}

func (f Filter) validateRest() error {
	switch {
	case f.Type != "" && f.Type != typeAllowance && f.Type != typeDeduction:
		return validation("type", "type harus T atau P")
	case f.ComponentID < 0:
		return validation("component_id", "component_id tidak valid")
	case !validSource(f.Source):
		return validation("source", "source tidak dikenal")
	case f.Limit < 0 || f.Limit > maxLimit:
		return validation("limit", "limit harus 0..200")
	case len(f.Cursor) > 100:
		return validation("cursor", "cursor tidak valid")
	}
	return nil
}

// dbType maps "T"/"P" to the comp_type enum label ("" stays "").
func dbType(t string) string {
	switch t {
	case typeAllowance:
		return "Tunjangan"
	case typeDeduction:
		return "Potongan"
	}
	return ""
}

// splitCursor parses "nik|type|id"; empty = no cursor. Returns the type as enum label.
func splitCursor(c string) (nik, typ string, id int, err error) {
	if c == "" {
		return "", "", 0, nil
	}
	parts := strings.Split(c, cursorSep)
	if len(parts) != 3 || parts[0] == "" || (parts[1] != typeAllowance && parts[1] != typeDeduction) {
		return "", "", 0, validation("cursor", "cursor tidak valid")
	}
	id, e := strconv.Atoi(parts[2])
	if e != nil || id < 0 || id > math.MaxInt32 { // SQL compares with $10::int; 0 is a valid component id
		return "", "", 0, validation("cursor", "cursor tidak valid")
	}
	return parts[0], dbType(parts[1]), id, nil
}

const where = `a.pa_yymm = $1 AND a.pa_company_id = $2 AND a.pa_division::text = $3 AND ($4 = '' OR a.pa_nik = $4)
  AND ($5 = '' OR a.pa_type::text = $5) AND ($6::int = 0 OR a.pa_id = $6) AND ($7 = '' OR a.pa_source = $7)`

const rowsSQL = `SELECT a.pa_yymm, a.pa_nik, COALESCE(a.pa_nama,''), a.pa_division::text, a.pa_type::text, a.pa_id, COALESCE(a.pa_compnt_name,''),
  a.pa_amount::text, COALESCE(a.pa_remarks,''), a.pa_source, a.pa_generated, COALESCE(a.created_by,''), a.created_at
FROM payroll.pyr_addition a
WHERE ` + where + `
  AND ($8 = '' OR (a.pa_nik, a.pa_type, a.pa_id) > ($8, $9::payroll.comp_type, $10::int))
ORDER BY a.pa_nik, a.pa_type, a.pa_id LIMIT $11`

const totalsSQL = `SELECT a.pa_type::text, a.pa_id, COALESCE(MIN(a.pa_compnt_name),''), COUNT(*), SUM(a.pa_amount)::text
FROM payroll.pyr_addition a
WHERE ` + where + `
GROUP BY a.pa_type, a.pa_id ORDER BY a.pa_type, a.pa_id`

func shortType(t string) string {
	if t == "Tunjangan" {
		return typeAllowance
	}
	return typeDeduction
}

func scanRows(rows *sql.Rows) ([]Addition, error) {
	var out []Addition
	for rows.Next() {
		var x Addition
		var t string
		var at time.Time
		if err := rows.Scan(&x.YYMM, &x.NIK, &x.Nama, &x.Division, &t, &x.ComponentID, &x.ComponentName, &x.Amount, &x.Remarks,
			&x.Source, &x.Generated, &x.CreatedBy, &at); err != nil {
			return nil, err
		}
		x.Type = shortType(t)
		x.CreatedAt = at.UTC().Format(time.RFC3339)
		out = append(out, x)
	}
	return out, rows.Err()
}

func scanTotals(rows *sql.Rows) ([]Total, error) {
	var out []Total
	for rows.Next() {
		var t Total
		var ty string
		if err := rows.Scan(&ty, &t.ComponentID, &t.ComponentName, &t.Count, &t.Total); err != nil {
			return nil, err
		}
		t.Type = shortType(ty)
		out = append(out, t)
	}
	return out, rows.Err()
}

// query runs q and hands the cursor to scan, closing it afterwards (a second query on the same tx needs the first closed).
func query[T any](ctx context.Context, tx *sql.Tx, scan func(*sql.Rows) ([]T, error), q string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
	return scan(rows)
}

// List lists the additions of one company, period and division, ascending (nik, type, component id), with a keyset cursor and
// the totals per component over the whole filtered result. next is empty on the last page. A division outside the caller's
// scope is DIVISION_FORBIDDEN; RLS is the second guard.
func (s *Service) List(ctx context.Context, f Filter) (out []Addition, totals []Total, next string, err error) {
	if err = f.validate(); err != nil {
		return nil, nil, "", err
	}
	limit := f.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	cNik, cType, cID, err := splitCursor(f.Cursor)
	if err != nil {
		return nil, nil, "", err
	}
	if err = run.InScope(ctx, f.CompanyID, f.Division); err != nil {
		return nil, nil, "", err
	}
	typ := dbType(f.Type)
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		var e error
		if out, e = query(ctx, tx, scanRows, rowsSQL, f.YYMM, f.CompanyID, f.Division, f.NIK, typ, f.ComponentID, f.Source,
			cNik, nullIf(cType), cID, limit+1); e != nil {
			return e
		}
		if totals, e = query(ctx, tx, scanTotals, totalsSQL, f.YYMM, f.CompanyID, f.Division, f.NIK, typ, f.ComponentID, f.Source); e != nil {
			return e
		}
		return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: f.CompanyID, Division: f.Division, Action: auditView, Entity: auditEntity,
			After: map[string]any{"jenis": "additions", "baris": min(len(out), limit)}})
	})
	if err != nil {
		return nil, nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = last.NIK + cursorSep + last.Type + cursorSep + strconv.Itoa(int(last.ComponentID))
	}
	return out, totals, next, nil
}

// nullIf passes "" as SQL NULL so the enum cast of an absent cursor type does not fail.
func nullIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}
