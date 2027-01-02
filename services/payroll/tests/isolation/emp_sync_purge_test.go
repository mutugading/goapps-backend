package isolation

import (
	"context"
	"strings"
	"testing"
)

// T191 (D-112 (1)): the retention purge runs through fn_purge_emp_sync_run (SECURITY DEFINER). Old runs go with their
// items (cascade), new runs stay intact; payroll_etl can call it but still has no DELETE; payroll_app/ro cannot call it.
func TestEmpSyncRun_PurgeRetention(t *testing.T) {
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO payroll.pyr_emp_sync_run (pesr_id, pesr_company_id, pesr_division, pesr_hris_company, pesr_run_at, pesr_apply, pesr_applied, pesr_hris_rows, pesr_payroll_rows, pesr_over_limit, pesr_actor)
		 OVERRIDING SYSTEM VALUE VALUES
		 (9101,1,NULL,'MGT', now() - interval '30 months',false,false,1,1,false,'SYNC_HRIS'),
		 (9102,1,NULL,'MGT', now() - interval '25 months',true,true,1,1,false,'SYNC_HRIS'),
		 (9103,1,NULL,'MGT', now() - interval '23 months',false,false,1,1,false,'SYNC_HRIS'),
		 (9104,1,NULL,'MGT', now(),false,false,1,1,false,'SYNC_HRIS')`,
		`INSERT INTO payroll.pyr_emp_sync_item (pesi_run_id, pesi_company_id, pesi_division, pesi_category, pesi_nik, pesi_field) VALUES
		 (9101,1,'SOLO','UPDATE','A1','nama'), (9101,1,'SOLO','UPDATE','A2','nama'), (9102,1,'SOLO','UPDATE','B1','nama'),
		 (9103,1,'SOLO','UPDATE','C1','nama'), (9104,1,'SOLO','UPDATE','D1','nama')`,
	} {
		if _, err := ownDB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := ownDB.ExecContext(ctx, `DELETE FROM payroll.pyr_emp_sync_run WHERE pesr_id BETWEEN 9101 AND 9104`); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})

	// guard: a too-short retention is refused and nothing is deleted
	if _, err := etlDB.ExecContext(ctx, `SELECT payroll.fn_purge_emp_sync_run(interval '1 day')`); err == nil || !strings.Contains(err.Error(), "minimal 30 hari") {
		t.Fatalf("retensi 1 hari harus ditolak, got %v", err)
	}
	var left int
	if err := ownDB.QueryRowContext(ctx, `SELECT count(*) FROM payroll.pyr_emp_sync_run WHERE pesr_id BETWEEN 9101 AND 9104`).Scan(&left); err != nil || left != 4 {
		t.Fatalf("run setelah penolakan = %d (%v), want 4", left, err)
	}

	var n int64
	if err := etlDB.QueryRowContext(ctx, `SELECT payroll.fn_purge_emp_sync_run(interval '24 months')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 2 { // other tests may leave older rows; at least our 30- and 25-month runs
		t.Fatalf("purge menghapus %d run, want >= 2", n)
	}
	var runs, items string
	if err := ownDB.QueryRowContext(ctx, `SELECT
		coalesce((SELECT string_agg(pesr_id::text, ',' ORDER BY pesr_id) FROM payroll.pyr_emp_sync_run WHERE pesr_id BETWEEN 9101 AND 9104), ''),
		coalesce((SELECT string_agg(pesi_nik, ',' ORDER BY pesi_nik) FROM payroll.pyr_emp_sync_item WHERE pesi_run_id BETWEEN 9101 AND 9104), '')`).Scan(&runs, &items); err != nil {
		t.Fatal(err)
	}
	if runs != "9103,9104" || items != "C1,D1" {
		t.Fatalf("setelah purge runs=%q items=%q, want 9103,9104 / C1,D1 (item run lama ikut terhapus)", runs, items)
	}

	// privileges: ETL may call the function but not DELETE; app/ro may not call it
	if _, err := etlDB.ExecContext(ctx, `DELETE FROM payroll.pyr_emp_sync_run WHERE pesr_id = 9104`); err == nil {
		t.Fatal("payroll_etl boleh DELETE riwayat sync")
	}
	var ok bool
	if err := ownDB.QueryRowContext(ctx, `SELECT has_function_privilege('payroll_etl','payroll.fn_purge_emp_sync_run(interval)','EXECUTE')
		AND NOT has_function_privilege('payroll_app','payroll.fn_purge_emp_sync_run(interval)','EXECUTE')
		AND NOT has_function_privilege('payroll_ro','payroll.fn_purge_emp_sync_run(interval)','EXECUTE')
		AND NOT has_function_privilege('public','payroll.fn_purge_emp_sync_run(interval)','EXECUTE')`).Scan(&ok); err != nil || !ok {
		t.Fatalf("hak EXECUTE fn_purge_emp_sync_run salah (%v)", err)
	}
	var n2 int
	if err := ownDB.QueryRowContext(ctx, `SELECT count(*) FROM (VALUES ('INSERT'),('UPDATE'),('DELETE')) p(x)
		WHERE has_table_privilege('payroll_etl','payroll.pyr_emp_sync_run',x) OR has_table_privilege('payroll_etl','payroll.pyr_emp_sync_item',x)`).Scan(&n2); err != nil {
		t.Fatal(err)
	}
	if n2 != 1 { // only INSERT (the query counts distinct privilege names held on either table)
		t.Fatalf("hak tulis payroll_etl di riwayat sync = %d jenis, want 1 (hanya INSERT)", n2)
	}
}
