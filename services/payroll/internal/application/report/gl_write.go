package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// GL group map and FX rate writes (D-98 (4)(5), D-100, T133). Direct writes, one audit row per effective mutation with
// before/after; an identical repeat is a no-op (no write, no audit row).
//
// Group map: the key of a row is (company, division, level, dept_code) with an empty dept_code = the all-departments row
// (pggm_dept_code IS NULL, unique index uix_pggm_level_dept coalesces it to '*'). Put upserts on that key; Delete removes
// exactly that row and never touches the rows of other departments (D-100). The literal '*' is refused as a dept_code
// because it would collide with the NULL row.
//
// FX rate: pyr_fx_rate is global; rate is a decimal string (<= 12 integer and <= 12 fraction digits = numeric(24,12)),
// stored in full, never rounded and never parsed as float. A BOOK rate is refused (CONFLICT) when a FINAL GL export
// already exists for the month of rate_date, because the Orion journal must stay reproducible. There is no delete.

const (
	glMapEntity = "pyr_gl_group_map"
	fxEntity    = "pyr_fx_rate"
	glActPut    = "CREATE"
	glActMapUpd = "UPDATE"
	glActDelete = "DELETE"
	fxActCreate = "CREATE"
	fxActUpdate = "UPDATE"
	keyFxYYMM   = "yymm"
	glDeptAll   = "*" // coalesce stand-in of the NULL dept_code in uix_pggm_level_dept
)

var fxRateRe = regexp.MustCompile(`^\d{1,12}(\.\d{1,12})?$`)
var fxCCYRe = regexp.MustCompile(`^[A-Z]{3}$`)

// GLGroupMapKey addresses one group-map row. DeptCode "" = the all-departments row.
type GLGroupMapKey struct {
	CompanyID int16
	Division  string
	Level     string
	DeptCode  string
}

// Validate checks the key (the same rules as the proto; "*" is refused because it is the NULL stand-in of the unique index).
func (k GLGroupMapKey) Validate() error {
	if k.CompanyID <= 0 {
		return glValidation("company_id", "company_id wajib diisi")
	}
	if err := glBadLen("division", k.Division, 1, 30); err != nil {
		return err
	}
	if err := glBadLen("level", k.Level, 1, 50); err != nil {
		return err
	}
	if err := glBadLen("dept_code", k.DeptCode, 0, 10); err != nil {
		return err
	}
	if k.DeptCode == glDeptAll {
		return glValidation("dept_code", "dept_code '*' tidak boleh (kosongkan untuk baris semua dept)")
	}
	return nil
}

func (k GLGroupMapKey) entityKey() string {
	return fmt.Sprintf("%d|%s|%s|%s", k.CompanyID, k.Division, k.Level, k.DeptCode)
}

// GLGroupMapInput is a Put: the key plus the GL group it maps to.
type GLGroupMapInput struct {
	GLGroupMapKey
	GLGroup string
}

// Validate checks the key and gl_group (the same rules as the proto).
func (in GLGroupMapInput) Validate() error {
	if err := in.GLGroupMapKey.Validate(); err != nil {
		return err
	}
	return glBadLen("gl_group", in.GLGroup, 1, 50)
}

const glMapSelectSQL = `SELECT pggm_company_id, pggm_division, pggm_level, pggm_gl_group, COALESCE(pggm_dept_code,'')
FROM payroll.pyr_gl_group_map
WHERE pggm_company_id = $1 AND pggm_division = $2 AND pggm_level = $3 AND COALESCE(pggm_dept_code,'*') = COALESCE(NULLIF($4,''),'*')`

func scanGLMap(row interface{ Scan(...any) error }) (g GLGroupMap, err error) {
	err = row.Scan(&g.CompanyID, &g.Division, &g.Level, &g.GLGroup, &g.DeptCode)
	return g, err
}

func glMapLock(ctx context.Context, tx *sql.Tx, k GLGroupMapKey) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.gl_group_map'), hashtext($1))`, k.entityKey()); err != nil {
		return fmt.Errorf("lock gl group map: %w", err)
	}
	return nil
}

