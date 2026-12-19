package e2e

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T234 against PG18, tax year 2054, company 1:
//   - a SOLO period in March is OPEN without any run: listed as an open month (not summed), the year stays DRAFT;
//   - SOLO's last month (December) is approved 2055-01-03, JAKARTA's (June) 2054-07-05; a second ACTIVE slip password policy
//     (unsupported NIK_DOB) is valid from 2054-12-01, between the two. A subject of one division takes the policy at its own
//     division's approval time (JAKARTA only = DOB, SOLO only = NIK_DOB → refused); a subject placed in both divisions takes
//     the latest approval time in EVERY download, so it gets the same policy whichever division is downloaded (T234 (a)).
func TestA1_MidYearAndPolicy(t *testing.T) {
	co2 := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('A1P','A1 policy') RETURNING pco_company_id::text`)
	t.Cleanup(func() { dropA1Data(t, co2) })
	t.Cleanup(func() {
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_slip_password_policy WHERE pspp_company_id = 1 AND pspp_valid_from = DATE '2054-12-01'`); err != nil {
			t.Errorf("cleanup policy: %v", err)
		}
	})
	h := `decode(repeat('c1', 32), 'hex')`
	exec := func(q string) {
		t.Helper()
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
	  VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_birth_date) VALUES
	 (1,'ZA1PS','SOLO','Solo saja','x',NULL,DATE '1990-03-07'), (1,'ZA1PJ','JAKARTA','Jakarta saja','x',NULL,DATE '1992-04-05'),
	 (1,'ZA1PX','SOLO','Dua divisi','x',` + h + `,DATE '1991-02-03'), (1,'ZA1PY','JAKARTA','Dua divisi','x',` + h + `,DATE '1991-02-03')`)
	exec(`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',901,'Rep Gaji',2) ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, pam_sign, created_by)
	  VALUES (1,2054,'Tunjangan',901,'1',1,'t')`)
	seedA1Month(t, 1, 205401, "SOLO", "CLOSED", []a1Line{{"ZA1PS", "Tunjangan", 901, "100", true}, {"ZA1PX", "Tunjangan", 901, "300", true}})
	seedA1Month(t, 1, 205412, "SOLO", "CLOSED", []a1Line{{"ZA1PS", "Tunjangan", 901, "200", true}})
	seedA1Month(t, 1, 205401, "JAKARTA", "CLOSED", []a1Line{{"ZA1PJ", "Tunjangan", 901, "400", true}, {"ZA1PY", "Tunjangan", 901, "500", true}})
	seedA1Month(t, 1, 205406, "JAKARTA", "CLOSED", []a1Line{{"ZA1PJ", "Tunjangan", 901, "600", true}})
	exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
	  VALUES (1, 205403, 'SOLO', '2054-02-26', '2054-03-25', 'OPEN')`) // no run at all
	exec(`UPDATE payroll.pyr_period SET approved_at = TIMESTAMPTZ '2055-01-03 10:00:00+00' WHERE pp_company_id = 1 AND pp_yymm = 205412 AND pp_division = 'SOLO'`)
	exec(`UPDATE payroll.pyr_period SET approved_at = TIMESTAMPTZ '2054-07-05 10:00:00+00' WHERE pp_company_id = 1 AND pp_yymm = 205406 AND pp_division = 'JAKARTA'`)
	exec(`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
	  VALUES (1, DATE '2054-12-01', 'NIK_DOB', 'ACTIVE', 'test', 'system')`)

	svc := report.NewService(appDB, auditinfra.NewWriter())
	hd := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, nil)
	both := ctxFor(t, userBoth, permsExport...)
	export := func(div, nik string) (*payrollv1.ExportReportResponse, error) {
		return hd.ExportReport(both, &payrollv1.ExportReportRequest{Yymm: 205412, Division: div, Kind: payrollv1.ReportKind_REPORT_KIND_A1_PDF, Nik: nik})
	}

	// mid-year OPEN period without a run: listed, not summed, DRAFT
	var d report.A1Data
	if err := svc.A1Annual(both, report.Query{CompanyID: 1, YYMM: 205412, Division: "SOLO"}, report.A1Config{PIIKey: encKey},
		func(x report.A1Data) (int, error) { d = x; return len(x.Rows), nil }); err != nil {
		t.Fatal(err)
	}
	if !d.Draft || len(d.OpenMonths) != 1 || d.OpenMonths[0].YYMM != 205403 || d.OpenMonths[0].Div != "SOLO" || d.OpenMonths[0].Status != "OPEN" ||
		d.LastMonths["SOLO"] != 205412 || d.LastMonths["JAKARTA"] != 205406 {
		t.Fatalf("draft=%v open=%+v last=%v", d.Draft, d.OpenMonths, d.LastMonths)
	}

	// subject of JAKARTA only: policy at June 2054 (DOB) → opens with 05041992
	resp, err := export("JAKARTA", "ZA1PJ")
	if err != nil {
		t.Fatalf("JAKARTA only: %v", err)
	}
	if err := pdf.Validate(resp.GetFileContent(), "05041992"); err != nil {
		t.Fatalf("JAKARTA only password: %v", err)
	}
	// subject of SOLO only: policy at January 2055 (NIK_DOB, unsupported) → refused, no policy code or NIK in the message
	_, err = export("SOLO", "ZA1PS")
	if status.Code(err) != codes.FailedPrecondition || strings.Contains(err.Error(), "NIK_DOB") || strings.Contains(err.Error(), "ZA1") {
		t.Fatalf("SOLO only: %v", err)
	}
	// subject of both divisions: the latest approval (January 2055) in either download, so the same refusal; before T234 the
	// JAKARTA download used June 2054 and produced a PDF with the other policy
	for div, nik := range map[string]string{"JAKARTA": "ZA1PY", "SOLO": "ZA1PX"} {
		if _, err = export(div, nik); status.Code(err) != codes.FailedPrecondition || strings.Contains(err.Error(), "NIK_DOB") || strings.Contains(err.Error(), "ZA1") {
			t.Fatalf("both divisions via %s: %v", div, err)
		}
	}
}
