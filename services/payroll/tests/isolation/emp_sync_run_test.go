package isolation

import (
	"context"
	"strings"
	"testing"
)

// T187 (D-112 (1)): pyr_emp_sync_run/_item follow the scope of company:division for payroll_app (rows without division
// need every division of the company); app cannot write them; long raw HRIS NIK/division values are accepted.
func TestEmpSyncRun_ScopeAndReadOnly(t *testing.T) {
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO payroll.pyr_emp_sync_run (pesr_id, pesr_company_id, pesr_division, pesr_hris_company, pesr_apply, pesr_applied, pesr_hris_rows, pesr_payroll_rows, pesr_over_limit, pesr_actor)
		 OVERRIDING SYSTEM VALUE VALUES (9001,1,NULL,'MGT',false,false,1,1,false,'SYNC_HRIS'), (9002,2,NULL,'OTH',false,false,1,1,false,'SYNC_HRIS')`,
		`INSERT INTO payroll.pyr_emp_sync_item (pesi_run_id, pesi_company_id, pesi_division, pesi_category, pesi_nik, pesi_field, pesi_new) VALUES
		 (9001,1,'SOLO','UPDATE','S1','ktp','***'), (9001,1,'JAKARTA','UPDATE','J1','ktp','***'), (9002,2,'SOLO','UPDATE','O1','ktp','***'),
		 (9001,1,NULL,'INVALID_HRIS','','sys_id_nik',''), (9001,1,'DIVISI-NIK-SANGAT-PANJANG-DARI-HRIS-MENTAH','TOO_LONG','NIK-HRIS-LEBIH-DARI-LIMA-BELAS-KARAKTER','',''), (9002,2,NULL,'INVALID_HRIS','','sys_id_nik','')`,
	} {
		if _, err := ownDB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_emp_sync_run WHERE pesr_id IN (9001, 9002)`} { // items cascade
			if _, err := ownDB.ExecContext(ctx, q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const items = `SELECT pesi_company_id || ':' || coalesce(pesi_division, '-') || ':' || pesi_nik FROM payroll.pyr_emp_sync_item WHERE pesi_category = 'UPDATE' OR pesi_category = 'INVALID_HRIS'`
	const runs = `SELECT pesr_id::text FROM payroll.pyr_emp_sync_run`
	for _, tt := range []struct{ name, user, wantItems, wantRuns string }{
		// a row without a division (run without -division, item without division) needs scope on every division of the company
		{"SOLO sees own item, not company-wide rows", userSolo, "1:SOLO:S1", ""},
		{"two scopes see all divisions of the company", userTwo, "1:-:,1:JAKARTA:J1,1:SOLO:S1", "9001"},
		{"admin sees every company", userAdmin, "1:-:,1:JAKARTA:J1,1:SOLO:S1,2:-:,2:SOLO:O1", "9001,9002"},
		{"no scope sees nothing", userNone, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := strings.Join(queryStrings(t, ctxFor(t, tt.user), items), ","); got != tt.wantItems {
				t.Fatalf("items = %q, want %q", got, tt.wantItems)
			}
			if got := strings.Join(queryStrings(t, ctxFor(t, tt.user), runs), ","); got != tt.wantRuns {
				t.Fatalf("runs = %q, want %q", got, tt.wantRuns)
			}
		})
	}
	var n int
	if err := ownDB.QueryRowContext(ctx, `SELECT count(*) FROM (VALUES ('INSERT'),('UPDATE'),('DELETE')) p(x)
		WHERE has_table_privilege('payroll_app','payroll.pyr_emp_sync_run',x) OR has_table_privilege('payroll_app','payroll.pyr_emp_sync_item',x)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("payroll_app boleh menulis riwayat sync (%d hak)", n)
	}
}
