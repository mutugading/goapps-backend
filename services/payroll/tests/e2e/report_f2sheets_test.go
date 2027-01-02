package e2e

import (
	"bytes"
	"errors"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
)

// T028d: additional / reg / OT payroll sheet data against PG18 as payroll_app. Overtime rupiah = Σ OT components in
// the detail (T21-T31), for an Executive (NAS x2) and a non-Executive.
const f2YYMM = 203609

func TestReport_AdditionalRegOvertime(t *testing.T) {
	seedReportRun(t, f2YYMM, "APPROVED")
	y := itoa(f2YYMM)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','Executive'),(1,'ZREP0002','SOLO','Rep Dua','ZREP0002','Staff')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_level = EXCLUDED.pe_level`,
		`UPDATE payroll.pyr_salary_head SET psh_rate_perjam = 10000.50,
		   psh_jam_lembur = CASE psh_nik WHEN 'ZREP0001' THEN '{"lembur1": 3, "nas1": 4, "nas2": 4, "nas3": 4}'::jsonb
		     ELSE '{"lembur1": 3, "nas1": 4, "nas2": 6, "nas3": 8}'::jsonb END
		 WHERE psh_yymm = ` + y,
		// OT components of the detail as the engine would write them: Σ round(paid x rate)
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount)
		 SELECT psh_run_id, psh_nik, 'Tunjangan'::payroll.comp_type, c.id, ROUND(c.h * 10000.50, 2)
		 FROM payroll.pyr_salary_head, (VALUES (21,3::numeric),(26,4),(27,4),(28,4)) c(id,h)
		 WHERE psh_yymm = ` + y + ` AND psh_nik = 'ZREP0001'
		 UNION ALL SELECT psh_run_id, psh_nik, 'Tunjangan'::payroll.comp_type, c.id, ROUND(c.h * 10000.50, 2)
		 FROM payroll.pyr_salary_head, (VALUES (21,3::numeric),(26,4),(27,6),(28,8)) c(id,h)
		 WHERE psh_yymm = ` + y + ` AND psh_nik = 'ZREP0002'
		 UNION ALL SELECT psh_run_id, psh_nik, 'Tunjangan'::payroll.comp_type, 1, 7000000
		 FROM payroll.pyr_salary_head WHERE psh_yymm = ` + y + ` AND psh_nik = 'ZREP0002'`,
		`INSERT INTO payroll.pyr_addition (pa_company_id, pa_yymm, pa_nik, pa_division, pa_type, pa_id, pa_nama, pa_compnt_name, pa_compnt_sts, pa_compnt_tax, pa_amount, pa_remarks)
		 VALUES (1,` + y + `,'ZREP0002','SOLO','Tunjangan',100,'Rep Dua','Additional Earning','F',2,250000,'Award')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	var d report.RecoData
	err := svc.ExportReco(ctxFor(t, userRW), report.Query{CompanyID: 1, YYMM: f2YYMM, Division: "SOLO"}, encKey,
		func(r report.RecoData) (int, error) { d = r; return len(r.Rows), nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Additions) != 1 || !d.Additions[0].Amount.Equal(decimal.NewFromInt(250000)) || d.Additions[0].Remarks != "Award" {
		t.Fatalf("additions %+v", d.Additions)
	}
	if len(d.Reg) != 2 || !d.Reg[1].Amt[0].Equal(decimal.NewFromInt(7000000)) || !d.Reg[1].Total().Equal(decimal.NewFromInt(7000000)) {
		t.Fatalf("reg %+v", d.Reg)
	}
	if len(d.Overtime) != 2 {
		t.Fatalf("overtime rows %d", len(d.Overtime))
	}
	for _, o := range d.Overtime {
		var sum decimal.Decimal
		if err := ownDB.QueryRow(`SELECT COALESCE(SUM(d.psd_amount),0)::text FROM payroll.pyr_salary_detail d JOIN payroll.pyr_run r ON r.pr_id = d.psd_run_id
		  WHERE r.pr_yymm = $1 AND r.pr_kind='ENGINE' AND d.psd_nik = $2 AND d.psd_type='Tunjangan' AND d.psd_id BETWEEN 21 AND 31`, f2YYMM, o.NIK).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		if !o.TotalRupiah().Equal(sum) {
			t.Fatalf("%s OT rupiah %s != detail %s", o.NIK, o.TotalRupiah(), sum)
		}
	}
	// Executive NAS x2: paid 4 each -> actual 2 each; non-Executive paid 4/6/8 -> actual 2/2/2.
	for _, o := range d.Overtime {
		if !o.Actual[2].Equal(decimal.NewFromInt(2)) || (o.NIK == "ZREP0001" && !o.Actual[4].Equal(decimal.NewFromInt(2))) ||
			(o.NIK == "ZREP0002" && !o.Actual[4].Equal(decimal.NewFromInt(2))) {
			t.Fatalf("%s actual %v", o.NIK, o.Actual)
		}
	}
}

