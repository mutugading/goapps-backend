package etl

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

// T205 (D-116 (1)): migration fills legacy holidays with the only company and drops same-date duplicates (smallest
// phd_id kept); down → up can be repeated. The up migration refuses legacy rows when pyr_company holds more than one
// company, so the test runs only while the fixture has exactly one (other tests in this package add companies).
func TestT205_HolidayMigrationBackfillDedup(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile("../../migrations/postgres/" + f) //nolint:gosec // repo migration
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tx, err := ownDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // test cleanup
	var companies int
	if err = tx.QueryRow(`SELECT count(*) FROM payroll.pyr_company`).Scan(&companies); err != nil || companies != 1 {
		if err != nil {
			t.Fatal(err)
		}
		t.Skipf("fixture holds %d companies; the one-company backfill is covered only with exactly 1 (multi-company refusal: tests/isolation)", companies)
	}
	for _, f := range []string{"20261218044949_holiday_company.down.sql", "20261218044949_holiday_company.down.sql"} {
		if _, err = tx.Exec(read(f)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if _, err = tx.Exec(`INSERT INTO payroll.pyr_holiday (phd_id, phd_date, phd_descr) VALUES
	  (90001, '2031-05-01', 'first'), (90003, '2031-05-01', 'dup'), (90002, '2031-05-02', 'other')`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(read("20261218044949_holiday_company.up.sql")); err != nil {
		t.Fatalf("up: %v", err)
	}
	var got string
	if err = tx.QueryRow(`SELECT string_agg(phd_company_id || ':' || phd_id || ':' || phd_descr, ',' ORDER BY phd_id)
	  FROM payroll.pyr_holiday WHERE phd_date >= '2031-01-01'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "1:90001:first,1:90002:other" {
		t.Fatalf("after up: %s", got)
	}
	var nulls int
	if err = tx.QueryRow(`SELECT count(*) FROM payroll.pyr_holiday WHERE phd_company_id IS NULL`).Scan(&nulls); err != nil || nulls != 0 {
		t.Fatalf("rows without company = %d (%v)", nulls, err)
	}
}

// T205: LoadHoliday writes the company, never overwrites an existing date of that company (exception when the content
// differs), reports a date repeated in the source, and skips (exception) a new date inside an APPROVED period
// (fn_guard_holiday, D-116 (2)) without aborting the load.
func TestT205_LoadHolidayCompany(t *testing.T) {
	ctx := context.Background()
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
	  VALUES (1, 203204, 'SOLO', '2032-03-26', '2032-04-25', 'APPROVED')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm = 203204 AND pp_division = 'SOLO'`); err != nil {
			t.Error(err)
		}
	})
	tx, err := etlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // test cleanup
	if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year)
	  VALUES (1, '2032-01-01', 'Tahun Baru', 2032), (1, '2032-02-02', 'Diubah app', 2032)`); err != nil {
		t.Fatal(err)
	}
	src := &etl.Table{Name: etl.TableHoliday, Cols: []string{"MPH_DATE", "MPH_DESCR", "MPH_STATUS", "MPH_YEAR"}, Rows: [][]string{
		{"2032-01-01", "Tahun Baru", "", "2032"},  // same content: loaded (no-op)
		{"2032-02-02", "Imlek", "", "2032"},       // differs from the app row: exception, not overwritten
		{"2032-03-03", "Nyepi", "", "2032"},       // new
		{"2032-03-03", "Nyepi ganda", "", "2032"}, // same date twice in the source
		{"2032-04-10", "Terkunci", "", "2032"},    // inside the APPROVED period: exception, not added
		{"2032-05-05", "Sesudah", "", "2032"},     // after the refusal the load goes on
	}}
	rep, err := etl.LoadHoliday(ctx, tx, src, 1)
	if err != nil {
		t.Fatal(err)
	}
	if rep.DstRows != 3 || len(rep.Exceptions) != 3 || !rep.OK() {
		t.Fatalf("report dst=%d exc=%v", rep.DstRows, rep.Exceptions)
	}
	if !strings.Contains(rep.Exceptions[0], "isi berbeda") || !strings.Contains(rep.Exceptions[1], "ganda") ||
		!strings.Contains(rep.Exceptions[2], "APPROVED/CLOSED") {
		t.Fatalf("exceptions = %v", rep.Exceptions)
	}
	var got string
	if err = tx.QueryRowContext(ctx, `SELECT string_agg(phd_company_id || ':' || phd_date || ':' || phd_descr, ',' ORDER BY phd_date)
	  FROM payroll.pyr_holiday WHERE phd_year = 2032`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "1:2032-01-01:Tahun Baru,1:2032-02-02:Diubah app,1:2032-03-03:Nyepi,1:2032-05-05:Sesudah" {
		t.Fatalf("holidays = %s", got)
	}
}
