package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// GL setup writes (D-98 (1)(3), T132): Create / Update / Close of pyr_gl_setup, directly (no 4-eyes), one audit row per
// mutation with before/after (entity pyr_gl_setup; the audited struct is GLSetup, which has no pgs_legacy_row). There is
// no physical delete. The key (company, division, journal_type, gl_group, cost_group, component_sysid, line_kind,
// valid_from) never changes: replacing it is Close + Create. Update and Close are refused (CONFLICT) when they would
// change the result of a journal that already has a FINAL export; Create and Close refuse overlapping validity ranges on
// the same key. No migration, and BuildGL/ExportGL are untouched.

const (
	glUniqueSetup = "uix_pgs_setup"
	glOpenEnd     = 999999 // stand-in for an open-ended valid_to in range comparisons
	glEntity      = "pyr_gl_setup"
	glActCreate   = "CREATE"
	glActUpdate   = "UPDATE"
	glActClose    = "CLOSE"

	pgForeignKeyViolation = "23503"
	pgCheckViolation      = "23514"
)

// GLSetupInput is the content of a new pyr_gl_setup row (CreateGLSetup). CostGroup "" = all, ComponentSysid 0 = none,
// AccountSub "" = none, ValidTo 0 = open-ended.
type GLSetupInput struct {
	CompanyID       int16
	Division        string
	JournalType     string
	GLGroup         string
	CostGroup       string
	ComponentSysid  int64
	LineKind        string
	AccountMain     string
	AccountSub      string
	SubFromEmployee bool
	DrCr            string
	Description     string
	ValidFrom       int
	ValidTo         int
}

// GLSetupUpdate carries the mutable fields of a setup row (all sent in full).
type GLSetupUpdate struct {
	ID              int64
	AccountMain     string
	AccountSub      string
	SubFromEmployee bool
	DrCr            string
	Description     string
}

func glValidYYMM(v int) bool { return v >= 200001 && v <= 209912 && v%100 >= 1 && v%100 <= 12 }

func glOneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

func glBadLen(field, v string, lo, hi int) error {
	if len(v) < lo || len(v) > hi {
		return glValidation(field, fmt.Sprintf("%s harus %d..%d karakter", field, lo, hi))
	}
	return nil
}

// validateGLAccount checks the fields shared by Create and Update.
func validateGLAccount(main, sub, drcr, desc string) error {
	if err := glBadLen("account_main", main, 1, 20); err != nil {
		return err
	}
	if err := glBadLen("account_sub", sub, 0, 20); err != nil {
		return err
	}
	if !glOneOf(drcr, "D", "C") {
		return glValidation("drcr", "drcr harus D atau C")
	}
	return glBadLen("description", desc, 0, 200)
}

// Validate repeats the proto rules and adds the ones the proto cannot express (yymm month, valid_to >= valid_from).
func (in GLSetupInput) Validate() error {
	switch {
	case in.CompanyID <= 0:
		return glValidation("company_id", "company_id wajib diisi")
	case !glOneOf(in.JournalType, "GAJI", "THR", "BONUS"):
		return glValidation("journal_type", "journal_type tidak valid")
	case !glOneOf(in.LineKind, "COMPONENT", "EMPLOYEE_BALANCE", "LOAN_PRINCIPAL", "LOAN_INTEREST", "PAYABLE"):
		return glValidation("line_kind", "line_kind tidak valid")
	case in.ComponentSysid < 0:
		return glValidation("component_sysid", "component_sysid tidak valid")
	case !glValidYYMM(in.ValidFrom):
		return glValidation("valid_from", "valid_from harus yymm yang valid (mis. 202610)")
	case in.ValidTo != 0 && (!glValidYYMM(in.ValidTo) || in.ValidTo < in.ValidFrom):
		return glValidation("valid_to", "valid_to harus yymm yang valid dan >= valid_from")
	}
	for _, c := range []struct {
		field, v string
		lo, hi   int
	}{{"division", in.Division, 1, 30}, {"gl_group", in.GLGroup, 1, 50}, {"cost_group", in.CostGroup, 0, 15}} {
		if err := glBadLen(c.field, c.v, c.lo, c.hi); err != nil {
			return err
		}
	}
	return validateGLAccount(in.AccountMain, in.AccountSub, in.DrCr, in.Description)
}

