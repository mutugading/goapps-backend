package etl

import (
	"context"
	"database/sql"
	"strconv"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T206 / D-116 (3): system work days of the loader at the SQL layer (pyr_period dates or the 26..25 fallback,
// holidays of the run company only), next to the v1 SOLO NULL rule.
func TestRunLoader_SystemWorkdays(t *testing.T) {
	ctx := context.Background()
	var other int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('WDX','Workdays other') RETURNING pco_company_id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	seed := []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_level, pe_tax_id, pe_sts_payroll, pe_orion_sub_acnt) VALUES
		  (1,'WD-SOLO','SOLO','Workdays Solo','Driver','TK',2,'WD-SOLO'), (1,'WD-JKT','JAKARTA','Workdays Jakarta','Staff','TK',2,'WD-JKT')`,
		// 203105 JAKARTA has a period row (2031-04-26..2031-05-25: 30 days, 5 Sundays = 25); SOLO 203105 has none.
		// 203106 JAKARTA has a shorter custom period (2031-05-28..2031-06-25 = 25 days), SOLO 203106 none (26..25 = 27).
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to) VALUES
		  (1,203105,'JAKARTA','2031-04-26','2031-05-25'), (1,203106,'JAKARTA','2031-05-28','2031-06-25')`,
		// Company 1: Wed 14 May and Tue 10 Jun. The other company: Thu 15 May and Wed 11 Jun (must not count).
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES
		  (1,'2031-05-14','WD libur',2031), (1,'2031-06-10','WD libur',2031),
		  (` + strconv.Itoa(other) + `,'2031-05-15','WD lain',2031), (` + strconv.Itoa(other) + `,'2031-06-11','WD lain',2031)`,
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 SELECT 1, y, d, '{1}', 't206-wd-' || y || d, true FROM unnest('{203105,203106}'::int[]) y, unnest('{SOLO,JAKARTA}'::text[]) d`,
		`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data)
		 SELECT pas_snapshot_id, 'REKAP', CASE pas_division WHEN 'SOLO' THEN 'WD-SOLO' ELSE 'WD-JKT' END, '{"MPAR_DAY_WORK":20}'::jsonb
		 FROM payroll.pyr_att_snapshot WHERE pas_checksum LIKE 't206-wd-%'`,
	}
	for _, q := range seed {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_att_snapshot_row WHERE pasr_snapshot_id IN (SELECT pas_snapshot_id FROM payroll.pyr_att_snapshot WHERE pas_checksum LIKE 't206-wd-%')`,
			`DELETE FROM payroll.pyr_att_snapshot WHERE pas_checksum LIKE 't206-wd-%'`,
			`DELETE FROM payroll.pyr_holiday WHERE phd_descr IN ('WD libur','WD lain')`,
			`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm IN (203105,203106)`,
			`DELETE FROM payroll.pyr_employee WHERE pe_company_id = 1 AND pe_nik IN ('WD-SOLO','WD-JKT')`,
			`DELETE FROM payroll.pyr_company WHERE pco_company_id = ` + strconv.Itoa(other),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v\n%s", err, q)
			}
		}
	})
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	app := postgres.NewDBFromSQL(raw)
	workdays := func(t *testing.T, div string, yymm int, legacy bool) *int {
		t.Helper()
		nik := map[string]string{"SOLO": "WD-SOLO", "JAKARTA": "WD-JKT"}[div]
		var res run.Result
		err := app.ScopedTx(asScopes(t, "SOLO", "JAKARTA"), func(tx *sql.Tx) error {
			var e error
			res, e = run.NewLoader().Load(ctx, tx, run.Query{CompanyID: 1, Division: div, YYMM: yymm, NIKs: []string{nik}}, run.Rules{Set: stubRules{legacy}})
			return e
		})
		if err != nil || len(res.Inputs) != 1 {
			t.Fatalf("load %s %d v1=%v: %v %d", div, yymm, legacy, err, len(res.Inputs))
		}
		return res.Inputs[0].Workdays
	}
	tests := []struct {
		name   string
		div    string
		yymm   int
		legacy bool
		want   *int
	}{
		{"JAKARTA v1 period row, own holiday only", "JAKARTA", 203105, true, intp(24)},
		{"JAKARTA v2 same count", "JAKARTA", 203105, false, intp(24)},
		{"SOLO v1 without row stays NULL despite holidays", "SOLO", 203105, true, nil},
		{"SOLO v2 without row, no period: 26..25 fallback", "SOLO", 203105, false, intp(24)},
		{"JAKARTA v1 custom period dates win over 26..25", "JAKARTA", 203106, true, intp(24)},
		{"SOLO v2 no period: 26..25 fallback", "SOLO", 203106, false, intp(26)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := workdays(t, tc.div, tc.yymm, tc.legacy)
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("workdays = %d, want NULL", *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Fatalf("workdays = %v, want %d", got, *tc.want)
			}
		})
	}
}

func intp(i int) *int { return &i }
