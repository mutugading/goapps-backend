package glsetup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

const selectLineSQL = `
SELECT s.pgs_id, s.pgs_valid_from, coalesce(s.pgs_valid_to, 0), s.pgs_account_main, coalesce(s.pgs_account_sub, ''),
       s.pgs_drcr::text, coalesce(s.pgs_description, ''), s.pgs_sub_from_employee, s.pgs_legacy_row IS NOT NULL
FROM payroll.pyr_gl_setup s
LEFT JOIN payroll.pyr_component c ON c.pc_sysid = s.pgs_component_sysid
WHERE s.pgs_company_id = $1 AND s.pgs_division = $2 AND s.pgs_journal_type = $3 AND s.pgs_gl_group = $4
  AND coalesce(s.pgs_cost_group, '') = $5 AND coalesce(c.pc_code, '') = $6 AND s.pgs_line_kind = $7`

// activeLine returns the version active at yymm, and whether a later version exists (read only: app has no row locks on pyr_gl_setup;
// the authoritative check runs again inside fn_gl_setup_decide under a lock).
func activeLine(ctx context.Context, tx *sql.Tx, company int16, k Key, yymm int) (*Line, bool, error) {
	q := selectLineSQL + ` ORDER BY s.pgs_valid_from`
	rows, err := tx.QueryContext(ctx, q, company, k.Division, k.Journal, k.Group, k.CostGroup, k.ComponentCode, k.Kind)
	if err != nil {
		return nil, false, fmt.Errorf("read gl setup: %w", err)
	}
	defer closeRows(rows)
	var active *Line
	later := false
	for rows.Next() {
		l := Line{Key: k}
		if err := rows.Scan(&l.ID, &l.ValidFrom, &l.ValidTo, &l.Account.Main, &l.Account.Sub, &l.Account.DrCr,
			&l.Account.Description, &l.Account.SubFromEmployee, &l.FromDump); err != nil {
			return nil, false, fmt.Errorf("scan gl setup: %w", err)
		}
		switch {
		case l.ValidFrom > yymm:
			later = true
		case l.ValidTo == 0 || l.ValidTo >= yymm:
			c := l
			active = &c
		}
	}
	return active, later, rows.Err()
}

func closeRows(r *sql.Rows) { _ = r.Close() } //nolint:errcheck // read-only cursor

// List returns setup rows (read only, no audit).
func (s *Service) List(ctx context.Context, f Filter) ([]Line, error) {
	if err := inScope(ctx, f.CompanyID, strings.ToUpper(f.Division)); err != nil {
		return nil, err
	}
	var out []Line
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT s.pgs_id, s.pgs_journal_type, s.pgs_gl_group, coalesce(s.pgs_cost_group, ''), coalesce(c.pc_code, ''), s.pgs_line_kind,
       s.pgs_valid_from, coalesce(s.pgs_valid_to, 0), s.pgs_account_main, coalesce(s.pgs_account_sub, ''), s.pgs_drcr::text,
       coalesce(s.pgs_description, ''), s.pgs_sub_from_employee, s.pgs_legacy_row IS NOT NULL
FROM payroll.pyr_gl_setup s LEFT JOIN payroll.pyr_component c ON c.pc_sysid = s.pgs_component_sysid
WHERE s.pgs_company_id = $1 AND s.pgs_division = $2
  AND ($3 = '' OR s.pgs_journal_type = $3) AND ($4 = '' OR s.pgs_gl_group = $4) AND ($5 = '' OR c.pc_code = $5)
  AND ($6 = 0 OR (s.pgs_valid_from <= $6 AND (s.pgs_valid_to IS NULL OR s.pgs_valid_to >= $6)))
ORDER BY s.pgs_journal_type, s.pgs_gl_group, c.pc_code NULLS LAST, s.pgs_cost_group NULLS FIRST, s.pgs_valid_from`,
			f.CompanyID, strings.ToUpper(f.Division), strings.ToUpper(f.Journal), f.Group, f.ComponentCode, f.AtYYMM)
		if err != nil {
			return fmt.Errorf("list gl setup: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			l := Line{Key: Key{Division: strings.ToUpper(f.Division)}}
			if err := rows.Scan(&l.ID, &l.Key.Journal, &l.Key.Group, &l.Key.CostGroup, &l.Key.ComponentCode, &l.Key.Kind,
				&l.ValidFrom, &l.ValidTo, &l.Account.Main, &l.Account.Sub, &l.Account.DrCr, &l.Account.Description,
				&l.Account.SubFromEmployee, &l.FromDump); err != nil {
				return fmt.Errorf("scan gl setup: %w", err)
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

// Pending lists changes by status (PENDING when empty).
func (s *Service) Pending(ctx context.Context, company int16, division, status string) ([]Change, error) {
	division = strings.ToUpper(division)
	if err := inScope(ctx, company, division); err != nil {
		return nil, err
	}
	if status == "" {
		status = StatusPending
	}
	var out []Change
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, changeSelect+` WHERE g.pgc_company_id = $1 AND g.pgc_division = $2 AND g.pgc_status = $3 ORDER BY g.pgc_id`,
			company, division, status)
		if err != nil {
			return fmt.Errorf("list changes: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			c, err := scanChange(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// GetChange returns one change (RLS: outside the caller's scope = NOT_FOUND).
func (s *Service) GetChange(ctx context.Context, id int64) (Change, error) {
	var out Change
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getChange(ctx, tx, id)
		return err
	})
	return out, err
}

func getChange(ctx context.Context, tx *sql.Tx, id int64) (Change, error) {
	c, err := scanChange(tx.QueryRowContext(ctx, changeSelect+` WHERE g.pgc_id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, apperr.New(apperr.CodeNotFound, fmt.Sprintf("pengajuan %d tidak ada (atau di luar scope)", id), nil)
	}
	return c, err
}

const changeSelect = `
SELECT g.pgc_id, g.pgc_company_id, g.pgc_division, g.pgc_action, g.pgc_journal_type, g.pgc_gl_group, coalesce(g.pgc_cost_group, ''),
       coalesce(c.pc_code, ''), g.pgc_line_kind, coalesce(g.pgc_account_main, ''), coalesce(g.pgc_account_sub, ''), coalesce(g.pgc_drcr::text, ''),
       coalesce(g.pgc_description, ''), g.pgc_sub_from_employee, g.pgc_effective_yymm, g.pgc_reason, g.pgc_status, g.pgc_requested_by,
       coalesce(g.pgc_decided_by, ''), coalesce(g.pgc_decision_note, '')
FROM payroll.pyr_gl_setup_change g LEFT JOIN payroll.pyr_component c ON c.pc_sysid = g.pgc_component_sysid`

func scanChange(r interface{ Scan(...any) error }) (Change, error) {
	var c Change
	p := &c.Proposal
	if err := r.Scan(&c.ID, &p.CompanyID, &p.Key.Division, &p.Action, &p.Key.Journal, &p.Key.Group, &p.Key.CostGroup, &p.Key.ComponentCode,
		&p.Key.Kind, &p.Account.Main, &p.Account.Sub, &p.Account.DrCr, &p.Account.Description, &p.Account.SubFromEmployee,
		&p.Effective, &p.Reason, &c.Status, &c.RequestedBy, &c.DecidedBy, &c.Note); err != nil {
		return c, fmt.Errorf("scan change: %w", err)
	}
	return c, nil
}
