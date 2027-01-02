package e2e

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// T262: migration 20270102100000 runs down → up → up cleanly (psh_orion_sub_acnt dropped, re-added, idempotent) and payroll_app
// keeps its table grants on pyr_salary_head. Everything in one rolled back transaction.
func TestMigration20270102100000_SalaryHeadOrionSubAcntDownUp(t *testing.T) {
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
	check := func(label string, want bool) {
		t.Helper()
		var has, ins bool
		if e := tx.QueryRowContext(bg, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		  WHERE table_schema = 'payroll' AND table_name = 'pyr_salary_head' AND column_name = 'psh_orion_sub_acnt'),
		  has_table_privilege('payroll_app', 'payroll.pyr_salary_head', 'INSERT')`).Scan(&has, &ins); e != nil {
			t.Fatal(e)
		}
		if has != want || !ins {
			t.Fatalf("%s: column=%v want %v, payroll_app INSERT=%v", label, has, want, ins)
		}
	}
	const name = "20270102100000_salary_head_orion_sub_acnt"
	check("awal", true)
	must(read(name + ".down.sql"))
	check("down", false)
	must(read(name + ".up.sql"))
	check("up", true)
	must(read(name + ".up.sql")) // idempotent
	check("up lagi", true)
}
