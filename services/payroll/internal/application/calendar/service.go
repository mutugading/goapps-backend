package calendar

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Holiday calendar writes and the work-days preview (D-116 (1)(2), T207).
//
// One calendar per company (pyr_holiday, unique company + date), shared by every division. Writes are direct, one audit
// row per effective mutation with before/after (entity pyr_holiday, key = holiday id, division NULL); repeating an
// identical update is a no-op (no write, no audit row). A mutation that touches a date inside an APPROVED/CLOSED period
// of the company is refused by trigger fn_guard_holiday (P0001, SECURITY DEFINER so it sees every division); it is mapped
// to PERIOD_CLOSED here. A date that already exists in the company is CONFLICT.

const (
	entity      = "pyr_holiday"
	actCreate   = "CREATE"
	actUpdate   = "UPDATE"
	actDelete   = "DELETE"
	dateLayout  = time.DateOnly
	statusHol   = "HOLIDAY"
	uniqueDate  = "uq_pyr_holiday_company_date"
	guardFunc   = "fn_guard_holiday"
	pgRaise     = "P0001"
	maxDescrLen = 100
	minYear     = 1900
)

// TxRunner opens a transaction that carries the caller's scope (postgres.DB). Declared here instead of importing
// application/run, which imports this package.
type TxRunner interface {
	ScopedTx(ctx context.Context, fn func(tx *sql.Tx) error) error
}

// Service reads and writes the company holiday calendar.
type Service struct {
	DB    TxRunner
	Audit audit.Writer
	Rules RuleResolver // the rule set a run would use (GetWorkdays); run.Service
}

// RuleResolver picks the rule set a run of (company, division, yymm) would use: the ACTIVE engine run's, otherwise the
// ACTIVE one effective for yymm; RULE_INCOMPLETE when there is none (run.Service.ResolveRuleSet).
type RuleResolver interface {
	ResolveRuleSet(ctx context.Context, companyID int16, division string, yymm int) (int, error)
}

// WithRules wires the rule set resolver used by GetWorkdays; without it GetWorkdays answers INTERNAL.
func (s *Service) WithRules(r RuleResolver) *Service {
	s.Rules = r
	return s
}

// NewService creates a Service.
func NewService(db TxRunner, w audit.Writer) *Service { return &Service{DB: db, Audit: w} }

// Holiday is one pyr_holiday row. Date is YYYY-MM-DD.
type Holiday struct {
	ID        int64
	CompanyID int16
	Date      string
	Descr     string
	Status    string
	Year      int
}