// glMapGet reads the row of the key (RLS hides rows outside the caller's scope); ok is false when there is none.
func glMapGet(ctx context.Context, tx *sql.Tx, k GLGroupMapKey) (g GLGroupMap, ok bool, err error) {
	g, err = scanGLMap(tx.QueryRowContext(ctx, glMapSelectSQL+` FOR UPDATE`, k.CompanyID, k.Division, k.Level, k.DeptCode))
	if errors.Is(err, sql.ErrNoRows) {
		return g, false, nil
	}
	if err != nil {
		return g, false, fmt.Errorf("read gl group map: %w", err)
	}
	return g, true, nil
}

func (s *Service) glMapAudit(ctx context.Context, tx *sql.Tx, action string, before, after *GLGroupMap, ip string) error {
	ref := after
	if ref == nil {
		ref = before
	}
	e := audit.Entry{CompanyID: ref.CompanyID, Division: ref.Division, Action: action, Entity: glMapEntity,
		EntityKey: GLGroupMapKey{ref.CompanyID, ref.Division, ref.Level, ref.DeptCode}.entityKey(), IP: ip}
	if before != nil {
		e.Before = *before
	}
	if after != nil {
		e.After = *after
	}
	if err := s.Audit.Write(ctx, tx, e); err != nil {
		return fmt.Errorf("audit gl group map: %w", err)
	}
	return nil
}

// PutGLGroupMap upserts the row of (company, division, level, dept_code). The company/division must be in the caller's
// scope. The audit row is CREATE (after only) or UPDATE (before/after); putting the same gl_group again is a no-op.
func (s *Service) PutGLGroupMap(ctx context.Context, in GLGroupMapInput, ip string) (out GLGroupMap, err error) {
	if err = in.Validate(); err != nil {
		return out, err
	}
	if err = run.InScope(ctx, in.CompanyID, in.Division); err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if e := glMapLock(ctx, tx, in.GLGroupMapKey); e != nil {
			return e
		}
		before, existed, e := glMapGet(ctx, tx, in.GLGroupMapKey)
		if e != nil {
			return e
		}
		if existed && before.GLGroup == in.GLGroup {
			out = before
			return nil
		}
		if existed {
			_, e = tx.ExecContext(ctx, `UPDATE payroll.pyr_gl_group_map SET pggm_gl_group = $5
WHERE pggm_company_id = $1 AND pggm_division = $2 AND pggm_level = $3 AND COALESCE(pggm_dept_code,'*') = COALESCE(NULLIF($4,''),'*')`,
				in.CompanyID, in.Division, in.Level, in.DeptCode, in.GLGroup)
		} else {
			_, e = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group, pggm_dept_code)
VALUES ($1,$2,$3,$4,NULLIF($5,''))`, in.CompanyID, in.Division, in.Level, in.GLGroup, in.DeptCode)
		}
		if e != nil {
			return glWriteErr(e)
		}
		after, _, e := glMapGet(ctx, tx, in.GLGroupMapKey)
		if e != nil {
			return e
		}
		out = after
		if existed {
			return s.glMapAudit(ctx, tx, glActMapUpd, &before, &after, ip)
		}
		return s.glMapAudit(ctx, tx, glActPut, nil, &after, ip)
	})
	return out, err
}

// DeleteGLGroupMap physically deletes exactly the row of the key and returns it; NOT_FOUND when there is none (rows of
// other departments are never touched, D-100). The effect shows up as GL_UNMAPPED in the next preview/export.
func (s *Service) DeleteGLGroupMap(ctx context.Context, k GLGroupMapKey, ip string) (out GLGroupMap, err error) {
	if err = k.Validate(); err != nil {
		return out, err
	}
	if err = run.InScope(ctx, k.CompanyID, k.Division); err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if e := glMapLock(ctx, tx, k); e != nil {
			return e
		}
		before, existed, e := glMapGet(ctx, tx, k)
		if e != nil {
			return e
		}
		if !existed {
			return apperr.New(apperr.CodeNotFound, "group map tidak ditemukan",
				map[string]string{"level": k.Level, "dept_code": k.DeptCode})
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM payroll.pyr_gl_group_map
WHERE pggm_company_id = $1 AND pggm_division = $2 AND pggm_level = $3 AND COALESCE(pggm_dept_code,'*') = COALESCE(NULLIF($4,''),'*')`,
			k.CompanyID, k.Division, k.Level, k.DeptCode); e != nil {
			return fmt.Errorf("delete gl group map: %w", e)
		}
		out = before
		return s.glMapAudit(ctx, tx, glActDelete, &before, nil, ip)
	})
	return out, err
}

