package report

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// GL read lists (D-97 (2)(5), T126): GL setup and group map of a company in the caller's scope, keyset cursor, default
// limit 50 (max 200). pyr_gl_setup/pyr_gl_group_map carry RLS per (company, division) on top of the company check here.
// pgs_legacy_row is never selected.

const (
	glDefaultLimit = 50
	glMaxLimit     = 200
	glCursorSep    = "|"
)

// GLSetupFilter filters ListGLSetups. CompanyID is required and must be in the caller's scope; zero strings and YYMM 0
// mean no filter. YYMM keeps the setups in force at that period.
type GLSetupFilter struct {
	CompanyID   int16
	Division    string
	JournalType string
	GLGroup     string
	LineKind    string
	YYMM        int
	Limit       int
	Cursor      string
}

// GLSetup is one pyr_gl_setup row (without pgs_legacy_row).
type GLSetup struct {
	ID              int64
	CompanyID       int16
	Division        string
	JournalType     string
	GLGroup         string
	CostGroup       string // empty = all
	ComponentSysid  int64  // 0 = none
	LineKind        string
	AccountMain     string
	AccountSub      string
	SubFromEmployee bool
	DrCr            string
	Description     string
	ValidFrom       int
	ValidTo         int // 0 = open-ended
}

// GLGroupMapFilter filters ListGLGroupMaps; CompanyID is required and must be in the caller's scope.
type GLGroupMapFilter struct {
	CompanyID int16
	Division  string
	Limit     int
	Cursor    string
}

// GLGroupMap maps a level (and optionally a department) to a GL group.
type GLGroupMap struct {
	CompanyID int16
	Division  string
	Level     string
	GLGroup   string
	DeptCode  string // empty = all departments
}

func glValidation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// glInCompany rejects a company in which the caller holds no scope at all (same rule as master inCompany, D-18).
func glInCompany(ctx context.Context, companyID int16) error {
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

// glListScope checks company (and division when given) against the caller's scope and normalizes the limit.
func glListScope(ctx context.Context, companyID int16, division string, limit int) (int, error) {
	if limit < 0 || limit > glMaxLimit {
		return 0, glValidation("limit", "limit harus 0..200")
	}
	if limit == 0 {
		limit = glDefaultLimit
	}
	if division != "" {
		return limit, run.InScope(ctx, companyID, division)
	}
	return limit, glInCompany(ctx, companyID)
}

const glSetupCols = `pgs_id, pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, COALESCE(pgs_cost_group,''),
  COALESCE(pgs_component_sysid,0), pgs_line_kind, pgs_account_main, COALESCE(pgs_account_sub,''), pgs_sub_from_employee,
  pgs_drcr::text, COALESCE(pgs_description,''), pgs_valid_from, COALESCE(pgs_valid_to,0)`

const glSetupListSQL = `SELECT ` + glSetupCols + ` FROM payroll.pyr_gl_setup
WHERE pgs_company_id = $1 AND pgs_id > $2
  AND ($3 = '' OR pgs_division = $3)
  AND ($4 = '' OR pgs_journal_type = $4)
  AND ($5 = '' OR pgs_gl_group = $5)
  AND ($6 = '' OR pgs_line_kind = $6)
  AND ($7::int = 0 OR (pgs_valid_from <= $7::int AND (pgs_valid_to IS NULL OR pgs_valid_to >= $7::int)))
ORDER BY pgs_id LIMIT $8`

// ListGLSetups lists the setup rows of a company with a keyset cursor (the last pgs_id). next is empty on the last page.
func (s *Service) ListGLSetups(ctx context.Context, f GLSetupFilter) (out []GLSetup, next string, err error) {
	limit, err := glListScope(ctx, f.CompanyID, f.Division, f.Limit)
	if err != nil {
		return nil, "", err
	}
	var after int64
	if f.Cursor != "" {
		if after, err = strconv.ParseInt(f.Cursor, 10, 64); err != nil || after < 0 {
			return nil, "", glValidation("cursor", "cursor tidak valid")
		}
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, glSetupListSQL, f.CompanyID, after, f.Division, f.JournalType, f.GLGroup, f.LineKind, f.YYMM, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			var g GLSetup
			if e = rows.Scan(&g.ID, &g.CompanyID, &g.Division, &g.JournalType, &g.GLGroup, &g.CostGroup, &g.ComponentSysid, &g.LineKind,
				&g.AccountMain, &g.AccountSub, &g.SubFromEmployee, &g.DrCr, &g.Description, &g.ValidFrom, &g.ValidTo); e != nil {
				return e
			}
			out = append(out, g)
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

const glGroupMapListSQL = `SELECT pggm_company_id, pggm_division, pggm_level, pggm_gl_group, COALESCE(pggm_dept_code,'')
FROM payroll.pyr_gl_group_map
WHERE pggm_company_id = $1 AND ($2 = '' OR pggm_division = $2)
  AND ($3::boolean = false OR (pggm_division, pggm_level, COALESCE(pggm_dept_code,'')) > ($4::text, $5::text, $6::text))
ORDER BY pggm_division, pggm_level, COALESCE(pggm_dept_code,'') LIMIT $7`

// glMapCursor encodes the last (division, level, dept) as "division|level|dept" (<= 92 chars: 30 + 50 + 10 + 2).
func glMapCursor(g GLGroupMap) string {
	return g.Division + glCursorSep + g.Level + glCursorSep + g.DeptCode
}

// parseGLMapCursor splits at the first and last separator, so a level may contain one.
func parseGLMapCursor(c string) (div, level, dept string, err error) {
	i, j := strings.Index(c, glCursorSep), strings.LastIndex(c, glCursorSep)
	if i < 0 || i == j {
		return "", "", "", glValidation("cursor", "cursor tidak valid")
	}
	return c[:i], c[i+1 : j], c[j+1:], nil
}

// ListGLGroupMaps lists the level→GL group mapping of a company ordered by (division, level, dept); the cursor is that
// triple of the last row. next is empty on the last page.
func (s *Service) ListGLGroupMaps(ctx context.Context, f GLGroupMapFilter) (out []GLGroupMap, next string, err error) {
	limit, err := glListScope(ctx, f.CompanyID, f.Division, f.Limit)
	if err != nil {
		return nil, "", err
	}
	var div, level, dept string
	if f.Cursor != "" {
		if div, level, dept, err = parseGLMapCursor(f.Cursor); err != nil {
			return nil, "", err
		}
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, glGroupMapListSQL, f.CompanyID, f.Division, f.Cursor != "", div, level, dept, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			var g GLGroupMap
			if e = rows.Scan(&g.CompanyID, &g.Division, &g.Level, &g.GLGroup, &g.DeptCode); e != nil {
				return e
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		next = glMapCursor(out[len(out)-1])
	}
	return out, next, nil
}
