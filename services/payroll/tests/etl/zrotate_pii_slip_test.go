package etl

import (
	"testing"
)

// T211 (D-116 (6), D-75 (3)): RotatePII re-encrypts the retained slip PDFs (pyr_slip_pdf.psf_pdf, pgp_sym_encrypt_bytea)
// with the other PII columns; the payload and psf_sha256 are unchanged, the old key reads nothing afterwards.
func TestRotatePII_SlipPDF(t *testing.T) {
	seedRotate(t)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_slip_pdf WHERE psf_nik = 'ROT-1'`,
			`DELETE FROM payroll.pyr_run WHERE pr_company_id = 1 AND pr_yymm = 209912 AND pr_kind = 'LEGACY'`,
			`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm = 209912 AND pp_division = 'SOLO'`} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	execAll(t,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to) VALUES (1, 209912, 'SOLO', '2099-11-26', '2099-12-25')`,
		`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 VALUES (1, 209912, 'SOLO', '2099-12-25', 0, NULL, 'ACTIVE', 'LEGACY')`,
		`INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_expires_at)
		 SELECT 1, pr_id, 'ROT-1', payroll.pgp_sym_encrypt_bytea('\x255044462d2d73796e746865746963'::bytea, '`+etagEncKey+`'),
		   sha256('\x255044462d2d73796e746865746963'::bytea), sha256('fp'::bytea), now() + interval '90 days'
		 FROM payroll.pyr_run WHERE pr_company_id = 1 AND pr_yymm = 209912 AND pr_kind = 'LEGACY'`,
	)
	rep := applyRotate(t, rotOpts())
	found := false
	for _, c := range rep.Columns {
		if c.Column == "psf_pdf" {
			found = true
			if c.Total < 1 || c.Failed != 0 {
				t.Errorf("psf_pdf: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("laporan rotasi tanpa kolom psf_pdf")
	}
	if got := scalar(t, `SELECT (payroll.pgp_sym_decrypt_bytea(psf_pdf, '`+rotNewEnc+`') = '\x255044462d2d73796e746865746963'::bytea
	  AND psf_sha256 = sha256('\x255044462d2d73796e746865746963'::bytea))::text FROM payroll.pyr_slip_pdf WHERE psf_nik = 'ROT-1'`); got != "true" {
		t.Fatalf("salinan PDF berubah atau tak terbaca dengan kunci baru: %s", got)
	}
	if _, err := ownDB.Exec(`SELECT payroll.pgp_sym_decrypt_bytea(psf_pdf, $1::text) FROM payroll.pyr_slip_pdf WHERE psf_nik = 'ROT-1'`, etagEncKey); err == nil {
		t.Fatal("kunci lama masih membaca salinan PDF")
	}
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='PII_KEY_ROTATE' AND (pal_after->'columns'->>'psf_pdf')::int >= 1`); n != "1" {
		t.Fatalf("audit psf_pdf = %s", n)
	}
}
