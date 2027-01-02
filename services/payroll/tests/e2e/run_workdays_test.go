package e2e

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
)

// T206 / D-116 (3): a rule v1 JAKARTA run without a pyr_attd_days row commits with the system work days
// (period 26..25 minus Sundays and company holidays); with a row the row still wins (legacy / recon parity).
func TestRunWorkdays_JakartaSystemDays(t *testing.T) {
	runHandler(t) // seeds ZRUNJ0001..3 (JAKARTA) and takes every other employee out of payroll
	const yymm = 203103
	for _, q := range []string{
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 VALUES (1,203103,'JAKARTA','{1}','t206-jkt',true)`,
		`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data)
		 SELECT s.pas_snapshot_id, 'REKAP', 'ZRUNJ' || lpad(g::text, 4, '0'), '{"MPAR_DAY_WORK":22}'::jsonb
		 FROM payroll.pyr_att_snapshot s, generate_series(1, 3) g WHERE s.pas_checksum = 't206-jkt'`,
		// 2031-02-26 .. 2031-03-25: 28 days, 4 Sundays = 24. Thursday 20 Mar counts, Sunday 23 Mar does not
		// count twice, 26 Mar is outside the period.
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES
		  (1,'2031-03-20','Libur kamis',2031), (1,'2031-03-23','Libur minggu',2031), (1,'2031-03-26','Sesudah periode',2031)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_holiday WHERE phd_company_id = 1 AND phd_date IN ('2031-03-20','2031-03-23','2031-03-26')`,
			`DELETE FROM payroll.pyr_attd_days WHERE pad_company_id = 1 AND pad_yymm = 203103 AND pad_division = 'JAKARTA'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v\n%s", err, q)
			}
		}
	})

	var mu sync.Mutex
	seen := map[string]*int{}
	calc := func(in engine.Input) (engine.Result, error) {
		mu.Lock()
		seen[in.Emp.NIK] = in.Workdays
		mu.Unlock()
		a := decimal.RequireFromString("1000000")
		return engine.Result{NIK: in.Emp.NIK, Lines: []engine.Line{{Key: engine.CompKey{Type: engine.CompT, ID: 1}, Amount: &a, Tax: true}},
			Header: &engine.Header{TotTunjangan: a}}, nil
	}
	rules := func(context.Context, *sql.Tx, run.Query, int) (run.Rules, error) {
		return run.Rules{Set: stubRules{}}, nil // LegacyCompat = true (rule v1)
	}
	svc := run.NewServiceWith(appDB, rules, auditinfra.NewWriter(), run.Runner{Calc: calc})
	ctx := ctxFor(t, userJkt, permsRun...)

	commit := func(want int) {
		t.Helper()
		clear(seen)
		res, err := svc.Commit(ctx, run.CommitCommand{CompanyID: 1, Division: "JAKARTA", YYMM: yymm, RuleSetID: 1})
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		if res.Summary.EmpCount != 3 || len(seen) != 3 {
			t.Fatalf("emp count %d, seen %d", res.Summary.EmpCount, len(seen))
		}
		for nik, wd := range seen {
			if wd == nil || *wd != want {
				t.Fatalf("%s workdays = %v, want %d", nik, wd, want)
			}
		}
	}
	commit(23) // no pyr_attd_days row: system work days, not MISSING_ATTD_DAYS

	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_attd_days (pad_company_id, pad_yymm, pad_division, pad_days) VALUES (1,203103,'JAKARTA',21)`); err != nil {
		t.Fatal(err)
	}
	commit(21) // the row wins
}
