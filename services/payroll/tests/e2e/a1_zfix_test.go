package e2e

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// dropA1FixData removes the THR event, tax adjustment and extra password policy of TestA1_Fixes (before dropA1Data runs).
func dropA1FixData(t *testing.T) {
	t.Helper()
	tx, err := ownDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // no-op after commit
	for _, q := range []string{
		`ALTER TABLE payroll.pyr_thr_event DISABLE TRIGGER trg_guard_thr_event`,
		`ALTER TABLE payroll.pyr_thr_run DISABLE TRIGGER trg_guard_thr_run`,
		`ALTER TABLE payroll.pyr_thr_detail DISABLE TRIGGER trg_guard_thr_detail`,
		`UPDATE payroll.pyr_thr_event SET pte_active_run_id = NULL WHERE pte_company_id = 1 AND pte_yymm BETWEEN 205401 AND 205412`,
		`DELETE FROM payroll.pyr_thr_run r USING payroll.pyr_thr_event e
		 WHERE e.pte_id = r.ptr_event_id AND e.pte_company_id = 1 AND e.pte_yymm BETWEEN 205401 AND 205412`,
		`DELETE FROM payroll.pyr_thr_event WHERE pte_company_id = 1 AND pte_yymm BETWEEN 205401 AND 205412`,
		`ALTER TABLE payroll.pyr_thr_event ENABLE TRIGGER trg_guard_thr_event`,
		`ALTER TABLE payroll.pyr_thr_run ENABLE TRIGGER trg_guard_thr_run`,
		`ALTER TABLE payroll.pyr_thr_detail ENABLE TRIGGER trg_guard_thr_detail`,
		`UPDATE payroll.pyr_period SET pp_status = 'OPEN' WHERE pp_yymm BETWEEN 205401 AND 205412 AND pp_status = 'CLOSED'`,
		`DELETE FROM payroll.pyr_tax_adj WHERE pta_yymm BETWEEN 205401 AND 205412`,
		`DELETE FROM payroll.pyr_slip_password_policy WHERE pspp_company_id = 1 AND pspp_valid_from = DATE '2050-01-01'`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// T231 (D-127 (3)-(6), T231 (a)(f)) against PG18. Tax year 2054, company 1:
//   - ZA1S (SOLO, birth date) and ZA1J (JAKARTA) share an NPWP: one subject over two divisions;
//   - ZA1D: dirumahkan (STS D) salary only, component 301 mapped to line 1; ZA1JAN: January only;
//   - SOLO June is APPROVED in mid-year: not summed, listed, output DRAFT; JAKARTA stops in June (no December);
//   - THR (CLOSED event) and pyr_tax_adj seeded through the DB; Potongan 4 mapped to line 1 with pam_sign -1;
//   - an unsupported password policy answers FAILED_PRECONDITION without the policy code.
func TestA1_Fixes(t *testing.T) {
	co2 := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('A1F','A1 fix') RETURNING pco_company_id::text`)
	t.Cleanup(func() { dropA1Data(t, co2) })
	t.Cleanup(func() { dropA1FixData(t) })
	h := `decode(repeat('b1', 32), 'hex')`
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_birth_date) VALUES
		 (1,'ZA1S','SOLO','Sari','x',` + h + `, DATE '1990-03-07'), (1,'ZA1J','JAKARTA','Sari Jkt','x',` + h + `, NULL),
		 (1,'ZA1D','SOLO','Dirumahkan','x',NULL,NULL), (1,'ZA1JAN','SOLO','Januari','x',NULL,NULL)`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',901,'Rep Gaji',2) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, pam_sign, created_by) VALUES
		 (1,2054,'Tunjangan',901,'1',1,'t'),(1,2054,'Tunjangan',301,'1',1,'t'),(1,2054,'Potongan',4,'1',-1,'t')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seedA1Month(t, 1, 205401, "SOLO", "OPEN", []a1Line{
		{"ZA1S", "Tunjangan", 901, "1000", true}, {"ZA1JAN", "Tunjangan", 901, "400", true}, {"ZA1D", "Tunjangan", 301, "300.4", true}})
	seedA1Month(t, 1, 205406, "SOLO", "APPROVED", []a1Line{{"ZA1S", "Tunjangan", 901, "5555", true}})
	seedA1Month(t, 1, 205412, "SOLO", "CLOSED", []a1Line{{"ZA1S", "Tunjangan", 901, "2000", true}, {"ZA1S", "Potongan", 4, "50.4", false}})
	seedA1Month(t, 1, 205401, "JAKARTA", "CLOSED", []a1Line{{"ZA1J", "Tunjangan", 901, "700", true}})
	seedA1Month(t, 1, 205406, "JAKARTA", "APPROVED", []a1Line{{"ZA1J", "Tunjangan", 901, "800", true}})
	for _, q := range []string{
		`INSERT INTO payroll.pyr_tax_adj (pta_company_id, pta_yymm, pta_division, pta_nik, pta_type, pta_nama, pta_reason, pta_amount) VALUES
		 (1,205401,'SOLO','ZA1S','Tunjangan','Sari','koreksi',10)`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_yymm = 205401 AND pp_division = 'SOLO'`,
		`INSERT INTO payroll.pyr_thr_event (pte_company_id, pte_division, pte_kind, pte_yymm, pte_event_date, pte_description, created_by) VALUES
		 (1,'SOLO','THR',205403,'2054-03-10','THR','t')`,
		`INSERT INTO payroll.pyr_thr_run (ptr_event_id, ptr_kind, ptr_status)
		 SELECT pte_id, 'LEGACY', 'ACTIVE' FROM payroll.pyr_thr_event WHERE pte_company_id = 1 AND pte_yymm = 205403`,
		`INSERT INTO payroll.pyr_thr_detail (ptd_run_id, ptd_employee_id, ptd_nik, ptd_type, ptd_id, ptd_amount, ptd_meta)
		 SELECT r.ptr_id, e.pe_id, 'ZA1S', v.typ::payroll.comp_type, v.id, v.amt, '{"legacy_unmapped":true}'::jsonb
		 FROM (VALUES ('Tunjangan',1,500.50),('Potongan',1,20)) v(typ,id,amt)
		 JOIN payroll.pyr_thr_event ev ON ev.pte_company_id = 1 AND ev.pte_yymm = 205403
		 JOIN payroll.pyr_thr_run r ON r.ptr_event_id = ev.pte_id
		 JOIN payroll.pyr_employee e ON e.pe_company_id = 1 AND e.pe_division = 'SOLO' AND e.pe_nik = 'ZA1S'`,
		`UPDATE payroll.pyr_thr_event ev SET pte_active_run_id = r.ptr_id, pte_status = 'CLOSED'
		 FROM payroll.pyr_thr_run r WHERE r.ptr_event_id = ev.pte_id AND ev.pte_company_id = 1 AND ev.pte_yymm = 205403`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	auditFrom := scalar(t, `SELECT COALESCE(max(pal_id), 0)::text FROM payroll.pyr_audit_log`)
	svc := report.NewService(appDB, auditinfra.NewWriter())
	hd := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, nil)
	both := ctxFor(t, userBoth, permsExport...)
	export := func(div string, kind payrollv1.ReportKind, nik string) (*payrollv1.ExportReportResponse, error) {
		return hd.ExportReport(both, &payrollv1.ExportReportRequest{Yymm: 205412, Division: div, Kind: kind, Nik: nik})
	}

	// D-127 (4): JAKARTA has no December, its last month (June) is APPROVED: refused, message names the division only
	if _, err := export("SOLO", payrollv1.ReportKind_REPORT_KIND_A1, ""); status.Code(err) != codes.FailedPrecondition ||
		strings.Contains(err.Error(), "ZA1") {
		t.Fatalf("last month open: %v", err)
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status='CLOSED' WHERE pp_company_id=1 AND pp_yymm=205406 AND pp_division='JAKARTA'`); err != nil {
		t.Fatal(err)
	}

	load := func() report.A1Data {
		t.Helper()
		var d report.A1Data
		if err := svc.A1Annual(both, report.Query{CompanyID: 1, YYMM: 205412, Division: "SOLO"}, report.A1Config{PIIKey: encKey},
			func(x report.A1Data) (int, error) { d = x; return len(x.Rows), nil }); err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := load()
	// D-127 (3): SOLO June APPROVED is listed and keeps DRAFT; D-127 (4): JAKARTA counts up to June
	if !d.Draft || len(d.OpenMonths) != 1 || d.OpenMonths[0].YYMM != 205406 || d.OpenMonths[0].Div != "SOLO" ||
		strings.Join(d.Divisions, ",") != "JAKARTA,SOLO" || len(d.Rows) != 3 || len(d.Rejected) != 0 {
		t.Fatalf("draft=%v open=%+v divs=%v rows=%d rejected=%+v", d.Draft, d.OpenMonths, d.Divisions, len(d.Rows), d.Rejected)
	}
	rows := map[string]report.A1Row{}
	for _, r := range d.Rows {
		rows[r.NIKs[0]] = r
	}
	// line 1 = 1000 + 2000 + 700 + 800 − ROUND(50.4) (pam_sign -1) = 4450; June SOLO 5555 not summed; THR ROUND(500.50) = 501 on
	// line 7; PPHSLIP01 bruto = 4500 − 50 + 501 + adj 10 = 4961; gap = adj 10; PPh = THR Potongan 1 = 20
	s := rows["ZA1J (JAKARTA)"]
	if s.Lines[0].String() != "4450" || s.Lines[6].String() != "501" || s.Unmapped.String() != "0" || s.AdjEarn.String() != "10" ||
		s.BrutoTotal.String() != "4961" || s.Gap().String() != "10" || s.PPhPaid.String() != "20" || len(s.Members) != 2 ||
		s.FirstYYMM != 205401 || s.LastYYMM != 205412 || s.WiderThanYTD {
		t.Fatalf("two divisions: %+v", s)
	}
	if r := rows["ZA1D (SOLO)"]; r.Lines[0].String() != "300" {
		t.Fatalf("dirumahkan: %+v", r)
	}
	if r := rows["ZA1JAN (SOLO)"]; r.FirstYYMM != 205401 || r.LastYYMM != 205401 || r.Lines[0].String() != "400" {
		t.Fatalf("January only: %+v", r)
	}

	// zips per division: the shared subject is named with the NIK it has in that division; no birth date = skipped
	for div, want := range map[string]string{"SOLO": "2054AZA1S.pdf", "JAKARTA": "2054AZA1J.pdf"} {
		resp, err := export(div, payrollv1.ReportKind_REPORT_KIND_A1_PDF, "")
		if err != nil {
			t.Fatalf("%s zip: %v", div, err)
		}
		names, _ := zipEntries(t, resp.GetFileContent(), func(name string, b []byte) {
			if err := pdf.Validate(b, "07031990"); err != nil {
				t.Errorf("%s %s: %v", div, name, err)
			}
		})
		if strings.Join(names, ",") != want || resp.GetRowCount() != 1 {
			t.Fatalf("%s zip: %v rows=%d skipped=%d", div, names, resp.GetRowCount(), resp.GetSkippedCount())
		}
	}
	// a single NIK without a birth date
	if _, err := export("SOLO", payrollv1.ReportKind_REPORT_KIND_A1_PDF, "ZA1D"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no birth date: %v", err)
	}

	// T231 (f): an unsupported ACTIVE policy → FAILED_PRECONDITION / BUSINESS_RULE without the policy code or a NIK
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
	  VALUES (1, DATE '2050-01-01', 'NIK_DOB', 'ACTIVE', 'test', 'system')`); err != nil {
		t.Fatal(err)
	}
	_, err := export("SOLO", payrollv1.ReportKind_REPORT_KIND_A1_PDF, "ZA1S")
	if code, _ := grpcdelivery.CodeFromError(err); status.Code(err) != codes.FailedPrecondition || code != apperr.CodeBusinessRule ||
		strings.Contains(err.Error(), "NIK_DOB") || strings.Contains(err.Error(), "ZA1S") {
		t.Fatalf("policy: code=%v err=%v", code, err)
	}
	if _, err = ownDB.Exec(`DELETE FROM payroll.pyr_slip_password_policy WHERE pspp_company_id = 1 AND pspp_valid_from = DATE '2050-01-01'`); err != nil {
		t.Fatal(err)
	}

	// audit: open months and wider subjects as counts only, no NIK, no amount
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_id > `+auditFrom+` AND pal_after->>'jenis' IN ('a1_annual','a1_pdf')
	  AND pal_after->>'bulan_belum_closed' = '1' AND pal_after->>'subjek_lebih_luas' = '0' AND pal_after->>'status' = 'DRAFT'`); got != "3" {
		t.Fatalf("audit rows = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_id > `+auditFrom+` AND pal_after->>'jenis' IN ('a1_annual','a1_pdf')
	  AND (pal_after::text LIKE '%ZA1%' OR pal_after::text LIKE '%4450%' OR pal_after::text LIKE '%NIK_DOB%')`); got != "0" {
		t.Fatal("audit holds NIK, amount or policy")
	}
}
