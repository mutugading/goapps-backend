package etl

import (
	"context"
	"fmt"
	"testing"
)

// T212 (D-116 (6), D-118): payroll_etl purges only expired slip copies through fn_purge_slip_pdf (SECURITY DEFINER). Dry-run
// counts and deletes nothing; apply deletes the expired copies of the company, keeps the unexpired ones (also a stale
// fingerprint that has not expired yet) and writes exactly one audit row without a NIK.
func TestPruneSlipPDF_ExpiredOnly(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_slip_pdf WHERE psf_nik LIKE 'PRG-%'`,
			`DELETE FROM payroll.pyr_run WHERE pr_company_id = 1 AND pr_yymm = 209911 AND pr_kind = 'LEGACY'`,
			`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm = 209911 AND pp_division = 'SOLO'`} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const row = `INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_created_at, psf_expires_at)
	 SELECT 1, pr_id, '%s', '\x00'::bytea, sha256('\x00'::bytea), sha256('%s'::bytea), now() - interval '100 days', now() %s
	 FROM payroll.pyr_run WHERE pr_company_id = 1 AND pr_yymm = 209911 AND pr_kind = 'LEGACY'`
	f := func(nik, fp, exp string) string { return fmt.Sprintf(row, nik, fp, exp) }
	execAll(t,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to) VALUES (1, 209911, 'SOLO', '2099-10-26', '2099-11-25')`,
		`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 VALUES (1, 209911, 'SOLO', '2099-11-25', 0, NULL, 'ACTIVE', 'LEGACY')`,
		f("PRG-OLD1", "a", "- interval '10 days'"),
		f("PRG-OLD2", "b", "- interval '1 second'"),
		f("PRG-LIVE", "c", "+ interval '5 days'"),
		f("PRG-STALE-FP", "old-fingerprint", "+ interval '80 days'"), // basi karena fingerprint, tetap ada sampai kedaluwarsa
	)
	auditBefore := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'ETL_PURGE_SLIP_PDF'`)

	// dry-run: counts the expired copies, deletes and audits nothing
	var n int
	if err := etlDB.QueryRowContext(ctx, `SELECT payroll.fn_purge_slip_pdf(1::smallint, now(), false)`).Scan(&n); err != nil || n < 2 {
		t.Fatalf("dry-run = %d (%v), want >= 2", n, err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_slip_pdf WHERE psf_nik LIKE 'PRG-%'`); got != "4" {
		t.Fatalf("dry-run menghapus baris: %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'ETL_PURGE_SLIP_PDF'`); got != auditBefore {
		t.Fatalf("dry-run menulis audit: %s -> %s", auditBefore, got)
	}

	// apply: expired gone, unexpired stay, one audit row, no NIK
	var del int
	if err := etlDB.QueryRowContext(ctx, `SELECT payroll.fn_purge_slip_pdf(1::smallint, now(), true)`).Scan(&del); err != nil || del != n {
		t.Fatalf("apply = %d (%v), want %d (sama dengan dry-run)", del, err, n)
	}
	if got := scalar(t, `SELECT string_agg(psf_nik, ',' ORDER BY psf_nik) FROM payroll.pyr_slip_pdf WHERE psf_nik LIKE 'PRG-%'`); got != "PRG-LIVE,PRG-STALE-FP" {
		t.Fatalf("sisa salinan = %q, want PRG-LIVE,PRG-STALE-FP", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action = 'ETL_PURGE_SLIP_PDF'`); got == auditBefore {
		t.Fatal("apply tanpa audit")
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after::text NOT LIKE '%%PRG-%%' AND pal_entity_key = '1' AND pal_company_id = 1
	    AND (pal_after->>'deleted')::int = %d)::text
	  FROM payroll.pyr_audit_log WHERE pal_action = 'ETL_PURGE_SLIP_PDF' ORDER BY pal_id DESC LIMIT 1`, del)); got != "true" {
		t.Fatalf("audit terakhir salah (jumlah/NIK/company): %s", got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (count(*) = %s + 1)::text FROM payroll.pyr_audit_log WHERE pal_action = 'ETL_PURGE_SLIP_PDF'`, auditBefore)); got != "true" {
		t.Fatalf("apply harus menulis tepat satu baris audit (sebelum %s)", auditBefore)
	}

	// an idempotent second apply deletes nothing; guards hold
	if err := etlDB.QueryRowContext(ctx, `SELECT payroll.fn_purge_slip_pdf(1::smallint, now() - interval '1 year', true)`).Scan(&del); err != nil || del != 0 {
		t.Fatalf("apply batas lama = %d (%v), want 0", del, err)
	}
	if _, err := etlDB.ExecContext(ctx, `SELECT payroll.fn_purge_slip_pdf(1::smallint, now() + interval '1 day', true)`); err == nil {
		t.Fatal("batas di masa depan harus ditolak")
	}
}
