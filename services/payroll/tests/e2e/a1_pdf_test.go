package e2e

import (
	"errors"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T229 (D-124 (4b), 16§2.3-2.4) against PG18 as payroll_app. Tax year 2054, company 1, SOLO only (caller userRW):
//   - ZA1OLD (birth date 07-03-1990, NPWP) → ZA1NEW (no birth date, pe_prev_employee_id): one subject, the password comes from
//     the member that has a birth date; a PDF asked with either NIK is the same subject;
//   - ZA1B (birth date 01-12-1985): its own subject;
//   - ZA1ND (no birth date): subject without a password: single = FAILED_PRECONDITION, zip = skipped;
//   - ZA1C1 (H3) → ZA1C2 (H4): two NPWPs in one chain: split per placement with the CEK TAX note (D-134 (5), T248a); ZA1C1 has
//     its own document, ZA1C2 has no birth date (single = FAILED_PRECONDITION, zip = skipped).
func TestA1_PDF(t *testing.T) {
	co2 := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('A1P','A1 pdf') RETURNING pco_company_id::text`)
	t.Cleanup(func() { dropA1Data(t, co2) })
	h := func(b string) string { return `decode(repeat('` + b + `', 32), 'hex')` }
	npwp := `payroll.pgp_sym_encrypt('` + rawNPWP + `','` + encKey + `')`
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_npwp_enc, pe_birth_date) VALUES
		 (1,'ZA1OLD','SOLO','Ani Lama','x',` + h("a1") + `,` + npwp + `, DATE '1990-03-07'),
		 (1,'ZA1B','SOLO','Budi','x',` + h("a2") + `,NULL, DATE '1985-12-01'),
		 (1,'ZA1ND','SOLO','Nodob','x',` + h("a6") + `,NULL, NULL),
		 (1,'ZA1C1','SOLO','Cici','x',` + h("a3") + `,NULL, DATE '1991-01-01')`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_prev_employee_id)
		 SELECT 1,'ZA1NEW','SOLO','Ani','x',NULL,pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='ZA1OLD'
		 UNION ALL SELECT 1,'ZA1C2','SOLO','Cici Baru','x',` + h("a4") + `,pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='ZA1C1'`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',901,'Rep Gaji',2) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, created_by) VALUES
		 (1,2054,'Tunjangan',901,'1','t')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seedA1Month(t, 1, 205401, "SOLO", "CLOSED", []a1Line{
		{"ZA1OLD", "Tunjangan", 901, "1000", true}, {"ZA1B", "Tunjangan", 901, "500", true}, {"ZA1ND", "Tunjangan", 901, "300", true},
		{"ZA1C1", "Tunjangan", 901, "10", true}})
	seedA1Month(t, 1, 205412, "SOLO", "CLOSED", []a1Line{
		{"ZA1NEW", "Tunjangan", 901, "2000", true}, {"ZA1C2", "Tunjangan", 901, "10", true}})

	svc := report.NewService(appDB, auditinfra.NewWriter())
	q := report.Query{CompanyID: 1, YYMM: 205412, Division: "SOLO"}
	ctx := ctxFor(t, userRW, permsExport...)
	hd := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, nil)
	req := func(nik string) *payrollv1.ExportReportRequest {
		return &payrollv1.ExportReportRequest{Yymm: 205412, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1, Nik: nik}
	}
	// audit rows of this test only (other A1 tests leave a1_pdf rows in the shared DB)
	auditFrom := scalar(t, `SELECT COALESCE(max(pal_id), 0)::text FROM payroll.pyr_audit_log`)
	audits := func(where string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_id > `+auditFrom+
			` AND pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='a1_pdf'`+where)
	}

	// one NIK through the API: encrypted PDF of the subject, password = birth date of the member that has one, either NIK works
	for _, nik := range []string{"ZA1NEW", "ZA1OLD"} {
		resp, err := hd.ExportReport(ctx, req(nik))
		if err != nil {
			t.Fatalf("%s: %v", nik, err)
		}
		if resp.GetFileName() != "2054A"+nik+".pdf" || resp.GetRowCount() != 1 {
			t.Fatalf("%s: name %q rows %d", nik, resp.GetFileName(), resp.GetRowCount())
		}
		b := resp.GetFileContent()
		if !strings.HasPrefix(string(b), "%PDF") || !strings.Contains(string(b), "/Encrypt") || strings.Contains(string(b), "ZA1") {
			t.Fatalf("%s: not an encrypted PDF", nik)
		}
		if err := pdf.Validate(b, "07031990"); err != nil {
			t.Fatalf("%s: right password: %v", nik, err)
		}
		if err := pdf.Validate(b, "01121985"); err == nil {
			t.Fatalf("%s: wrong password passes", nik)
		}
	}

	// the split conflict: ZA1C1 alone, its own birth date
	if resp, err := hd.ExportReport(ctx, req("ZA1C1")); err != nil || resp.GetFileName() != "2054AZA1C1.pdf" ||
		pdf.Validate(resp.GetFileContent(), "01011991") != nil {
		t.Fatalf("ZA1C1 split: %v", err)
	}
	// no birth date (ZA1ND, ZA1C2), unknown NIK, other division: refused without the NIK in the message
	for _, c := range []struct {
		nik  string
		want apperr.Code
	}{{"ZA1ND", apperr.CodeBusinessRule}, {"ZA1C2", apperr.CodeBusinessRule}, {"ZNOPE9", apperr.CodeNotFound}} {
		_, err := hd.ExportReport(ctx, req(c.nik))
		if code, _ := grpcdelivery.CodeFromError(err); err == nil || code != c.want || strings.Contains(err.Error(), c.nik) {
			t.Fatalf("%s: code=%v err=%v", c.nik, code, err)
		}
	}
	if _, err := hd.ExportReport(ctxFor(t, userJkt, permsExport...), &payrollv1.ExportReportRequest{Yymm: 205412, Division: "JAKARTA",
		Kind: payrollv1.ReportKind_REPORT_KIND_A1, Nik: "ZA1B"}); err == nil {
		t.Fatal("JAKARTA: a NIK of SOLO must not be found")
	}

	// zip of the division through the handler (A1_PDF without nik, D-126 (6), T229a): Ani + Budi + ZA1C1; ZA1ND and ZA1C2 (no
	// birth date) are skipped
	zipResp, err := hd.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 205412, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1_PDF})
	if err != nil {
		t.Fatal(err)
	}
	if zipResp.GetFileName() != "a1_SOLO_2054.zip" || zipResp.GetRowCount() != 3 || zipResp.GetSkippedCount() != 2 {
		t.Fatalf("handler zip: name %q rows %d skipped %d", zipResp.GetFileName(), zipResp.GetRowCount(), zipResp.GetSkippedCount())
	}
	// A1_PDF + nik = the single PDF; A1 without nik stays the xlsx recap
	if r, err := hd.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: 205412, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1_PDF, Nik: "ZA1B"}); err != nil ||
		r.GetFileName() != "2054AZA1B.pdf" {
		t.Fatalf("A1_PDF + nik: %v %v", r.GetFileName(), err)
	}
	if r, err := hd.ExportReport(ctx, req("")); err != nil || !strings.HasSuffix(r.GetFileName(), ".xlsx") {
		t.Fatalf("A1 without nik must stay xlsx: %v %v", r.GetFileName(), err)
	}
	f := report.File{Name: zipResp.GetFileName(), Content: zipResp.GetFileContent(), Rows: int(zipResp.GetRowCount()), Skipped: int(zipResp.GetSkippedCount())}
	names, mtimes := zipEntries(t, f.Content, func(name string, b []byte) {
		pw := map[string]string{"2054AZA1B.pdf": "01121985", "2054AZA1NEW.pdf": "07031990", "2054AZA1C1.pdf": "01011991"}[name]
		if pw == "" {
			t.Errorf("entry %q", name)
			return
		}
		if err := pdf.Validate(b, pw); err != nil {
			t.Errorf("entry %s: %v", name, err)
		}
	})
	if strings.Join(names, ",") != "2054AZA1B.pdf,2054AZA1C1.pdf,2054AZA1NEW.pdf" || mtimes[0].IsZero() {
		t.Fatalf("zip entries %v %v", names, mtimes)
	}
	// open Decembers are refused like the recap, and a missing PII key
	if _, err = svc.A1PDFFile(ctx, q, report.A1DocConfig{}); !errors.Is(err, report.ErrNoPIIKey) {
		t.Fatalf("no key: %v", err)
	}

	// audit: counts and flags only: no NIK, no password, no NPWP, no amount
	if got := audits(` AND pal_after->>'status'='DRAFT' AND pal_after->>'format'='npwp_mask'`); got != "5" {
		t.Fatalf("audit rows = %s; %s", got, scalar(t, `SELECT string_agg(pal_after::text, ' | ') FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='a1_pdf'`))
	}
	if got := audits(` AND pal_after->>'nik_filter'='false' AND (pal_after->>'baris')::int=3 AND (pal_after->>'tanpa_password')::int=2 AND (pal_after->>'skipped')::int=0`); got != "1" {
		t.Fatalf("zip audit = %s", got)
	}
	if got := audits(` AND (pal_after::text LIKE '%ZA1%' OR pal_after::text LIKE '%07031990%' OR pal_after::text LIKE '%01121985%'
	  OR pal_after::text LIKE '%901.000%' OR pal_after::text LIKE '%` + encKey + `%')`); got != "0" {
		t.Fatalf("NIK/password/NPWP in audit: %s", got)
	}
	// no audit row for refused downloads: 3 single + 1 zip + 1 A1_PDF single
	if got := audits(""); got != "5" {
		t.Fatalf("audit total = %s", got)
	}
}
