package e2e

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc/peer"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T111 (D-93 (4)): ExportReport PPH_MONTHLY, PPH_DEC_SETTLE and PPH_ANNUAL + nik against PG18 as payroll_app. March 2044
// (APPROVED): ZREP0001 matches its remark, ZREP0002 matches but has no birth date, ZREP0003 does not match P1. December
// 2044 (CLOSED): ZREP0001 has the annual remark, ZREP0002 a TER remark (not this document).
func TestReport_PPHDocAPI(t *testing.T) {
	const mar, apr, may, dec, rev = 204403, 204404, 204405, 204412, 204406
	for _, m := range []int{mar, dec, may, rev} {
		seedReportRun(t, m, "APPROVED")
	}
	seedReportRun(t, apr, "OPEN")
	run := func(m int) string {
		return `(SELECT pr_id FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm=` + itoa(m) + `)`
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_employee WHERE pe_company_id = 1 AND pe_nik IN ('ZREP0001','ZREP0002')`,
			`DELETE FROM payroll.pyr_rule_constant WHERE prc_key = 'ALLOW_NEGATIVE_PPH' AND prc_rule_set_id = 1`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	const ter = `'Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.5 %'`
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date, pe_tax_id, pe_npwp_enc)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','1990-03-07','K1', payroll.pgp_sym_encrypt('99.111.222.3-444.000','` + encKey + `')),
		        (1,'ZREP0002','SOLO','Rep Dua','ZREP0002',NULL,'TK0',NULL)
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_birth_date=EXCLUDED.pe_birth_date, pe_tax_id=EXCLUDED.pe_tax_id,
		   pe_npwp_enc=EXCLUDED.pe_npwp_enc`,
		`UPDATE payroll.pyr_salary_detail SET psd_tax = 2 WHERE psd_id = 901 AND psd_run_id IN (` + run(mar) + `,` + run(dec) + `,` + run(may) + `,` + run(rev) + `)`,
		`INSERT INTO payroll.pyr_salary_head (psh_run_id, psh_company_id, psh_nik, psh_yymm, psh_division, psh_nama, psh_tot_tunjangan, psh_tot_potongan, psh_rounding)
		 SELECT pr_id,1,'ZREP0003',pr_yymm,'SOLO','Rep Tiga',500,0,0 FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm IN (` + itoa(mar) + `,` + itoa(dec) + `)`,
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_tax)
		 SELECT pr_id,'ZREP0003','Tunjangan',901,500,2 FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm IN (` + itoa(mar) + `,` + itoa(dec) + `)`,
		// March: ZREP0001 G = 1000 − P4 40 = 960 → ROUND(4.8) = 5; ZREP0002 G = 500 → 3 (2.5 rounds up); ZREP0003 P1 4 ≠ 3
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_remarks) VALUES
		 (` + run(mar) + `,'ZREP0001','Potongan',4,40,NULL),
		 (` + run(mar) + `,'ZREP0001','Potongan',1,5,` + ter + `),
		 (` + run(mar) + `,'ZREP0002','Potongan',1,3,` + ter + `),
		 (` + run(mar) + `,'ZREP0003','Potongan',1,4,` + ter + `),
		 (` + run(dec) + `,'ZREP0001','Potongan',1,-38000,'Bruto : 72,000,000 | Pengurang : 2,160,000 | Biaya Jabatan : 3,600,000 | PTKP : 54,000,000 | PKP : 12,240,000 | PPh Setahun : 612,000 | PPh Dibayar : 650,000'),
		 (` + run(dec) + `,'ZREP0002','Potongan',1,3,` + ter + `),
		 (` + run(may) + `,'ZREP0001','Potongan',1,5,` + ter + `),
		 (` + run(rev) + `,'ZREP0001','Potongan',1,0,'Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.5 % | THR : 1,000 | PPh THR : 500')`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_division = 'SOLO' AND pp_yymm = ` + itoa(dec),
		`UPDATE payroll.pyr_run SET pr_kind = 'LEGACY' WHERE pr_company_id = 1 AND pr_division = 'SOLO' AND pr_yymm = ` + itoa(may),
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, expText)
	solo := peer.NewContext(ctxFor(t, userRW, permsExport...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4242}})
	req := func(kind payrollv1.ReportKind, yymm int, nik string) *payrollv1.ExportReportRequest {
		return &payrollv1.ExportReportRequest{Yymm: int32(yymm), Division: "SOLO", Kind: kind, Nik: nik} //nolint:gosec // test constant
	}
	const (
		monthly = payrollv1.ReportKind_REPORT_KIND_PPH_MONTHLY
		settle  = payrollv1.ReportKind_REPORT_KIND_PPH_DEC_SETTLE
		annual  = payrollv1.ReportKind_REPORT_KIND_PPH_ANNUAL
	)
	audits := func(jenis, where string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='`+jenis+`'`+where)
	}
	const pw = "07031990"

	// PPH_MONTHLY, one NIK: a PDF that opens with the DOB password only
	one, err := h.ExportReport(solo, req(monthly, mar, "ZREP0001"))
	if err != nil {
		t.Fatal(err)
	}
	if one.GetFileName() != "204403MZREP0001.pdf" || one.GetRowCount() != 1 || one.GetSkippedCount() != 0 {
		t.Fatalf("monthly one: %q rows %d skipped %d", one.GetFileName(), one.GetRowCount(), one.GetSkippedCount())
	}
	if pdf.Validate(one.GetFileContent(), pw) != nil || pdf.Validate(one.GetFileContent(), "00000000") == nil ||
		!bytes.Contains(one.GetFileContent(), []byte("/Encrypt")) {
		t.Fatal("monthly PDF: password/encryption")
	}

	// PPH_MONTHLY zip: ZREP0001 only; ZREP0002 has no birth date, ZREP0003 does not match P1: both in skipped_count
	zipResp, err := h.ExportReport(solo, req(monthly, mar, ""))
	if err != nil {
		t.Fatal(err)
	}
	if zipResp.GetFileName() != "pph_monthly_SOLO_204403.zip" || zipResp.GetRowCount() != 1 || zipResp.GetSkippedCount() != 2 {
		t.Fatalf("monthly zip: %q rows %d skipped %d", zipResp.GetFileName(), zipResp.GetRowCount(), zipResp.GetSkippedCount())
	}
	names, mtimes := zipEntries(t, zipResp.GetFileContent(), func(name string, b []byte) {
		if name != "204403MZREP0001.pdf" || pdf.Validate(b, pw) != nil {
			t.Errorf("entry %q", name)
		}
	})
	again, err := h.ExportReport(solo, req(monthly, mar, ""))
	if err != nil {
		t.Fatal(err)
	}
	names2, mtimes2 := zipEntries(t, again.GetFileContent(), nil)
	if strings.Join(names, ",") != strings.Join(names2, ",") || !mtimes[0].Equal(mtimes2[0]) {
		t.Fatalf("zip layout not deterministic: %v vs %v", names, names2)
	}

	// PPH_DEC_SETTLE: ZREP0001 (annual remark) only; the TER remark of ZREP0002 belongs to the other document
	ds, err := h.ExportReport(solo, req(settle, dec, ""))
	if err != nil {
		t.Fatal(err)
	}
	if ds.GetFileName() != "pph_dec_SOLO_2044.zip" || ds.GetRowCount() != 1 {
		t.Fatalf("dec zip: %q rows %d", ds.GetFileName(), ds.GetRowCount())
	}
	zipEntries(t, ds.GetFileContent(), func(name string, b []byte) {
		if name != "2044DZREP0001.pdf" || pdf.Validate(b, pw) != nil {
			t.Errorf("dec entry %q", name)
		}
	})
	dsOne, err := h.ExportReport(solo, req(settle, dec, "ZREP0001"))
	if err != nil || dsOne.GetFileName() != "2044DZREP0001.pdf" || pdf.Validate(dsOne.GetFileContent(), pw) != nil {
		t.Fatalf("dec one: %v %v", dsOne.GetFileName(), err)
	}

	// PPH_ANNUAL + nik: the PPHSLIP01 PDF; without nik it stays the workbook; no birth date / unknown NIK are refused
	an, err := h.ExportReport(solo, req(annual, dec, "ZREP0001"))
	if err != nil || an.GetFileName() != "2044SZREP0001.pdf" || an.GetRowCount() != 1 || pdf.Validate(an.GetFileContent(), pw) != nil {
		t.Fatalf("annual pdf: %v %v", an.GetFileName(), err)
	}
	wb, err := h.ExportReport(solo, req(annual, dec, ""))
	if err != nil || wb.GetFileName() != "pph_annual_SOLO_2044.xlsx" {
		t.Fatalf("annual workbook: %v %v", wb.GetFileName(), err)
	}
	before := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT'`)
	_, err = h.ExportReport(solo, req(annual, dec, "ZREP0002"))
	wantCode(t, "annual: no birth date", err, apperr.CodeBusinessRule)
	if strings.Contains(err.Error(), "ZREP0002") {
		t.Fatalf("NIK in the error: %v", err)
	}
	_, err = h.ExportReport(solo, req(annual, dec, "ZNOPE999"))
	wantCode(t, "annual: unknown NIK", err, apperr.CodeNotFound)
	_, err = h.ExportReport(solo, req(monthly, mar, "ZREP0002"))
	wantCode(t, "monthly: no birth date", err, apperr.CodeBusinessRule)
	_, err = h.ExportReport(solo, req(monthly, mar, "ZREP0003"))
	wantCode(t, "monthly: mismatch only", err, apperr.CodeBusinessRule)
	if err != nil && (strings.Contains(err.Error(), "ZREP") || !strings.Contains(err.Error(), "tidak cocok: 1")) {
		t.Fatalf("mismatch error: %v", err)
	}
	_, err = h.ExportReport(solo, req(settle, mar, ""))
	wantCode(t, "dec settle of a TER month: nothing to build", err, apperr.CodeNotFound)

	// refused: OPEN period, LEGACY run, other division, no salary.amount.view, no PII key, bad NIK
	_, err = h.ExportReport(solo, req(monthly, apr, ""))
	wantCode(t, "OPEN period", err, apperr.CodeBusinessRule)
	_, err = h.ExportReport(solo, req(monthly, may, ""))
	wantCode(t, "LEGACY run", err, apperr.CodeNotFound)
	_, err = h.ExportReport(ctxFor(t, userJkt, permsExport...), req(monthly, mar, ""))
	wantCode(t, "other division", err, apperr.CodeDivisionForbidden)
	_, err = h.ExportReport(ctxFor(t, userRW, permsExportNoAmnt...), req(monthly, mar, ""))
	wantCode(t, "no salary.amount.view", err, apperr.CodePermissionDenied)
	hNoKey := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, "", expText)
	_, err = hNoKey.ExportReport(solo, req(monthly, mar, "ZREP0001"))
	wantCode(t, "no PII key", err, apperr.CodeBusinessRule)
	_, err = h.ExportReport(solo, req(monthly, mar, "../x"))
	wantCode(t, "bad NIK", err, apperr.CodeValidation)
	if after := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT'`); after != before {
		t.Fatalf("refused exports audited: %s -> %s", before, after)
	}

	// ALLOW_NEGATIVE_PPH = 0 (T109 review): P1 floored at 0 matches the remark only while the constant forbids a negative
	// P1; with the constant absent (allowed) the same row is a mismatch
	revReq := req(monthly, rev, "ZREP0001")
	_, err = h.ExportReport(solo, revReq)
	wantCode(t, "floored P1 with negative allowed", err, apperr.CodeBusinessRule)
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_rule_constant (prc_rule_set_id, prc_company_id, prc_key, prc_value) VALUES (1, 1, 'ALLOW_NEGATIVE_PPH', 0)`); err != nil {
		t.Fatal(err)
	}
	if r, err := h.ExportReport(solo, revReq); err != nil || r.GetRowCount() != 1 {
		t.Fatalf("floored P1 with ALLOW_NEGATIVE_PPH=0: %v %v", r, err)
	}

	// audit: counts and flags only, no NIK, amount or password
	if got := audits("pph_monthly", ` AND pal_after->>'yymm'='`+itoa(mar)+`' AND pal_after->>'period_status'='APPROVED' AND pal_after->>'allow_open'='false'`+
		` AND host(pal_ip)='10.9.8.7'`); got != "3" { // one NIK, zip, zip again
		t.Fatalf("pph_monthly audit rows = %s, want 3", got)
	}
	if got := audits("pph_monthly", ` AND pal_after->>'nik_filter'='false' AND (pal_after->>'baris')::int=1 AND (pal_after->>'skipped')::int=1 AND (pal_after->>'mismatch')::int=1`); got != "2" {
		t.Fatalf("zip audit = %s", got)
	}
	if got := audits("pph_monthly", ` AND pal_after->>'yymm'='`+itoa(mar)+`' AND pal_after->>'nik_filter'='true' AND (pal_after->>'baris')::int=1`); got != "1" {
		t.Fatalf("nik_filter audit = %s", got)
	}
	if got := audits("pph_dec_settle", ` AND pal_after->>'period_status'='CLOSED' AND (pal_after->>'baris')::int=1`); got != "2" {
		t.Fatalf("pph_dec_settle audit = %s", got)
	}
	if got := audits("pph_annual_pdf", ` AND pal_after->>'nik_filter'='true' AND pal_after->>'months_closed'='1'`); got != "1" {
		t.Fatalf("pph_annual_pdf audit = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis' LIKE 'pph%'
	  AND (pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%`+pw+`%' OR pal_after::text LIKE '%`+encKey+`%' OR pal_after::text LIKE '%99.111%')`); got != "0" {
		t.Fatalf("NIK/password/NPWP in audit: %s", got)
	}
}