// Validate repeats the proto rules of UpdateGLSetupRequest.
func (u GLSetupUpdate) Validate() error {
	if u.ID <= 0 {
		return glValidation("id", "id wajib diisi")
	}
	return validateGLAccount(u.AccountMain, u.AccountSub, u.DrCr, u.Description)
}

// glSetupLockKey names the advisory lock that serializes writers of one key-without-valid_from (overlap check).
func glSetupLockKey(g GLSetup) string {
	return fmt.Sprintf("%d|%s|%s|%s|%s|%d|%s", g.CompanyID, g.Division, g.JournalType, g.GLGroup, g.CostGroup, g.ComponentSysid, g.LineKind)
}

func glLock(ctx context.Context, tx *sql.Tx, g GLSetup) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.gl_setup'), hashtext($1))`, glSetupLockKey(g)); err != nil {
		return fmt.Errorf("lock gl setup: %w", err)
	}
	return nil
}

const glSetupOneSQL = `SELECT ` + glSetupCols + ` FROM payroll.pyr_gl_setup WHERE pgs_id = $1`

func scanGLSetup(row interface{ Scan(...any) error }) (g GLSetup, err error) {
	err = row.Scan(&g.ID, &g.CompanyID, &g.Division, &g.JournalType, &g.GLGroup, &g.CostGroup, &g.ComponentSysid, &g.LineKind,
		&g.AccountMain, &g.AccountSub, &g.SubFromEmployee, &g.DrCr, &g.Description, &g.ValidFrom, &g.ValidTo)
	return g, err
}

// glSetupGet reads one row (RLS hides rows outside the caller's scope: NOT_FOUND, nothing leaks) and optionally locks it.
func glSetupGet(ctx context.Context, tx *sql.Tx, id int64, forUpdate bool) (GLSetup, error) {
	q := glSetupOneSQL
	if forUpdate {
		q += " FOR UPDATE"
	}
	g, err := scanGLSetup(tx.QueryRowContext(ctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return g, apperr.New(apperr.CodeNotFound, "setup GL tidak ditemukan", map[string]string{"id": strconv.FormatInt(id, 10)})
	}
	if err != nil {
		return g, fmt.Errorf("read gl setup: %w", err)
	}
	return g, nil
}

// glRangeEnd turns an open-ended valid_to (0) into the comparison stand-in.
func glRangeEnd(to int) int {
	if to == 0 {
		return glOpenEnd
	}
	return to
}

// glCheckOverlap rejects a validity range that overlaps another row of the same key (same company, division, journal
// type, gl_group, cost group, component and line kind), apart from row exceptID.
func glCheckOverlap(ctx context.Context, tx *sql.Tx, g GLSetup, exceptID int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM payroll.pyr_gl_setup
WHERE pgs_company_id = $1 AND pgs_division = $2 AND pgs_journal_type = $3 AND pgs_gl_group = $4
  AND COALESCE(pgs_cost_group,'*') = $5 AND COALESCE(pgs_component_sysid,0) = $6 AND pgs_line_kind = $7
  AND pgs_id <> $8 AND pgs_valid_from <= $10::int AND COALESCE(pgs_valid_to, $11::int) >= $9::int`,
		g.CompanyID, g.Division, g.JournalType, g.GLGroup, glCostKey(g.CostGroup), g.ComponentSysid, g.LineKind, exceptID,
		g.ValidFrom, glRangeEnd(g.ValidTo), glOpenEnd).Scan(&n); err != nil {
		return fmt.Errorf("check gl setup overlap: %w", err)
	}
	if n > 0 {
		return apperr.New(apperr.CodeConflict, "rentang berlaku tumpang tindih dengan setup GL lain pada kunci yang sama",
			map[string]string{"valid_from": strconv.Itoa(g.ValidFrom)})
	}
	return nil
}

func glCostKey(cost string) string {
	if cost == "" {
		return "*"
	}
	return cost
}

// glCheckNoFinal refuses a change that reaches months (lo..hi, inclusive) in which the company/division/journal type
// already has a FINAL export (VOID and PREVIEW do not count): the journal handed to Orion must stay reproducible.
func glCheckNoFinal(ctx context.Context, tx *sql.Tx, g GLSetup, lo, hi int) error {
	var yymm sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT min(r.pr_yymm) FROM payroll.pyr_gl_export x
JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
WHERE r.pr_company_id = $1 AND r.pr_division = $2 AND x.pge_journal_type = $3 AND x.pge_status = 'FINAL'
  AND r.pr_yymm BETWEEN $4::int AND $5::int`, g.CompanyID, g.Division, g.JournalType, lo, hi).Scan(&yymm); err != nil {
		return fmt.Errorf("check gl final export: %w", err)
	}
	if yymm.Valid {
		return apperr.New(apperr.CodeConflict, "setup GL dipakai jurnal FINAL yang sudah diekspor (periode "+strconv.FormatInt(yymm.Int64, 10)+"); tidak boleh diubah",
			map[string]string{"yymm": strconv.FormatInt(yymm.Int64, 10)})
	}
	return nil
}

