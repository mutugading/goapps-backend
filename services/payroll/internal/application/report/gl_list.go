package report

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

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

// FxRateFilter filters ListFxRates (D-97 (5)). pyr_fx_rate is global (no company, no RLS): the caller only needs an
// identity. Empty strings mean no filter; dates are YYYY-MM-DD, inclusive.
type FxRateFilter struct {
	FromCCY  string
	ToCCY    string
	RateType string
	DateFrom string
	DateTo   string
	Limit    int
	Cursor   string
}

// FxRate is one pyr_fx_rate row; Rate keeps the full stored precision (numeric(24,12)), never rounded.
type FxRate struct {
	RateDate string
	FromCCY  string
	ToCCY    string
	RateType string
	Rate     string
	Source   string
}

const fxDateLayout = "2006-01-02"

func fxDate(field, v string) error {
	if v == "" {
		return nil
	}
	if _, err := time.Parse(fxDateLayout, v); err != nil {
		return glValidation(field, field+" harus YYYY-MM-DD")
	}
	return nil
}

func fxCCY(field, v string) error {
	if v == "" || (len(v) == 3 && strings.ToUpper(v) == v) {
		return nil
	}
	return glValidation(field, field+" harus 3 huruf kapital")
}

func fxRateType(v string) bool { return v == "" || v == "TAX" || v == "BOOK" || v == "PAY" }

func (f FxRateFilter) validate() error {
	if err := fxCCY("from_ccy", f.FromCCY); err != nil {
		return err
	}
	if err := fxCCY("to_ccy", f.ToCCY); err != nil {
		return err
	}
	if !fxRateType(f.RateType) {
		return glValidation("rate_type", "rate_type harus TAX, BOOK, atau PAY")
	}
	if err := fxDate("date_from", f.DateFrom); err != nil {
		return err
	}
	if err := fxDate("date_to", f.DateTo); err != nil {
		return err
	}
	if f.DateFrom != "" && f.DateTo != "" && f.DateFrom > f.DateTo {
		return glValidation("date_from", "date_from tidak boleh setelah date_to")
	}
	if f.Limit < 0 || f.Limit > glMaxLimit {
		return glValidation("limit", "limit harus 0..200")
	}
	return nil
}

// fxCursor encodes the primary key of the last rate as "date|from|to|type".
func fxCursor(r FxRate) string {
	return strings.Join([]string{r.RateDate, r.FromCCY, r.ToCCY, r.RateType}, glCursorSep)
}

func parseFxCursor(c string) (date, from, to, typ string, err error) {
	p := strings.Split(c, glCursorSep)
	if len(p) != 4 || fxDate("cursor", p[0]) != nil || p[0] == "" || len(p[1]) != 3 || len(p[2]) != 3 || !fxRateType(p[3]) || p[3] == "" {
		return "", "", "", "", glValidation("cursor", "cursor tidak valid")
	}
	return p[0], p[1], p[2], p[3], nil
}

const glFxListSQL = `SELECT pfr_rate_date::text, pfr_from_ccy::text, pfr_to_ccy::text, pfr_rate_type, pfr_rate::text, pfr_source
FROM payroll.pyr_fx_rate
WHERE ($1::text = '' OR pfr_from_ccy = $1::text) AND ($2::text = '' OR pfr_to_ccy = $2::text) AND ($3::text = '' OR pfr_rate_type = $3::text)
  AND ($4::text = '' OR pfr_rate_date >= $4::date) AND ($5::text = '' OR pfr_rate_date <= $5::date)
  AND ($6::boolean = false OR (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type)
       < ($7::date, $8::bpchar, $9::bpchar, $10::text))
ORDER BY pfr_rate_date DESC, pfr_from_ccy DESC, pfr_to_ccy DESC, pfr_rate_type DESC LIMIT $11`

// ListFxRates lists the global FX rates, newest rate_date first (keyset cursor = the last primary key). next is empty on
// the last page.
func (s *Service) ListFxRates(ctx context.Context, f FxRateFilter) (out []FxRate, next string, err error) {
	if _, ok := scope.FromContext(ctx); !ok {
		return nil, "", scope.ErrNoIdentity
	}
	if err = f.validate(); err != nil {
		return nil, "", err
	}
	limit := f.Limit
	if limit == 0 {
		limit = glDefaultLimit
	}
	var date, from, to, typ string
	if f.Cursor != "" {
		if date, from, to, typ, err = parseFxCursor(f.Cursor); err != nil {
			return nil, "", err
		}
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, glFxListSQL, f.FromCCY, f.ToCCY, f.RateType, f.DateFrom, f.DateTo, f.Cursor != "", cursorDate(date), from, to, typ, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			var r FxRate
			if e = rows.Scan(&r.RateDate, &r.FromCCY, &r.ToCCY, &r.RateType, &r.Rate, &r.Source); e != nil {
				return e
			}
			d, e := decimal.NewFromString(r.Rate)
			if e != nil {
				return e
			}
			r.Rate = d.String()
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		next = fxCursor(out[len(out)-1])
	}
	return out, next, nil
}