// validateWrite checks an UpsertFxRate input (the same rules as the proto) and returns the rate as a decimal.
func (r FxRate) validateWrite() (decimal.Decimal, error) {
	if _, err := time.Parse(fxDateLayout, r.RateDate); err != nil {
		return decimal.Zero, glValidation("rate_date", "rate_date harus YYYY-MM-DD")
	}
	if !fxCCYRe.MatchString(r.FromCCY) {
		return decimal.Zero, glValidation("from_ccy", "from_ccy harus 3 huruf kapital")
	}
	if !fxCCYRe.MatchString(r.ToCCY) {
		return decimal.Zero, glValidation("to_ccy", "to_ccy harus 3 huruf kapital")
	}
	if r.RateType == "" || !fxRateType(r.RateType) {
		return decimal.Zero, glValidation("rate_type", "rate_type harus TAX, BOOK atau PAY")
	}
	if err := glBadLen("source", r.Source, 1, 30); err != nil {
		return decimal.Zero, err
	}
	if !fxRateRe.MatchString(r.Rate) {
		return decimal.Zero, glValidation("rate", "rate harus string desimal (maks 12 digit bulat dan 12 desimal)")
	}
	d, err := decimal.NewFromString(r.Rate)
	if err != nil || !d.IsPositive() {
		return decimal.Zero, glValidation("rate", "rate harus > 0")
	}
	return d, nil
}

const fxSelectSQL = `SELECT pfr_rate_date::text, pfr_from_ccy::text, pfr_to_ccy::text, pfr_rate_type, pfr_rate::text, pfr_source
FROM payroll.pyr_fx_rate WHERE pfr_rate_date = $1::date AND pfr_from_ccy = $2 AND pfr_to_ccy = $3 AND pfr_rate_type = $4`

func fxGet(ctx context.Context, tx *sql.Tx, r FxRate, forUpdate bool) (out FxRate, ok bool, err error) {
	q := fxSelectSQL
	if forUpdate {
		q += ` FOR UPDATE`
	}
	err = tx.QueryRowContext(ctx, q, r.RateDate, r.FromCCY, r.ToCCY, r.RateType).Scan(&out.RateDate, &out.FromCCY, &out.ToCCY, &out.RateType, &out.Rate, &out.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, fmt.Errorf("read fx rate: %w", err)
	}
	d, e := decimal.NewFromString(out.Rate)
	if e != nil {
		return out, false, fmt.Errorf("parse fx rate: %w", e)
	}
	out.Rate = d.String() // full stored precision, trailing zeros of numeric(24,12) trimmed (same as ListFxRates)
	return out, true, nil
}