// glWriteErr maps the database errors a setup write can hit: the unique key, a foreign key (division/component) and a
// CHECK constraint are caller mistakes, not internal errors.
func glWriteErr(err error) error {
	if postgres.IsUniqueViolation(err, glUniqueSetup) {
		return apperr.New(apperr.CodeConflict, "setup GL dengan kunci yang sama sudah ada", nil)
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case pgForeignKeyViolation:
			return glValidation("reference", "division atau komponen tidak dikenal")
		case pgCheckViolation:
			return glValidation("value", "nilai melanggar aturan setup GL")
		}
	}
	return err
}

func (s *Service) glSetupAudit(ctx context.Context, tx *sql.Tx, action string, before *GLSetup, after GLSetup, ip string) error {
	e := audit.Entry{CompanyID: after.CompanyID, Division: after.Division, Action: action, Entity: glEntity,
		EntityKey: strconv.FormatInt(after.ID, 10), After: after, IP: ip}
	if before != nil {
		e.Before = *before
	}
	if err := s.Audit.Write(ctx, tx, e); err != nil {
		return fmt.Errorf("audit gl setup: %w", err)
	}
	return nil
}

// CreateGLSetup inserts a setup row. The company/division must be in the caller's scope; the range must not overlap
// another row of the same key (CONFLICT). The audit row carries the new row as "after".
func (s *Service) CreateGLSetup(ctx context.Context, in GLSetupInput, ip string) (out GLSetup, err error) {
	if err = in.Validate(); err != nil {
		return out, err
	}
	if err = run.InScope(ctx, in.CompanyID, in.Division); err != nil {
		return out, err
	}
	want := GLSetup{CompanyID: in.CompanyID, Division: in.Division, JournalType: in.JournalType, GLGroup: in.GLGroup, CostGroup: in.CostGroup,
		ComponentSysid: in.ComponentSysid, LineKind: in.LineKind, ValidFrom: in.ValidFrom, ValidTo: in.ValidTo}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if e := glLock(ctx, tx, want); e != nil {
			return e
		}
		if e := glCheckComponent(ctx, tx, in); e != nil {
			return e
		}
		if e := glCheckOverlap(ctx, tx, want, 0); e != nil {
			return e
		}
		var id int64
		if e := tx.QueryRowContext(ctx, `INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group,
  pgs_cost_group, pgs_component_sysid, pgs_line_kind, pgs_account_main, pgs_account_sub, pgs_sub_from_employee, pgs_drcr,
  pgs_description, pgs_valid_from, pgs_valid_to)
VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6::bigint,0),$7,$8,NULLIF($9,''),$10,$11,NULLIF($12,''),$13,NULLIF($14::int,0)) RETURNING pgs_id`,
			in.CompanyID, in.Division, in.JournalType, in.GLGroup, in.CostGroup, in.ComponentSysid, in.LineKind, in.AccountMain, in.AccountSub,
			in.SubFromEmployee, in.DrCr, in.Description, in.ValidFrom, in.ValidTo).Scan(&id); e != nil {
			return glWriteErr(e)
		}
		g, e := glSetupGet(ctx, tx, id, false)
		if e != nil {
			return e
		}
		out = g
		return s.glSetupAudit(ctx, tx, glActCreate, nil, g, ip)
	})
	return out, err
}

