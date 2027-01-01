package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T245a: migration 20261217100300 runs down → up → up cleanly (index dropped/recreated, function restored/replaced) and keeps the
// EXECUTE grant of payroll_app on fn_dept_cost_group_decide. Everything in one rolled back transaction.
func TestMigration20261217100300_DeptCostGroupHardeningDownUp(t *testing.T) {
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
	state := func() (idx bool, src string, execOK bool) {
		t.Helper()
		if e := tx.QueryRowContext(bg, `SELECT to_regclass('payroll.ux_pdc_one_pending') IS NOT NULL,
		  (SELECT prosrc FROM pg_proc WHERE proname = 'fn_dept_cost_group_decide' AND pronamespace = 'payroll'::regnamespace),
		  has_function_privilege('payroll_app', 'payroll.fn_dept_cost_group_decide(bigint, boolean, varchar)', 'EXECUTE')`).Scan(&idx, &src, &execOK); e != nil {
			t.Fatal(e)
		}
		return
	}
	check := func(label string, wantIdx bool, wantKey string) {
		t.Helper()
		idx, src, ok := state()
		if idx != wantIdx || !ok || !strings.Contains(src, "'"+wantKey+"'") || strings.Contains(src, "catatan maksimal 500") == !wantIdx {
			t.Fatalf("%s: index=%v execOK=%v key %s present=%v", label, idx, ok, wantKey, strings.Contains(src, "'"+wantKey+"'"))
		}
	}
	check("awal", true, "grup_biaya")
	must(read("20261217100300_dept_cost_group_hardening.down.sql"))
	check("down", false, "grup")
	must(read("20261217100300_dept_cost_group_hardening.up.sql"))
	check("up", true, "grup_biaya")
	must(read("20261217100300_dept_cost_group_hardening.up.sql")) // idempotent
	check("up lagi", true, "grup_biaya")
}
