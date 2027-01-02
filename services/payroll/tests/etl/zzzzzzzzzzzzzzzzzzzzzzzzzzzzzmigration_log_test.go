package etl

import (
	"context"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

const migLogReport = `{"company_id":1,"yymm_from":209901,"yymm_to":209901,
 "periods":[{"yymm":209901,"division":"SOLO","detail_t":"10.00","detail_p":"2.00","detail_lines":2,
  "head_tot_tunjangan":"10.00","head_tot_potongan":"2.00","head_net_pay":"8.00","head_rows":1}],
 "unmapped_legacy_lines":0,"plaintext_pii_columns":[],
 "dump_compare":{"diffs":[]}}`

// T081: validate report -> pyr_migration_log as payroll_etl; idempotent, a changed row appends, nothing is updated.
func TestMigrationLog_WriteIdempotent(t *testing.T) {
	ctx := context.Background()
	_, rows, err := etl.ParseValidateReport(strings.NewReader(migLogReport))
	if err != nil {
		t.Fatal(err)
	}
	count := func() string {
		return scalar(t, `SELECT count(*) FROM payroll.pyr_migration_log WHERE pml_table LIKE 'VALIDATE:209901%'`)
	}
	res, err := etl.WriteMigrationLog(ctx, etlDB, 1, rows)
	if err != nil || res.Inserted != 4 || res.Skipped != 0 || res.Failed != 0 || count() != "4" {
		t.Fatalf("first write: %+v %v count=%s", res, err, count())
	}
	res, err = etl.WriteMigrationLog(ctx, etlDB, 1, rows)
	if err != nil || res.Inserted != 0 || res.Skipped != 4 || count() != "4" {
		t.Fatalf("identical rerun must write nothing: %+v %v count=%s", res, err, count())
	}
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_migration_log WHERE pml_table='VALIDATE:209901:SOLO:DETAIL' AND pml_src_rows=2 AND pml_dst_rows=2 AND pml_ok AND length(pml_checksum)=64`); n != "1" {
		t.Errorf("DETAIL row: %s", n)
	}

	// A different outcome for the same key is a NEW row (history kept); the old one is untouched.
	bad := strings.Replace(migLogReport, `"diffs":[]`, `"diffs":[{"yymm":209901,"division":"SOLO","field":"detail_t","db":"10.00","dump":"11.00","delta":"1.00"}]`, 1)
	_, rows2, err := etl.ParseValidateReport(strings.NewReader(bad))
	if err != nil {
		t.Fatal(err)
	}
	res, err = etl.WriteMigrationLog(ctx, etlDB, 1, rows2)
	if err != nil || res.Inserted != 1 || res.Skipped != 3 || res.Failed != 1 {
		t.Fatalf("changed row: %+v %v", res, err)
	}
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_migration_log WHERE pml_table='VALIDATE:209901:SOLO:DETAIL'`); n != "2" {
		t.Errorf("history rows %s, want 2", n)
	}
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_migration_log WHERE pml_table='VALIDATE:209901:SOLO:DETAIL' AND pml_ok`); n != "1" {
		t.Errorf("old OK row must stay: %s", n)
	}
	// payroll_etl has INSERT only: an UPDATE must be refused by the DB.
	if _, err := etlDB.ExecContext(ctx, `UPDATE payroll.pyr_migration_log SET pml_ok=true WHERE pml_table LIKE 'VALIDATE:209901%'`); err == nil {
		t.Error("payroll_etl must not be able to UPDATE pyr_migration_log")
	}
}
