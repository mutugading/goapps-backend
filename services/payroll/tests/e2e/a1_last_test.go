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
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T233 against PG18. Tax year 2054, company 1:
//   - SOLO: January and November CLOSED; December first exists as an OPEN period WITHOUT a run (refused: it is the last month),
//     then gets an OPEN run (still refused), then is CLOSED (accepted);
//   - JAKARTA stops in June (no December period): its zip carries the June approval time, not SOLO's December one;
//   - ZA1LN is nonaktif (pe_sts_payroll 1) with a CLOSED January salary: still a subject of the year.
func TestA1_LastMonth(t *testing.T) {
	co2 := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('A1L','A1 last') RETURNING pco_company_id::text`)
	t.Cleanup(func() { dropA1Data(t, co2) })
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date, pe_sts_payroll) VALUES
		 (1,'ZA1LS','SOLO','Solo','x',DATE '1991-02-03',2), (1,'ZA1LJ','JAKARTA','Jakarta','x',DATE '1992-04-05',2),
		 (1,'ZA1LN','SOLO','Nonaktif','x',DATE '1993-06-07',1)`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',901,'Rep Gaji',2) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, pam_sign, created_by) VALUES
		 (1,2054,'Tunjangan',901,'1',1,'t')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seedA1Month(t, 1, 205401, "SOLO", "CLOSED", []a1Line{{"ZA1LS", "Tunjangan", 901, "1000", true}, {"ZA1LN", "Tunjangan", 901, "250", true}})
	seedA1Month(t, 1, 205411, "SOLO", "CLOSED", []a1Line{{"ZA1LS", "Tunjangan", 901, "1100", true}})
	seedA1Month(t, 1, 205401, "JAKARTA", "CLOSED", []a1Line{{"ZA1LJ", "Tunjangan", 901, "700", true}})
	seedA1Month(t, 1, 205406, "JAKARTA", "CLOSED", []a1Line{{"ZA1LJ", "Tunjangan", 901, "800", true}})
	exec := func(q string) {
		t.Helper()
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`UPDATE payroll.pyr_period SET approved_at = TIMESTAMPTZ '2054-07-05 10:00:00+00'
	  WHERE pp_company_id = 1 AND pp_yymm = 205406 AND pp_division = 'JAKARTA'`)
	// December SOLO: a period without any run (e.g. created ahead, run not committed yet)
	exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
	  VALUES (1, 205412, 'SOLO', '2054-11-26', '2054-12-25', 'OPEN')`)

	svc := report.NewService(appDB, auditinfra.NewWriter())
	hd := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, nil)
	both := ctxFor(t, userBoth, permsExport...)
	export := func(div string, kind payrollv1.ReportKind) (*payrollv1.ExportReportResponse, error) {
		return hd.ExportReport(both, &payrollv1.ExportReportRequest{Yymm: 205412, Division: div, Kind: kind})
	}
	refused := func(when string) {
		t.Helper()
		_, err := export("SOLO", payrollv1.ReportKind_REPORT_KIND_A1)
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "SOLO") || strings.Contains(err.Error(), "ZA1") {
			t.Fatalf("%s: %v", when, err)
		}
	}
	refused("December OPEN without run")

	exec(`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm = 205412 AND pp_division = 'SOLO'`)
	seedA1Month(t, 1, 205412, "SOLO", "OPEN", []a1Line{{"ZA1LS", "Tunjangan", 901, "1200", true}})
	refused("December OPEN with run")

	exec(`UPDATE payroll.pyr_period SET pp_status = 'CLOSED', approved_at = TIMESTAMPTZ '2055-01-03 10:00:00+00'
	  WHERE pp_company_id = 1 AND pp_yymm = 205412 AND pp_division = 'SOLO'`)
	var d report.A1Data
	if err := svc.A1Annual(both, report.Query{CompanyID: 1, YYMM: 205412, Division: "SOLO"}, report.A1Config{PIIKey: encKey},
		func(x report.A1Data) (int, error) { d = x; return len(x.Rows), nil }); err != nil {
		t.Fatal(err)
	}
	rows := map[string]report.A1Row{}
	for _, r := range d.Rows {
		rows[r.NIKs[0]] = r
	}
	if len(d.OpenMonths) != 0 || d.LastMonths["SOLO"] != 205412 || d.LastMonths["JAKARTA"] != 205406 ||
		rows["ZA1LS (SOLO)"].Lines[0].String() != "3300" || rows["ZA1LJ (JAKARTA)"].Lines[0].String() != "1500" {
		t.Fatalf("open=%+v last=%v rows=%+v", d.OpenMonths, d.LastMonths, rows)
	}
	// nonaktif (pe_sts_payroll 1): the run loader skips it, but its CLOSED salary of the year still makes a bukti potong
	if r, ok := rows["ZA1LN (SOLO)"]; !ok || r.Lines[0].String() != "250" || r.FirstYYMM != 205401 || r.LastYYMM != 205401 {
		t.Fatalf("nonaktif: %+v", r)
	}

	// T233 (b): the zip of a division takes the approval time of that division's last month
	for div, want := range map[string]string{"JAKARTA": "2054-07-05", "SOLO": "2055-01-03"} {
		resp, err := export(div, payrollv1.ReportKind_REPORT_KIND_A1_PDF)
		if err != nil {
			t.Fatalf("%s zip: %v", div, err)
		}
		_, mtimes := zipEntries(t, resp.GetFileContent(), nil)
		if len(mtimes) == 0 || mtimes[0].UTC().Format("2006-01-02") != want {
			t.Fatalf("%s zip mtime = %v, want %s", div, mtimes, want)
		}
	}
}
