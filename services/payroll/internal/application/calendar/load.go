package calendar

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
)

// Source of the work days of a period (Result.Source).
const (
	SourceAttdDays = "ATTD_DAYS" // a pyr_attd_days row exists and wins
	SourceCalendar = "CALENDAR"  // the system count (D-116 (2))
	SourceNull     = "NULL"      // rule v1 outside JAKARTA without a row: the run gets no work days (D-45)
)

// Result is what a run (and the preview) derives for one (company, division, yymm): the period window, the company
// holidays inside it, the system count and the work days actually used with their source.
type Result struct {
	From, To     time.Time
	HolidayDates []string // company holidays inside the period, ascending (YYYY-MM-DD)
	System       int      // system count of the period (Workdays)
	AttdDays     int      // value of the pyr_attd_days row, 0 when none
	Workdays     int      // what a run uses; 0 when HasWorkdays is false
	HasWorkdays  bool
	Source       string
}

// DefaultPeriod is the window Commit creates for a new period: the 26th of the previous month to the 25th (UTC dates).
// ok is false for an impossible yymm.
func DefaultPeriod(yymm int) (from, to time.Time, ok bool) {
	y, m := yymm/100, yymm%100
	if y < 1900 || m < 1 || m > 12 {
		return from, to, false
	}
	to = time.Date(y, time.Month(m), 25, 0, 0, 0, 0, time.UTC)
	return to.AddDate(0, -1, 1), to, true
}

// Load reads pyr_attd_days, the period dates and the company holidays in 1 query and decides the work days
// (D-116 (2)(3)); it is the single implementation behind the run loader and the GetWorkdays preview. An existing
// pyr_attd_days row always wins (ETL legacy, recon periods). Without one, rule v1 (legacyCompat) outside JAKARTA
// mirrors legacy C_WORKDAYS: NULL (SOLO never had ATTD_DAYS rows; T8 yields NULL, D-45). JAKARTA and every v2 run use
// the system work days of pp_date_from..pp_date_to minus Sundays and pyr_holiday dates of the company (Workdays).
// Without a pyr_period row yet (dry run of a new period) the dates are defFrom..defTo, those Commit would create.
func Load(ctx context.Context, tx *sql.Tx, companyID int16, division string, yymm int, defFrom, defTo time.Time, legacyCompat bool) (Result, error) {
	var (
		pad  sql.NullInt32
		r    Result
		hols string
	)
	err := tx.QueryRowContext(ctx, `SELECT
  (SELECT pad_days FROM payroll.pyr_attd_days WHERE pad_company_id = $1 AND pad_division = $2 AND pad_yymm = $3),
  d.date_from, d.date_to,
  COALESCE((SELECT string_agg(to_char(h.phd_date, 'YYYY-MM-DD'), ',' ORDER BY h.phd_date) FROM payroll.pyr_holiday h
            WHERE h.phd_company_id = $1 AND h.phd_date BETWEEN d.date_from AND d.date_to), '')
FROM (SELECT COALESCE(p.pp_date_from, $4::date) date_from, COALESCE(p.pp_date_to, $5::date) date_to
      FROM (SELECT 1) one
      LEFT JOIN payroll.pyr_period p ON p.pp_company_id = $1 AND p.pp_division = $2 AND p.pp_yymm = $3) d`,
		companyID, division, yymm, defFrom, defTo).Scan(&pad, &r.From, &r.To, &hols)
	if err != nil {
		return r, fmt.Errorf("load attd days: %w", err)
	}
	holidays, err := parseDates(hols)
	if err != nil {
		return r, fmt.Errorf("load holidays: %w", err)
	}
	if hols != "" {
		r.HolidayDates = strings.Split(hols, ",")
	}
	r.System = Workdays(r.From, r.To, holidays)
	switch {
	case pad.Valid:
		r.AttdDays, r.Workdays, r.HasWorkdays, r.Source = int(pad.Int32), int(pad.Int32), true, SourceAttdDays
	case legacyCompat && !engine.IsJakarta(division):
		r.Source = SourceNull
	default:
		r.Workdays, r.HasWorkdays, r.Source = r.System, true, SourceCalendar
	}
	return r, nil
}

// parseDates splits a comma list of YYYY-MM-DD dates ("" = none).
func parseDates(s string) ([]time.Time, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]time.Time, len(parts))
	for i, p := range parts {
		t, err := time.Parse(time.DateOnly, p)
		if err != nil {
			return nil, err
		}
		out[i] = t
	}
	return out, nil
}
