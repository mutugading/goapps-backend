package isolation

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

// T205 (D-116 (1)): pyr_holiday is per company with RLS. payroll_app sees and writes only holidays of companies in
// its scope, payroll_ro reads all, payroll_etl may SELECT/INSERT/UPDATE but not DELETE.
func TestT205_HolidayCompanyRLS(t *testing.T) {
	ctx := context.Background()
	if _, err := ownDB.ExecContext(ctx, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES
	  (1, '2026-08-17', 'HUT RI'), (2, '2026-08-17', 'HUT RI other'), (2, '2026-12-25', 'Natal other')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ownDB.ExecContext(ctx, `DELETE FROM payroll.pyr_holiday WHERE phd_descr LIKE 'HUT RI%' OR phd_descr LIKE 'Natal%' OR phd_descr = 'T205'`) //nolint:errcheck // cleanup
	})

	const q = `SELECT phd_company_id::text || ':' || phd_date::text FROM payroll.pyr_holiday
	  WHERE phd_descr IN ('HUT RI', 'HUT RI other', 'Natal other') ORDER BY 1`
	if got := strings.Join(queryStrings(t, ctxFor(t, userSolo), q), ","); got != "1:2026-08-17" {
		t.Fatalf("solo user sees %q, want only company 1", got)
	}
	if got := queryStrings(t, ctxFor(t, userNone), q); len(got) != 0 {
		t.Fatalf("user without scope sees %v", got)
	}
	if got := queryStrings(t, ctxFor(t, userAdmin), q); len(got) != 3 {
		t.Fatalf("admin sees %v, want 3 rows", got)
	}

	// Write inside scope succeeds (rolled back); outside scope is an RLS violation; same date twice is a unique violation.
	errRollback := errors.New("rollback")
	ctx1 := ctxFor(t, userSolo)
	err := appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
		for _, s := range []string{
			`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES (1, '2026-12-25', 'T205')`,
			`UPDATE payroll.pyr_holiday SET phd_descr = 'T205' WHERE phd_company_id = 1 AND phd_date = '2026-08-17'`,
			`DELETE FROM payroll.pyr_holiday WHERE phd_company_id = 1 AND phd_date = '2026-12-25'`,
		} {
			if _, err := tx.ExecContext(ctx1, s); err != nil {
				return err
			}
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("in-scope DML: %v", err)
	}
	wantSQLState(t, appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx1, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date) VALUES (2, '2026-01-01')`)
		return err
	}), "42501")
	wantSQLState(t, appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx1, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date) VALUES (1, '2026-08-17')`)
		return err
	}), "23505")
	// Out-of-scope rows are invisible to UPDATE/DELETE (0 rows), not an error.
	if err := appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx1, `DELETE FROM payroll.pyr_holiday WHERE phd_company_id = 2`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 0 { //nolint:errcheck // pgx always reports
			t.Errorf("solo user deleted %d holidays of company 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	const fx = `SELECT count(*) FROM payroll.pyr_holiday WHERE phd_descr IN ('HUT RI', 'HUT RI other', 'Natal other')`
	ro := openAs(t, "payroll_recon", "payroll_recon123", "payroll_db")
	var n int
	if err := ro.QueryRow(fx).Scan(&n); err != nil || n != 3 {
		t.Fatalf("ro sees %d fixture holidays (%v), want 3", n, err)
	}
	if _, err := etlDB.Exec(`DELETE FROM payroll.pyr_holiday WHERE phd_descr = 'Natal other'`); err == nil {
		t.Fatal("payroll_etl may DELETE pyr_holiday")
	}
	if err := etlDB.QueryRow(fx).Scan(&n); err != nil || n != 3 {
		t.Fatalf("etl sees %d fixture holidays (%v), want 3", n, err)
	}
}

// T205: legacy rows without a company cannot be assigned when pyr_company holds more than one company (fixture: 2).
func TestT205_HolidayMigrationRefusesManyCompanies(t *testing.T) {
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
	if _, err = tx.Exec(read("20261218044949_holiday_company.down.sql")); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err = tx.Exec(`INSERT INTO payroll.pyr_holiday (phd_date, phd_descr) VALUES ('2026-01-01', 'legacy')`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(read("20261218044949_holiday_company.up.sql"))
	if err == nil || !strings.Contains(err.Error(), "isi phd_company_id manual") {
		t.Fatalf("up with 2 companies and legacy rows: err = %v, want RAISE EXCEPTION", err)
	}
}

// T205 (D-116 (2)): a holiday on a date inside an APPROVED/CLOSED period of the company cannot be added, changed or
// removed, by the app (also within scope and for a division-less calendar) nor by the ETL; other companies are free.
func TestT205_HolidayLockedPeriodGuard(t *testing.T) {
	t.Cleanup(func() {
		for _, q := range []string{
			`UPDATE payroll.pyr_period SET pp_status='OPEN' WHERE pp_company_id=1 AND pp_yymm=203105 AND pp_division='JAKARTA'`,
			`DELETE FROM payroll.pyr_holiday WHERE phd_descr LIKE 'T205G%'`,
			`DELETE FROM payroll.pyr_period WHERE pp_company_id=1 AND pp_yymm=203105 AND pp_division='JAKARTA'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v\n%s", err, q)
			}
		}
	})
	for _, q := range []string{
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to) VALUES (1,203105,'JAKARTA','2031-04-26','2031-05-25')`,
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES (1,'2031-05-01','T205G locked'), (1,'2031-06-01','T205G free')`,
		`UPDATE payroll.pyr_period SET pp_status='APPROVED' WHERE pp_company_id=1 AND pp_yymm=203105 AND pp_division='JAKARTA'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("fixture: %v\n%s", err, q)
		}
	}
	// userSolo has no JAKARTA scope: the guard still sees the JAKARTA period of company 1 (one calendar per company).
	ctx := ctxFor(t, userSolo)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES (1,'2031-05-02','T205G new')`,
		`UPDATE payroll.pyr_holiday SET phd_descr='T205G x' WHERE phd_company_id=1 AND phd_date='2031-05-01'`,
		`DELETE FROM payroll.pyr_holiday WHERE phd_company_id=1 AND phd_date='2031-05-01'`,
		`UPDATE payroll.pyr_holiday SET phd_date='2031-05-03' WHERE phd_company_id=1 AND phd_date='2031-06-01'`, // move into the period
	} {
		err := appDB.ScopedTx(ctx, func(tx *sql.Tx) error { _, e := tx.ExecContext(ctx, q); return e })
		wantSQLState(t, err, "P0001")
	}
	if _, err := etlDB.Exec(`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES (1,'2031-05-04','T205G etl')`); err == nil ||
		!strings.Contains(err.Error(), "P0001") {
		t.Fatalf("etl insert into locked period: %v, want P0001", err)
	}
	// Outside the period, and the same date for another company, stay writable.
	errRollback := errors.New("rollback")
	err := appDB.ScopedTx(ctxFor(t, userAdmin), func(tx *sql.Tx) error {
		for _, q := range []string{
			`UPDATE payroll.pyr_holiday SET phd_descr='T205G free2' WHERE phd_company_id=1 AND phd_date='2031-06-01'`,
			`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr) VALUES (2,'2031-05-02','T205G other co')`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("writes outside the locked period: %v", err)
	}
}

func wantSQLState(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code) {
		t.Fatalf("err = %v, want SQLSTATE %s", err, code)
	}
}