// glCheckComponent makes sure a referenced component belongs to the same company (the FK alone only checks existence).
func glCheckComponent(ctx context.Context, tx *sql.Tx, in GLSetupInput) error {
	if in.ComponentSysid == 0 {
		return nil
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM payroll.pyr_component WHERE pc_sysid = $1 AND pc_company_id = $2`,
		in.ComponentSysid, in.CompanyID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return glValidation("component_sysid", "komponen tidak ada di company ini")
	}
	if err != nil {
		return fmt.Errorf("check gl setup component: %w", err)
	}
	return nil
}

// UpdateGLSetup changes the mutable fields (account, sub, drcr, description) of a setup row. A row outside the
// caller's scope is NOT_FOUND (RLS); the change is refused (CONFLICT) when a FINAL export exists in the months the row
// covers. The audit row carries before and after.
func (s *Service) UpdateGLSetup(ctx context.Context, u GLSetupUpdate, ip string) (out GLSetup, err error) {
	if err = u.Validate(); err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		before, e := glSetupGet(ctx, tx, u.ID, true)
		if e != nil {
			return e
		}
		if e = run.InScope(ctx, before.CompanyID, before.Division); e != nil {
			return e
		}
		if e = glCheckNoFinal(ctx, tx, before, before.ValidFrom, glRangeEnd(before.ValidTo)); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE payroll.pyr_gl_setup SET pgs_account_main = $2, pgs_account_sub = NULLIF($3,''),
  pgs_sub_from_employee = $4, pgs_drcr = $5, pgs_description = NULLIF($6,'') WHERE pgs_id = $1`,
			u.ID, u.AccountMain, u.AccountSub, u.SubFromEmployee, u.DrCr, u.Description); e != nil {
			return glWriteErr(e)
		}
		after, e := glSetupGet(ctx, tx, u.ID, false)
		if e != nil {
			return e
		}
		out = after
		return s.glSetupAudit(ctx, tx, glActUpdate, &before, after, ip)
	})
	return out, err
}

// CloseGLSetup sets (or moves) valid_to, which must be a valid yymm >= valid_from. Moving it must not make the row
// overlap another one of the same key (CONFLICT) and must not touch months that already have a FINAL export (CONFLICT).
// The same valid_to again is a no-op (no audit row). There is no physical delete.
func (s *Service) CloseGLSetup(ctx context.Context, id int64, validTo int, ip string) (out GLSetup, err error) {
	switch {
	case id <= 0:
		return out, glValidation("id", "id wajib diisi")
	case !glValidYYMM(validTo):
		return out, glValidation("valid_to", "valid_to harus yymm yang valid (mis. 202610)")
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		before, e := glSetupGet(ctx, tx, id, true)
		if e != nil {
			return e
		}
		if e = run.InScope(ctx, before.CompanyID, before.Division); e != nil {
			return e
		}
		if validTo < before.ValidFrom {
			return glValidation("valid_to", "valid_to harus >= valid_from")
		}
		if before.ValidTo == validTo {
			out = before
			return nil
		}
		if e = glLock(ctx, tx, before); e != nil {
			return e
		}
		changed := before
		changed.ValidTo = validTo
		if e = glCheckOverlap(ctx, tx, changed, before.ID); e != nil {
			return e
		}
		// Months whose coverage changes: (min(old,new), max(old,new)].
		oldEnd, newEnd := glRangeEnd(before.ValidTo), validTo
		lo, hi := min(oldEnd, newEnd)+1, max(oldEnd, newEnd)
		if e = glCheckNoFinal(ctx, tx, before, lo, hi); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE payroll.pyr_gl_setup SET pgs_valid_to = $2 WHERE pgs_id = $1`, id, validTo); e != nil {
			return glWriteErr(e)
		}
		after, e := glSetupGet(ctx, tx, id, false)
		if e != nil {
			return e
		}
		out = after
		return s.glSetupAudit(ctx, tx, glActClose, &before, after, ip)
	})
	return out, err
}