// fxCheckNoFinal refuses a BOOK rate change in a month that already has a FINAL GL export of any company, division or
// journal type (VOID and PREVIEW do not count): loadBookRate picks the BOOK rate by the month of rate_date, and pyr_fx_rate
// is global. pyr_gl_export/pyr_run are under RLS, so the check goes through payroll.fn_gl_final_exists (SECURITY DEFINER,
// returns only a boolean, D-101) instead of a table read that would only see the caller's own scope.
func fxCheckNoFinal(ctx context.Context, tx *sql.Tx, rateDate string) error {
	t, err := time.Parse(fxDateLayout, rateDate)
	if err != nil {
		return glValidation("rate_date", "rate_date harus YYYY-MM-DD")
	}
	yymm := t.Year()*100 + int(t.Month())
	var final bool
	if err = tx.QueryRowContext(ctx, `SELECT payroll.fn_gl_final_exists($1::int)`, yymm).Scan(&final); err != nil {
		return fmt.Errorf("check fx final export: %w", err)
	}
	if final {
		return apperr.New(apperr.CodeConflict, "kurs BOOK dipakai jurnal FINAL yang sudah diekspor (periode "+strconv.Itoa(yymm)+"); tidak boleh diubah",
			map[string]string{keyFxYYMM: strconv.Itoa(yymm)})
	}
	return nil
}

// glAuditCompany is the company a global (company-less) mutation is audited under: the first company of the caller's
// scope (pattern auditCompany in application/master). A caller without scope is refused (RLS would reject the row).
func glAuditCompany(ctx context.Context) (int16, error) {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return 0, scope.ErrNoIdentity
	}
	if len(id.Scopes) == 0 {
		return 0, apperr.DivisionForbidden(0, "")
	}
	return id.Scopes[0].CompanyID(), nil
}

// UpsertFxRate inserts or replaces the rate of (rate_date, from_ccy, to_ccy, rate_type); created_by/created_at then
// describe the latest writer (the history is in the audit rows). The same rate and source again is a no-op. The audit row
// carries before/after with the rate as a string (never a float).
func (s *Service) UpsertFxRate(ctx context.Context, in FxRate, ip string) (out FxRate, err error) {
	d, err := in.validateWrite()
	if err != nil {
		return out, err
	}
	id, ok := scope.FromContext(ctx)
	if !ok || id.UserID == "" {
		return out, ErrNoActor
	}
	auditCo, err := glAuditCompany(ctx)
	if err != nil {
		return out, err
	}
	in.Rate = d.String()
	key := strings.Join([]string{in.RateDate, in.FromCCY, in.ToCCY, in.RateType}, glCursorSep)
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.fx_rate'), hashtext($1))`, key); e != nil {
			return fmt.Errorf("lock fx rate: %w", e)
		}
		var e error
		out, e = s.fxUpsertTx(ctx, tx, in, key, id.UserID, auditCo, ip)
		return e
	})
	return out, err
}

// fxUpsertTx is the body of UpsertFxRate inside the locked transaction.
func (s *Service) fxUpsertTx(ctx context.Context, tx *sql.Tx, in FxRate, key, actor string, auditCo int16, ip string) (FxRate, error) {
	before, existed, err := fxGet(ctx, tx, in, true)
	if err != nil {
		return FxRate{}, err
	}
	if existed && before.Rate == in.Rate && before.Source == in.Source {
		return before, nil
	}
	if in.RateType == "BOOK" {
		if err = fxCheckNoFinal(ctx, tx, in.RateDate); err != nil {
			return FxRate{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_fx_rate (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type, pfr_rate, pfr_source, created_by)
VALUES ($1::date,$2,$3,$4,$5::numeric,$6,$7)
ON CONFLICT (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type)
DO UPDATE SET pfr_rate = EXCLUDED.pfr_rate, pfr_source = EXCLUDED.pfr_source, created_by = EXCLUDED.created_by, created_at = now()`,
		in.RateDate, in.FromCCY, in.ToCCY, in.RateType, in.Rate, in.Source, actor); err != nil {
		return FxRate{}, glWriteErr(err)
	}
	after, _, err := fxGet(ctx, tx, in, false)
	if err != nil {
		return FxRate{}, err
	}
	ent := audit.Entry{CompanyID: auditCo, Action: fxActCreate, Entity: fxEntity, EntityKey: key, After: after, IP: ip}
	if existed {
		ent.Action, ent.Before = fxActUpdate, before
	}
	if err = s.Audit.Write(ctx, tx, ent); err != nil {
		return FxRate{}, fmt.Errorf("audit fx rate: %w", err)
	}
	return after, nil
}