// cursorDate keeps the unused cursor date parameter NULL (an empty string is not a date).
func cursorDate(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// GLExportFilter filters ListGLExports (D-97 (5)). CompanyID 0 = every company in the caller's scope; a company given
// must be in scope, and so must a division given together with it. Status is the pge_status (PREVIEW, FINAL, VOID).
type GLExportFilter struct {
	CompanyID int16
	Division  string
	YYMM      int
	Status    string
	Limit     int
	Cursor    string
}

// GLExport is one pyr_gl_export row joined with its run (company, yymm, division). Totals are 2-decimal strings.
type GLExport struct {
	ID          int64
	RunID       int64
	CompanyID   int16
	YYMM        int
	Division    string
	JournalType string
	Status      string
	RowCount    int
	TotalDebit  string
	TotalCredit string
	FileSHA256  string
	GeneratedBy string
	GeneratedAt string // RFC 3339, UTC
}

const glExportListSQL = `SELECT x.pge_id, x.pge_run_id, r.pr_company_id, r.pr_yymm, r.pr_division, x.pge_journal_type, x.pge_status,
  COALESCE(x.pge_row_count,0), COALESCE(x.pge_total_debit,0)::text, COALESCE(x.pge_total_credit,0)::text,
  COALESCE(x.pge_file_sha256,''), x.pge_generated_by, x.pge_generated_at
FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
WHERE r.pr_company_id = ANY(string_to_array($1,',')::smallint[])
  AND ($2 = '' OR r.pr_division = $2) AND ($3::int = 0 OR r.pr_yymm = $3::int) AND ($4 = '' OR x.pge_status = $4)
  AND ($5::boolean = false OR (x.pge_generated_at, x.pge_id) < ($6::timestamptz, $7::bigint))
ORDER BY x.pge_generated_at DESC, x.pge_id DESC LIMIT $8`

func (f GLExportFilter) validate() error {
	switch {
	case f.YYMM < 0 || f.YYMM > 999912:
		return glValidation("yymm", "yymm tidak valid")
	case f.Status != "" && f.Status != "PREVIEW" && f.Status != "FINAL" && f.Status != "VOID":
		return glValidation("status", "status harus PREVIEW, FINAL, atau VOID")
	}
	return nil
}

// glExportCompanies resolves the companies a ListGLExports call may read: the one asked for (checked against the scope)
// or all the caller holds scope in.
func glExportCompanies(ctx context.Context, f GLExportFilter) (string, int, error) {
	if f.CompanyID > 0 {
		limit, err := glListScope(ctx, f.CompanyID, f.Division, f.Limit)
		return strconv.Itoa(int(f.CompanyID)), limit, err
	}
	id, ok := scope.FromContext(ctx)
	switch {
	case !ok:
		return "", 0, scope.ErrNoIdentity
	case f.CompanyID < 0:
		return "", 0, glValidation("company_id", "company_id tidak valid")
	case f.Limit < 0 || f.Limit > glMaxLimit:
		return "", 0, glValidation("limit", "limit harus 0..200")
	}
	limit := f.Limit
	if limit == 0 {
		limit = glDefaultLimit
	}
	var cs []string
	seen := map[int16]bool{}
	for _, sc := range id.Scopes {
		if !seen[sc.CompanyID()] {
			seen[sc.CompanyID()] = true
			cs = append(cs, strconv.Itoa(int(sc.CompanyID())))
		}
	}
	return strings.Join(cs, ","), limit, nil
}

// glExportCursor encodes the last (generated_at, id) as "unix-microseconds|id".
func glExportCursor(e GLExport, at time.Time) string {
	return strconv.FormatInt(at.UnixMicro(), 10) + glCursorSep + strconv.FormatInt(e.ID, 10)
}

func parseGLExportCursor(c string) (at time.Time, id int64, err error) {
	us, rest, found := strings.Cut(c, glCursorSep)
	if !found {
		return at, 0, glValidation("cursor", "cursor tidak valid")
	}
	micro, e1 := strconv.ParseInt(us, 10, 64)
	id, e2 := strconv.ParseInt(rest, 10, 64)
	if e1 != nil || e2 != nil || id < 0 {
		return at, 0, glValidation("cursor", "cursor tidak valid")
	}
	return time.UnixMicro(micro).UTC(), id, nil
}

// ListGLExports lists the export history (newest generated_at first, keyset cursor (generated_at, id)). pyr_gl_export has
// RLS through its run, on top of the company check here. next is empty on the last page.
func (s *Service) ListGLExports(ctx context.Context, f GLExportFilter) (out []GLExport, next string, err error) {
	companies, limit, err := glExportCompanies(ctx, f)
	if err != nil {
		return nil, "", err
	}
	if err = f.validate(); err != nil {
		return nil, "", err
	}
	var after time.Time
	var afterID int64
	if f.Cursor != "" {
		if after, afterID, err = parseGLExportCursor(f.Cursor); err != nil {
			return nil, "", err
		}
	}
	var lastAt time.Time
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, glExportListSQL, companies, f.Division, f.YYMM, f.Status, f.Cursor != "", after, afterID, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			x, at, e := scanGLExport(rows)
			if e != nil {
				return e
			}
			out = append(out, x)
			if len(out) == limit {
				lastAt = at
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		next = glExportCursor(out[len(out)-1], lastAt)
	}
	return out, next, nil
}

// scanGLExport reads one export row; the totals become 2-decimal strings and generated_at is returned in UTC.
func scanGLExport(rows *sql.Rows) (x GLExport, at time.Time, err error) {
	var debit, credit string
	if err = rows.Scan(&x.ID, &x.RunID, &x.CompanyID, &x.YYMM, &x.Division, &x.JournalType, &x.Status, &x.RowCount,
		&debit, &credit, &x.FileSHA256, &x.GeneratedBy, &at); err != nil {
		return x, at, err
	}
	if x.TotalDebit, err = fixed2(debit); err != nil {
		return x, at, err
	}
	if x.TotalCredit, err = fixed2(credit); err != nil {
		return x, at, err
	}
	at = at.UTC()
	x.GeneratedAt = at.Format(time.RFC3339Nano)
	return x, at, nil
}

func fixed2(s string) (string, error) {
	d, err := decimal.NewFromString(s)
	if err != nil {
		return "", err
	}
	return d.StringFixed(2), nil
}