// T071: OvertimeFile against PG18 as payroll_app: per-dept workbook from psh_jam_lembur (Executive NAS ÷ 2), dept filter,
// unknown dept = ErrNoRows with no audit row, and the audit row holds counts and flags only (no NIK, name, or amount).
func TestReport_OvertimeFile(t *testing.T) {
	const yymm = 203802
	seedReportRun(t, yymm, "OPEN")
	y := itoa(yymm)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','Executive'),(1,'ZREP0002','SOLO','Rep Dua','ZREP0002','Staff')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_level = EXCLUDED.pe_level`,
		`UPDATE payroll.pyr_salary_head SET psh_rate_perjam = 10000.50,
		   psh_dept = CASE psh_nik WHEN 'ZREP0001' THEN 'PROD' ELSE 'QC' END,
		   psh_jam_lembur = '{"lembur1": 3, "nas1": 4}'::jsonb WHERE psh_yymm = ` + y,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	ctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: yymm, Division: "SOLO", AllowOpen: true}

	f, err := svc.OvertimeFile(ctx, q, "")
	if err != nil || f.Rows != 2 || f.Name != "overtime_SOLO_"+y+".xlsx" {
		t.Fatalf("all depts: %+v err=%v", f, err)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(f.Content))
	if err != nil {
		t.Fatal(err)
	}
	sum, _ := wb.GetRows(report.SheetSummary) //nolint:errcheck // content checked
	if len(sum) != 4 || sum[1][0] != "PROD" || sum[2][0] != "QC" || sum[3][1] != "2" {
		t.Fatalf("ringkasan %v", sum)
	}
	if f, err = svc.OvertimeFile(ctx, q, "QC"); err != nil || f.Rows != 1 {
		t.Fatalf("dept QC: %+v err=%v", f, err)
	}
	if _, err = svc.OvertimeFile(ctx, q, "NOPE"); !errors.Is(err, report.ErrNoRows) {
		t.Fatalf("unknown dept: err=%v", err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='overtime'
	  AND pal_after->>'yymm'='`+y+`'`); got != "2" {
		t.Fatalf("audit rows = %s, want 2 (the empty export is not audited)", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='overtime'
	  AND (pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%Rep Satu%' OR pal_after::text LIKE '%30001%')`); got != "0" {
		t.Fatal("audit holds NIK, name, or amount")
	}
	q.AllowOpen = false
	if _, err = svc.OvertimeFile(ctx, q, ""); !errors.Is(err, report.ErrPeriodNotApproved) {
		t.Fatalf("OPEN without allow: err=%v", err)
	}
}

