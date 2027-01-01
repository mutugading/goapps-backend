package e2e

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// T242 (D-133 (2)): migration 20261217100000 runs down → up cleanly, the seed is idempotent and only fills a company MGT that
// has division SOLO, and the table keeps the MB-only constraint. Everything in one rolled back transaction.
func TestMigration20261217100000_DeptCostGroupDownUpSeed(t *testing.T) {
	bg := context.Background()
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "migrations", "postgres", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tx, err := ownDB.BeginTx(bg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // test cleanup
	must := func(q string) {
		t.Helper()
		if _, e := tx.ExecContext(bg, q); e != nil {
			t.Fatalf("%.80s: %v", q, e)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if e := tx.QueryRowContext(bg, `SELECT count(*) FROM payroll.pyr_dept_cost_group`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	must(read("20261217100000_dept_cost_group.down.sql"))
	var reg *string
	if e := tx.QueryRowContext(bg, `SELECT to_regclass('payroll.pyr_dept_cost_group')::text`).Scan(&reg); e != nil || reg != nil {
		t.Fatalf("down must drop the table: %v %v", reg, e)
	}
	must(read("20261217100000_dept_cost_group.up.sql"))
	must(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('MGT','Seed test') ON CONFLICT (pco_code) DO NOTHING`)
	must(`INSERT INTO payroll.pyr_division_ref SELECT pco_company_id, 'SOLO', 'Solo' FROM payroll.pyr_company WHERE pco_code='MGT' ON CONFLICT DO NOTHING`)
	must(read("20261217100000_dept_cost_group.up.sql")) // seed again: company MGT + SOLO now exist
	first := count()
	must(read("20261217100000_dept_cost_group.up.sql")) // and once more: idempotent
	if first < 1 || count() != first {
		t.Fatalf("seed must add MB once and stay idempotent: %d then %d", first, count())
	}
	var by string
	if e := tx.QueryRowContext(bg, `SELECT created_by FROM payroll.pyr_dept_cost_group WHERE pdcg_dept_code='MB' LIMIT 1`).Scan(&by); e != nil || by != "seed-D133" {
		t.Fatalf("seed row: %q %v", by, e)
	}
	must(`SAVEPOINT bad`)
	if _, e := tx.ExecContext(bg, `INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code, pdcg_cost_group)
		SELECT pco_company_id, 'SOLO', 'X', 'CONTRACT' FROM payroll.pyr_company WHERE pco_code='MGT'`); e == nil {
		t.Fatal("only cost group MB may be stored (CONTRACT is derived from the HRIS status)")
	}
	must(`ROLLBACK TO SAVEPOINT bad`)
}
