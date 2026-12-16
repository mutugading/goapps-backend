// Package empsyncread is the read side of the HRIS employee sync history (D-112 (1), T188): runs of `sync hris-emp`
// (pyr_emp_sync_run) and their report items (pyr_emp_sync_item) written by T187. Read only, writes no audit row.
// Scope is the caller's: RLS on both tables hides runs/items of divisions outside it (a run or item without a division is
// visible only with scope on every division of the company). Values are masked when written; nothing is logged here (I25).
package empsyncread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// Service reads the sync history.
type Service struct {
	DB run.TxRunner
}

// NewService creates a Service.
func NewService(db run.TxRunner) *Service { return &Service{DB: db} }

// Run is one pyr_emp_sync_run row. Division is empty when the run covered every division of the company.
type Run struct {
	ID          int64
	CompanyID   int16
	Division    string
	HRISCompany string
	RunAt       string // RFC 3339 UTC
	Apply       bool
	Applied     bool
	HRISRows    int32
	PayrollRows int32
	OverLimit   bool
	Counts      map[string]int32
	Actor       string
}

// Item is one pyr_emp_sync_item row (already masked). Division is empty when NULL.
type Item struct {
	ID       int64
	Division string
	Category string
	NIK      string
	Field    string
	Old      string
	New      string
	Note     string
}

// RunFilter filters ListRuns. CompanyID is required and must be in the caller's scope. Newest run first; Cursor is the id of
// the last run of the previous page.
type RunFilter struct {
	CompanyID int16
	Limit     int
	Cursor    string
}

// ItemFilter filters GetRun. Category empty = all. Items are oldest id first; Cursor is the id of the last item of the
// previous page.
type ItemFilter struct {
	ID        int64
	CompanyID int16
	Category  string
	Limit     int
	Cursor    string
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func readLimit(limit int) (int, error) {
	if limit < 0 || limit > maxLimit {
		return 0, validation("limit", "limit harus 0..200")
	}
	if limit == 0 {
		return defaultLimit, nil
	}
	return limit, nil
}

// idCursor parses a cursor (a positive id); empty = none (0).
func idCursor(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(c, 10, 64)
	if err != nil || v <= 0 {
		return 0, validation("cursor", "cursor tidak valid")
	}
	return v, nil
}

func inCompany(ctx context.Context, companyID int16) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, "")
}

const runCols = `pesr_id, pesr_company_id, COALESCE(pesr_division,''), pesr_hris_company, pesr_run_at, pesr_apply, pesr_applied,
  pesr_hris_rows, pesr_payroll_rows, pesr_over_limit, pesr_counts, pesr_actor`

const listRunsSQL = `SELECT ` + runCols + `
FROM payroll.pyr_emp_sync_run
WHERE pesr_company_id = $1 AND ($2::bigint = 0 OR pesr_id < $2)
ORDER BY pesr_id DESC LIMIT $3`

const getRunSQL = `SELECT ` + runCols + ` FROM payroll.pyr_emp_sync_run WHERE pesr_id = $1 AND pesr_company_id = $2`

const listItemsSQL = `SELECT pesi_id, COALESCE(pesi_division,''), pesi_category, pesi_nik, pesi_field, pesi_old, pesi_new, pesi_note
FROM payroll.pyr_emp_sync_item
WHERE pesi_run_id = $1 AND pesi_company_id = $2 AND ($3 = '' OR pesi_category = $3) AND pesi_id > $4
ORDER BY pesi_id LIMIT $5`

type scanner interface{ Scan(dest ...any) error }

func scanRun(s scanner) (Run, error) {
	var r Run
	var at time.Time
	var counts []byte
	if err := s.Scan(&r.ID, &r.CompanyID, &r.Division, &r.HRISCompany, &at, &r.Apply, &r.Applied, &r.HRISRows, &r.PayrollRows,
		&r.OverLimit, &counts, &r.Actor); err != nil {
		return Run{}, err
	}
	r.RunAt = at.UTC().Format(time.RFC3339)
	r.Counts = map[string]int32{}
	if len(counts) > 0 {
		if err := json.Unmarshal(counts, &r.Counts); err != nil {
			return Run{}, fmt.Errorf("riwayat sync: counts: %w", err)
		}
	}
	return r, nil
}

// ListRuns returns the runs of one company in the caller's scope, newest first, with a keyset cursor. next is empty on the
// last page.
func (s *Service) ListRuns(ctx context.Context, f RunFilter) (out []Run, next string, err error) {
	limit, err := readLimit(f.Limit)
	if err != nil {
		return nil, "", err
	}
	if f.CompanyID <= 0 {
		return nil, "", validation("company_id", "company_id wajib diisi")
	}
	after, err := idCursor(f.Cursor)
	if err != nil {
		return nil, "", err
	}
	if err = inCompany(ctx, f.CompanyID); err != nil {
		return nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, listRunsSQL, f.CompanyID, after, limit+1)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
		for rows.Next() {
			x, e := scanRun(rows)
			if e != nil {
				return e
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		next = strconv.FormatInt(out[len(out)-1].ID, 10)
	}
	return out, next, nil
}

// GetRun returns one run (header) and a page of its items. A run outside the caller's scope reads as NOT_FOUND (RLS).
func (s *Service) GetRun(ctx context.Context, f ItemFilter) (head Run, items []Item, next string, err error) {
	limit, err := readLimit(f.Limit)
	if err != nil {
		return Run{}, nil, "", err
	}
	switch {
	case f.ID <= 0:
		return Run{}, nil, "", validation("id", "id wajib diisi")
	case f.CompanyID <= 0:
		return Run{}, nil, "", validation("company_id", "company_id wajib diisi")
	case len(f.Category) > 40:
		return Run{}, nil, "", validation("category", "category terlalu panjang")
	}
	after, err := idCursor(f.Cursor)
	if err != nil {
		return Run{}, nil, "", err
	}
	if err = inCompany(ctx, f.CompanyID); err != nil {
		return Run{}, nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		items = nil
		var e error
		if head, e = scanRun(tx.QueryRowContext(ctx, getRunSQL, f.ID, f.CompanyID)); e != nil {
			if errors.Is(e, sql.ErrNoRows) {
				return apperr.New(apperr.CodeNotFound, "riwayat sync tidak ditemukan", map[string]string{"id": strconv.FormatInt(f.ID, 10)})
			}
			return e
		}
		rows, e := tx.QueryContext(ctx, listItemsSQL, f.ID, f.CompanyID, f.Category, after, limit+1)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
		for rows.Next() {
			var x Item
			if e = rows.Scan(&x.ID, &x.Division, &x.Category, &x.NIK, &x.Field, &x.Old, &x.New, &x.Note); e != nil {
				return e
			}
			items = append(items, x)
		}
		return rows.Err()
	})
	if err != nil {
		return Run{}, nil, "", err
	}
	if len(items) > limit {
		items = items[:limit]
		next = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return head, items, next, nil
}