// T072: SalaryReconFile against PG18 as payroll_app. Fixed-income components only (P902 without pc_fix_income and T904
// with 'N' are ignored), the derived T903 (pc_base_component_sysid → T901) is merged into T901, ROUND(basis) half-up,
// Change / Add / Resigned, an old period without a run is ErrNoRun, and the audit row holds counts only.
func TestReport_SalaryReconFile(t *testing.T) {
	const before, after, noRun = 203905, 203906, 203904
	seedReportRun(t, before, "APPROVED")
	seedReportRun(t, after, "OPEN")
	b, a := itoa(before), itoa(after)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from, pc_status, pc_fix_income, pc_serial) VALUES
		 (1,'T901','Tunjangan','Rep Gaji',200001,'ACTIVE','Y',2),(1,'P902','Potongan','Rep BPJS',200001,'ACTIVE',NULL,1),
		 (1,'T904','Tunjangan','Rep Lembur',200001,'ACTIVE','N',9)
		 ON CONFLICT (pc_company_id, pc_code) DO UPDATE SET pc_fix_income = EXCLUDED.pc_fix_income`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from, pc_status, pc_fix_income, pc_base_component_sysid)
		 SELECT 1,'T903','Tunjangan','Rep Gaji Dirumahkan',200001,'ACTIVE','A',pc_sysid FROM payroll.pyr_component WHERE pc_company_id=1 AND pc_code='T901'
		 ON CONFLICT (pc_company_id, pc_code) DO NOTHING`,
		`UPDATE payroll.pyr_salary_detail d SET psd_basis_amount = CASE d.psd_nik WHEN 'ZREP0001' THEN 1000.50 ELSE 500 END
		 FROM payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + b + ` AND d.psd_id = 901`,
		`UPDATE payroll.pyr_salary_detail d SET psd_basis_amount = 1000.40, psd_amount = 1000.40
		 FROM payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + a + ` AND d.psd_id = 901 AND d.psd_nik = 'ZREP0001'`,
		`DELETE FROM payroll.pyr_salary_detail d USING payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + a + ` AND d.psd_nik = 'ZREP0002'`,
		`DELETE FROM payroll.pyr_salary_head WHERE psh_yymm = ` + a + ` AND psh_nik = 'ZREP0002'`,
		`INSERT INTO payroll.pyr_salary_head (psh_run_id, psh_company_id, psh_nik, psh_yymm, psh_division, psh_nama, psh_tot_tunjangan, psh_tot_potongan, psh_rounding)
		 SELECT pr_id,1,'ZREP0003',` + a + `,'SOLO','Rep Tiga',300,0,0 FROM payroll.pyr_run WHERE pr_yymm=` + a + ` AND pr_kind='ENGINE'`,
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_basis_amount)
		 SELECT pr_id,'ZREP0003','Tunjangan'::payroll.comp_type,901,300,300 FROM payroll.pyr_run WHERE pr_yymm=` + a + ` AND pr_kind='ENGINE'
		 UNION ALL SELECT pr_id,'ZREP0001','Tunjangan'::payroll.comp_type,903,200,200 FROM payroll.pyr_run WHERE pr_yymm=` + a + ` AND pr_kind='ENGINE'
		 UNION ALL SELECT pr_id,'ZREP0001','Tunjangan'::payroll.comp_type,904,777,777 FROM payroll.pyr_run WHERE pr_yymm=` + a + ` AND pr_kind='ENGINE'`,
		`UPDATE payroll.pyr_salary_detail d SET psd_basis_amount = 999 FROM payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + a + ` AND d.psd_id = 902`,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
		 VALUES (1,` + itoa(noRun) + `,'SOLO','2039-03-26','2039-04-25','OPEN')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	ctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: after, Division: "SOLO", AllowOpen: true}

	f, err := svc.SalaryReconFile(ctx, q, before)
	if err != nil || f.Rows != 3 || f.Name != "salary_recon_"+b+"_SOLO_"+a+".xlsx" {
		t.Fatalf("recon: %+v err=%v", f, err)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(f.Content))
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := wb.GetRows(report.SheetRecon) //nolint:errcheck // content checked
	// header row 4; ZREP0001 T901 1001 → 1200 (1000.40 + merged T903 200, ROUND 1000.50 = 1001), ZREP0002 Resigned 500, ZREP0003 Add 300
	if len(rc) != 7 ||
		rc[4][1] != "ZREP0001" || rc[4][4] != "T901" || rc[4][6] != "1001" || rc[4][7] != "1200" || rc[4][8] != "199" || rc[4][9] != report.ReconChange ||
		rc[5][1] != "ZREP0002" || rc[5][6] != "500" || rc[5][9] != report.ReconResigned ||
		rc[6][1] != "ZREP0003" || rc[6][7] != "300" || rc[6][9] != report.ReconAdd {
		t.Fatalf("recon sheet %v", rc)
	}
	sum, _ := wb.GetRows(report.SheetSummary) //nolint:errcheck // content checked
	if sum[6][1] != "1" || len(sum) != 11 {
		t.Fatalf("ringkasan (merged 1, no one-period component) %v", sum)
	}

	if _, err = svc.SalaryReconFile(ctx, q, noRun); !errors.Is(err, report.ErrNoRun) {
		t.Fatalf("old period without run: err=%v", err)
	}
	if _, err = svc.SalaryReconFile(ctx, q, after); !errors.Is(err, report.ErrReconBefore) {
		t.Fatalf("yymm_before = yymm: err=%v", err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='salary_recon'
	  AND pal_after->>'yymm'='`+a+`' AND pal_after->>'yymm_before'='`+b+`' AND pal_after->>'recon_change'='1' AND pal_after->>'recon_add'='1'
	  AND pal_after->>'recon_resigned'='1' AND pal_after->>'period_status'='OPEN' AND pal_after->>'period_status_before'='APPROVED'`); got != "1" {
		t.Fatalf("audit rows = %s, want 1 (failed exports are not audited)", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='salary_recon'
	  AND (pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%Rep %' OR pal_after::text LIKE '%1200%')`); got != "0" {
		t.Fatal("audit holds NIK, name, or amount")
	}
	q.AllowOpen = false
	if _, err = svc.SalaryReconFile(ctx, q, before); !errors.Is(err, report.ErrPeriodNotApproved) {
		t.Fatalf("OPEN without allow: err=%v", err)
	}
}

// T074 (D-87 (6a)): SALARY005 also reads the ACTIVE LEGACY run of the initial load (either or both sides), the audit
// row labels the run kind of each side, and reco, bank, slip, and overtime still find no run in a LEGACY-only period.
func TestReport_SalaryReconFile_Legacy(t *testing.T) {
	const legacyBefore, engineAfter, legacyAfter = 204001, 204002, 204003
	seedReportRun(t, legacyBefore, "APPROVED")
	seedReportRun(t, engineAfter, "OPEN")
	seedReportRun(t, legacyAfter, "APPROVED")
	lb, ea, la := itoa(legacyBefore), itoa(engineAfter), itoa(legacyAfter)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from, pc_status, pc_fix_income, pc_serial) VALUES
		 (1,'T901','Tunjangan','Rep Gaji',200001,'ACTIVE','Y',2)
		 ON CONFLICT (pc_company_id, pc_code) DO UPDATE SET pc_fix_income = EXCLUDED.pc_fix_income`,
		`UPDATE payroll.pyr_salary_detail d SET psd_basis_amount = d.psd_amount
		 FROM payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm IN (` + lb + `,` + ea + `,` + la + `)`,
		`UPDATE payroll.pyr_salary_detail d SET psd_basis_amount = 1100
		 FROM payroll.pyr_run r WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + ea + ` AND d.psd_id = 901 AND d.psd_nik = 'ZREP0001'`,
		`UPDATE payroll.pyr_run SET pr_kind = 'LEGACY' WHERE pr_company_id = 1 AND pr_division = 'SOLO' AND pr_yymm IN (` + lb + `,` + la + `)`,
		// the initial load leaves its LEGACY periods CLOSED (D-68)
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_division = 'SOLO' AND pp_yymm IN (` + lb + `,` + la + `)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	ctx := ctxFor(t, userRW)

	// LEGACY before, ENGINE after: ZREP0001 T901 1000 → 1100 is the only Change.
	q := report.Query{CompanyID: 1, YYMM: engineAfter, Division: "SOLO", AllowOpen: true}
	f, err := svc.SalaryReconFile(ctx, q, legacyBefore)
	if err != nil || f.Rows != 1 {
		t.Fatalf("legacy vs engine: %+v err=%v", f, err)
	}
	// LEGACY on both sides: identical runs, a headers-only workbook.
	q.YYMM = legacyAfter
	if f, err = svc.SalaryReconFile(ctx, q, legacyBefore); err != nil || f.Rows != 0 {
		t.Fatalf("legacy vs legacy: %+v err=%v", f, err)
	}
	for _, c := range []struct{ after, before, kindBefore, kindAfter string }{{ea, lb, "LEGACY", "ENGINE"}, {la, lb, "LEGACY", "LEGACY"}} {
		if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='salary_recon'
		  AND pal_after->>'yymm'='`+c.after+`' AND pal_after->>'yymm_before'='`+c.before+`'
		  AND pal_after->>'run_kind_before'='`+c.kindBefore+`' AND pal_after->>'run_kind_after'='`+c.kindAfter+`'`); got != "1" {
			t.Fatalf("audit %s vs %s: rows = %s, want 1 with run kind labels; %s", c.before, c.after, got,
				scalar(t, `SELECT string_agg(pal_after::text, ' | ') FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='salary_recon' AND pal_after->>'yymm'='`+c.after+`'`))
		}
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='salary_recon'
	  AND pal_after->>'yymm' IN ('`+ea+`','`+la+`') AND (pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%Rep %' OR pal_after::text LIKE '%1100%')`); got != "0" {
		t.Fatal("audit holds NIK, name, or amount")
	}

	// Every other report (and so every payment file) stays ENGINE-only: a LEGACY-only period has no run.
	q = report.Query{CompanyID: 1, YYMM: legacyAfter, Division: "SOLO", AllowOpen: true}
	checks := map[string]error{
		"reco":           svc.ExportReco(ctx, q, encKey, func(report.RecoData) (int, error) { return 0, nil }),
		"bank":           svc.ExportBank(ctx, q, encKey, report.MandiriBank, func(report.BankData) (int, error) { return 0, nil }),
		"recon-komponen": svc.Export(ctx, "recon-komponen", q, func(report.RunData) (int, error) { return 0, nil }),
	}
	_, checks["overtime"] = svc.OvertimeFile(ctx, q, "")
	_, checks["slip"] = svc.ExportSlips(ctx, q, report.SlipConfig{PIIKey: encKey}, report.SlipOptions{OutDir: t.TempDir(), PeriodName: "x"})
	for name, err := range checks {
		if !errors.Is(err, report.ErrNoRun) {
			t.Errorf("%s on a LEGACY-only period: err=%v, want ErrNoRun", name, err)
		}
	}
}