// Input is the editable content of a holiday. Status "" = HOLIDAY.
type Input struct {
	Date   string
	Descr  string
	Status string
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// normalize validates in (the same rules as the proto) and returns it with the status filled in and the year.
func (in Input) normalize() (Input, int, error) {
	d, err := time.Parse(dateLayout, in.Date)
	if err != nil || d.Year() < minYear {
		return in, 0, validation("date", "date harus YYYY-MM-DD, tahun >= 1900")
	}
	if utf8.RuneCountInString(in.Descr) > maxDescrLen {
		return in, 0, validation("descr", fmt.Sprintf("descr maksimal %d karakter", maxDescrLen))
	}
	switch in.Status {
	case "":
		in.Status = statusHol
	case statusHol:
	default:
		return in, 0, validation("status", "status harus kosong atau HOLIDAY")
	}
	return in, d.Year(), nil
}

// inCompany requires a scope on any division of the company (the calendar is company wide; RLS p_scope checks the same).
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

const holidayCols = `phd_id, phd_company_id, phd_date::text, COALESCE(phd_descr,''), COALESCE(phd_status,''), COALESCE(phd_year, 0)`

func scanHoliday(row interface{ Scan(...any) error }) (h Holiday, err error) {
	err = row.Scan(&h.ID, &h.CompanyID, &h.Date, &h.Descr, &h.Status, &h.Year)
	return h, err
}

// writeErr maps what the guard trigger and the unique key raise to API errors.
func writeErr(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	switch {
	case pe.Code == pgRaise && strings.Contains(pe.Where, guardFunc):
		return apperr.New(apperr.CodePeriodClosed, pe.Message, nil)
	case pe.Code == "23505" && pe.ConstraintName == uniqueDate:
		return apperr.New(apperr.CodeConflict, "tanggal libur sudah ada di company ini", nil)
	}
	return err
}

func (s *Service) audit(ctx context.Context, tx *sql.Tx, action string, before, after *Holiday, ip string) error {
	ref := after
	if ref == nil {
		ref = before
	}
	e := audit.Entry{CompanyID: ref.CompanyID, Action: action, Entity: entity, EntityKey: strconv.FormatInt(ref.ID, 10), IP: ip}
	if before != nil {
		e.Before = *before
	}
	if after != nil {
		e.After = *after
	}
	if err := s.Audit.Write(ctx, tx, e); err != nil {
		return fmt.Errorf("audit holiday: %w", err)
	}
	return nil
}

// ListHolidays returns the holidays of the company whose date is in year, ascending by date. The caller needs a scope in
// the company.
func (s *Service) ListHolidays(ctx context.Context, companyID int16, year int) (out []Holiday, err error) {
	if companyID <= 0 {
		return nil, validation("company_id", "company_id wajib diisi")
	}
	if year < 1900 || year > 9999 {
		return nil, validation("year", "year harus 1900..9999")
	}
	if err = inCompany(ctx, companyID); err != nil {
		return nil, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, e := tx.QueryContext(ctx, `SELECT `+holidayCols+` FROM payroll.pyr_holiday
WHERE phd_company_id = $1 AND phd_date >= make_date($2, 1, 1) AND phd_date < make_date($2 + 1, 1, 1) ORDER BY phd_date, phd_id`, companyID, year)
		if e != nil {
			return fmt.Errorf("list holidays: %w", e)
		}
		defer rows.Close() //nolint:errcheck // read only
		for rows.Next() {
			h, e := scanHoliday(rows)
			if e != nil {
				return fmt.Errorf("scan holiday: %w", e)
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

func holidayByDate(ctx context.Context, tx *sql.Tx, companyID int16, date string) (id int64, ok bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT phd_id FROM payroll.pyr_holiday WHERE phd_company_id = $1 AND phd_date = $2::date`, companyID, date).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("find holiday by date: %w", err)
	}
	return id, true, nil
}

func conflictDate(date string) error {
	return apperr.New(apperr.CodeConflict, "tanggal libur sudah ada di company ini", map[string]string{"date": date})
}

// CreateHoliday adds a holiday to the calendar of the company.
func (s *Service) CreateHoliday(ctx context.Context, companyID int16, in Input, ip string) (out Holiday, err error) {
	if companyID <= 0 {
		return out, validation("company_id", "company_id wajib diisi")
	}
	in, year, err := in.normalize()
	if err != nil {
		return out, err
	}
	if err = inCompany(ctx, companyID); err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if _, found, e := holidayByDate(ctx, tx, companyID, in.Date); e != nil {
			return e
		} else if found {
			return conflictDate(in.Date)
		}
		row := tx.QueryRowContext(ctx, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_status, phd_year)
VALUES ($1, $2::date, NULLIF($3,''), $4, $5) RETURNING `+holidayCols, companyID, in.Date, in.Descr, in.Status, year)
		h, e := scanHoliday(row)
		if e != nil {
			return writeErr(e)
		}
		out = h
		return s.audit(ctx, tx, actCreate, nil, &h, ip)
	})
	return out, err
}

// getForUpdate reads the holiday id (RLS hides other companies' rows); NOT_FOUND when there is none.
func getForUpdate(ctx context.Context, tx *sql.Tx, id int64) (Holiday, error) {
	h, err := scanHoliday(tx.QueryRowContext(ctx, `SELECT `+holidayCols+` FROM payroll.pyr_holiday WHERE phd_id = $1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return h, apperr.New(apperr.CodeNotFound, "hari libur tidak ditemukan", map[string]string{"id": strconv.FormatInt(id, 10)})
	}
	if err != nil {
		return h, fmt.Errorf("read holiday: %w", err)
	}
	return h, nil
}

// UpdateHoliday replaces date, descr and status of the holiday id. Identical content is a no-op.
func (s *Service) UpdateHoliday(ctx context.Context, id int64, in Input, ip string) (out Holiday, err error) {
	if id <= 0 {
		return out, validation("id", "id wajib diisi")
	}
	in, year, err := in.normalize()
	if err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		before, e := getForUpdate(ctx, tx, id)
		if e != nil {
			return e
		}
		if before.Date == in.Date && before.Descr == in.Descr && before.Status == in.Status {
			out = before
			return nil
		}
		if other, found, e2 := holidayByDate(ctx, tx, before.CompanyID, in.Date); e2 != nil {
			return e2
		} else if found && other != id {
			return conflictDate(in.Date)
		}
		row := tx.QueryRowContext(ctx, `UPDATE payroll.pyr_holiday SET phd_date = $2::date, phd_descr = NULLIF($3,''), phd_status = $4, phd_year = $5
WHERE phd_id = $1 RETURNING `+holidayCols, id, in.Date, in.Descr, in.Status, year)
		after, e := scanHoliday(row)
		if e != nil {
			return writeErr(e)
		}
		out = after
		return s.audit(ctx, tx, actUpdate, &before, &after, ip)
	})
	return out, err
}

// DeleteHoliday physically deletes the holiday id and returns the deleted row; NOT_FOUND when there is none.
func (s *Service) DeleteHoliday(ctx context.Context, id int64, ip string) (out Holiday, err error) {
	if id <= 0 {
		return out, validation("id", "id wajib diisi")
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		before, e := getForUpdate(ctx, tx, id)
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM payroll.pyr_holiday WHERE phd_id = $1`, id); e != nil {
			return writeErr(e)
		}
		out = before
		return s.audit(ctx, tx, actDelete, &before, nil, ip)
	})
	return out, err
}

// Preview is the preview of the work days a run of (company, yymm, division) uses (D-116 (2)(3)).
type Preview struct {
	CompanyID    int16
	YYMM         int
	Division     string
	DateFrom     string // YYYY-MM-DD
	DateTo       string // YYYY-MM-DD
	System       int    // system count of the period
	Workdays     int    // what a run uses; 0 when HasWorkdays is false
	HasWorkdays  bool
	Source       string // SourceAttdDays | SourceCalendar | SourceNull
	AttdDays     int    // value of the pyr_attd_days row, 0 when none
	HolidayDates []string
	RuleSetID    int
	LegacyCompat bool // the rule set the preview used (v1 = true)
}

// GetWorkdays previews the work days of the period with the same code the run loader uses (Load): the period dates come
// from the pyr_period row when there is one, otherwise the default 26..25 window. The rule set is the one a run would
// pick (ResolveRuleSet); without any ACTIVE rule set the answer is RULE_INCOMPLETE, as a run would fail.
func (s *Service) GetWorkdays(ctx context.Context, companyID int16, yymm int, division string) (out Preview, err error) {
	if companyID <= 0 {
		return out, validation("company_id", "company_id wajib diisi")
	}
	if division == "" || len(division) > 30 {
		return out, validation("division", "division wajib diisi (maks 30 karakter)")
	}
	defFrom, defTo, ok := DefaultPeriod(yymm)
	if !ok {
		return out, validation("yymm", "yymm tidak valid")
	}
	if err = inDivision(ctx, companyID, division); err != nil {
		return out, err
	}
	if s.Rules == nil {
		return out, apperr.New(apperr.CodeInternal, "rule set resolver is not configured", nil)
	}
	if out.RuleSetID, err = s.Rules.ResolveRuleSet(ctx, companyID, division, yymm); err != nil {
		return out, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		if e := tx.QueryRowContext(ctx, `SELECT prs_legacy_compat FROM payroll.pyr_rule_set WHERE prs_id = $1`, out.RuleSetID).Scan(&out.LegacyCompat); e != nil {
			return fmt.Errorf("read rule set %d: %w", out.RuleSetID, e)
		}
		r, e := Load(ctx, tx, companyID, division, yymm, defFrom, defTo, out.LegacyCompat)
		if e != nil {
			return e
		}
		out.CompanyID, out.YYMM, out.Division = companyID, yymm, division
		out.DateFrom, out.DateTo = r.From.Format(dateLayout), r.To.Format(dateLayout)
		out.System, out.Workdays, out.HasWorkdays, out.Source = r.System, r.Workdays, r.HasWorkdays, r.Source
		out.AttdDays, out.HolidayDates = r.AttdDays, r.HolidayDates
		return nil
	})
	return out, err
}

// inDivision requires company:division in the caller's scope.
func inDivision(ctx context.Context, companyID int16, division string) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID && sc.Division() == division {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, division)
}
