package e2e

import (
	"bytes"
	"errors"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
)

// T106 (D-92 (3)(4)(6a)): PPHSLIP01 against PG18 as payroll_app. 2041 SOLO: January LEGACY CLOSED, February and March
// ENGINE CLOSED, April ENGINE APPROVED (not shown), a CLOSED THR event and a DRAFT Bonus, pyr_tax_adj, one component paid
// by the company, and JAKARTA rows of the same NIK that must not be read. Every cell is checked against Σ ROUND per line.
func TestReport_PPHAnnual(t *testing.T) {
	const jan, feb, mar, apr = 204101, 204102, 204103, 204104
	for _, m := range []int{jan, feb, mar, apr} {
		seedReportRun(t, m, "APPROVED")
	}
	months := "(" + itoa(jan) + "," + itoa(feb) + "," + itoa(mar) + "," + itoa(apr) + ")"
	run := func(m int) string {
		return `(SELECT pr_id FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm=` + itoa(m) + `)`
	}
	t.Cleanup(func() { dropPPHAnnualSeed(t) }) // before the inserts: a failed seed is cleaned up too
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','Staff'),(1,'ZREP0002','SOLO','Rep Dua','ZREP0002','Staff'),
		        (1,'ZREP0001','JAKARTA','Rep Satu Jkt','ZREP0001','Staff')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO NOTHING`,
		// a later placement of ZREP0001 in scope (pe_prev_employee_id): a note only, nothing merged (D-92 (6a))
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level, pe_prev_employee_id)
		 SELECT 1,'ZPPHOLD','SOLO','Rep Lama','ZPPHOLD','Staff',pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_division='SOLO' AND pe_nik='ZREP0001'`,
		// D-108 (2)(b), T196: ZREP0002 has no NPWP and no chain; another SOLO placement shares its KTP hash (synthetic bytes):
		// the effective key COALESCE(npwp, ktp) matches, so only the note changes (the row stays per NIK).
		`UPDATE payroll.pyr_employee SET pe_ktp_hash = decode(repeat('ab', 32), 'hex') WHERE pe_company_id=1 AND pe_division='SOLO' AND pe_nik='ZREP0002'`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level, pe_ktp_hash)
		 VALUES (1,'ZPPHKTP','SOLO','Rep KTP','ZPPHKTP','Staff',decode(repeat('ab', 32), 'hex'))`,
		`UPDATE payroll.pyr_salary_detail SET psd_tax = 2 WHERE psd_id = 901 AND psd_run_id IN (SELECT pr_id FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm IN ` + months + `)`,
		`UPDATE payroll.pyr_salary_detail SET psd_amount = 1000.50 WHERE psd_id = 901 AND psd_nik = 'ZREP0001' AND psd_run_id = ` + run(jan),
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_tax, psd_tax_paid_company, psd_description) VALUES
		 (` + run(jan) + `,'ZREP0001','Potongan',1,30.40,NULL,NULL,'PPh 21'),
		 (` + run(feb) + `,'ZREP0001','Potongan',1,30.40,NULL,NULL,'PPh 21'),
		 (` + run(mar) + `,'ZREP0001','Potongan',1,30.50,NULL,NULL,'PPh 21'),
		 (` + run(feb) + `,'ZREP0001','Potongan',4,20,NULL,NULL,'JHT'),
		 (` + run(mar) + `,'ZREP0001','Potongan',5,12,NULL,NULL,'PPh perusahaan'),
		 (` + run(mar) + `,'ZREP0001','Tunjangan',75,500,2,'N','THR gaji'),
		 (` + run(mar) + `,'ZREP0001','Tunjangan',903,300.49,2,'Y','Tunj ditanggung'),
		 (` + run(apr) + `,'ZREP0001','Potongan',1,77,NULL,NULL,'PPh 21')`,
		`UPDATE payroll.pyr_run SET pr_kind = 'LEGACY' WHERE pr_company_id = 1 AND pr_division = 'SOLO' AND pr_yymm = ` + itoa(jan),
		`INSERT INTO payroll.pyr_tax_adj (pta_company_id, pta_yymm, pta_division, pta_nik, pta_type, pta_nama, pta_reason, pta_amount) VALUES
		 (1,` + itoa(mar) + `,'SOLO','ZREP0001','Tunjangan','Rep Satu','koreksi',50.50),(1,` + itoa(mar) + `,'SOLO','ZREP0001','Potongan','Rep Satu','koreksi',20),
		 (1,` + itoa(mar) + `,'JAKARTA','ZREP0001','Tunjangan','Rep Satu','lain',999),
		 (1,` + itoa(apr) + `,'SOLO','ZREP0001','Tunjangan','Rep Satu','belum CLOSED',333),(1,` + itoa(apr) + `,'SOLO','ZREP0001','Potongan','Rep Satu','belum CLOSED',44)`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_division = 'SOLO' AND pp_yymm IN (` + itoa(jan) + `,` + itoa(feb) + `,` + itoa(mar) + `)`,
		`INSERT INTO payroll.pyr_thr_event (pte_company_id, pte_division, pte_kind, pte_yymm, pte_event_date, pte_description, created_by) VALUES
		 (1,'SOLO','THR',` + itoa(mar) + `,'2041-03-10','THR','t'),(1,'SOLO','BONUS',` + itoa(apr) + `,'2041-04-10','Bonus draft','t'),
		 (1,'JAKARTA','THR',` + itoa(mar) + `,'2041-03-10','THR Jkt','t')`,
		`INSERT INTO payroll.pyr_thr_run (ptr_event_id, ptr_kind, ptr_status)
		 SELECT pte_id, 'LEGACY', 'ACTIVE' FROM payroll.pyr_thr_event WHERE pte_company_id = 1 AND pte_yymm BETWEEN 204101 AND 204112`,
		`INSERT INTO payroll.pyr_thr_detail (ptd_run_id, ptd_employee_id, ptd_nik, ptd_type, ptd_id, ptd_amount, ptd_meta)
		 SELECT r.ptr_id, e.pe_id, 'ZREP0001', v.typ::payroll.comp_type, v.id, v.amt, '{"legacy_unmapped":true}'::jsonb
		 FROM (VALUES ('SOLO',` + itoa(mar) + `,'Tunjangan',1,2000.50),('SOLO',` + itoa(mar) + `,'Potongan',1,100.40),
		              ('SOLO',` + itoa(mar) + `,'Potongan',32,10),('SOLO',` + itoa(apr) + `,'Tunjangan',1,777),
		              ('JAKARTA',` + itoa(mar) + `,'Tunjangan',1,888)) v(div,yymm,typ,id,amt)
		 JOIN payroll.pyr_thr_event ev ON ev.pte_company_id = 1 AND ev.pte_division = v.div AND ev.pte_yymm = v.yymm
		 JOIN payroll.pyr_thr_run r ON r.ptr_event_id = ev.pte_id
		 JOIN payroll.pyr_employee e ON e.pe_company_id = 1 AND e.pe_division = v.div AND e.pe_nik = 'ZREP0001'`,
		`UPDATE payroll.pyr_thr_event ev SET pte_active_run_id = r.ptr_id, pte_status = CASE WHEN ev.pte_kind = 'BONUS' THEN 'DRAFT' ELSE 'CLOSED' END
		 FROM payroll.pyr_thr_run r WHERE r.ptr_event_id = ev.pte_id AND ev.pte_company_id = 1 AND ev.pte_yymm BETWEEN 204101 AND 204112`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	ctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: feb, Division: "SOLO"}

	f, err := svc.PPHAnnualFile(ctx, q)
	if err != nil || f.Rows != 2 || f.Name != "pph_annual_SOLO_2041.xlsx" {
		t.Fatalf("pph annual: %+v err=%v", f, err)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(f.Content))
	if err != nil {
		t.Fatal(err)
	}
	// Ringkasan: header row 5, ZREP0001 row 6, ZREP0002 row 7. Columns C..N bruto, O..Z P1, AA..AL P5, AM..AR THR/Bonus/adj,
	// AS..AU totals, AV note. Bruto Jan = ROUND(1000.50) = 1001, Feb = 1000 − P4 20 = 980, Mar = 1000 (T75 and the
	// company-paid T903 left out), April APPROVED = empty. THR = ROUND(2000.50) = 2001, PPh THR ROUND(100.40) = 100 (no 32
	// is not PPh), adj 51/20 (April APPROVED adj 333/44 left out); JAKARTA (THR 888, adj 999) and the DRAFT Bonus are not read.
	want := map[string]string{
		"A6": "ZREP0001", "C6": "1001", "D6": "980", "E6": "1000", "F6": "",
		"O6": "30", "P6": "30", "Q6": "31", "R6": "", "AC6": "12",
		"AM6": "2001", "AN6": "100", "AO6": "0", "AQ6": "51", "AR6": "20",
		"AS6": "5033", "AT6": "191", "AU6": "12", "AV6": "ada penempatan lain (tidak digabung, D-92 (6a))",
		"A7": "ZREP0002", "C7": "500", "E7": "500", "AS7": "1500", "AT7": "0", "AV7": "ada penempatan lain (tidak digabung, D-92 (6a))",
		"C9": "LEGACY", "D9": "ENGINE", "E9": "ENGINE", "F9": "belum CLOSED (APPROVED)", "G9": "belum ada periode",
	}
	for c, w := range want {
		if got, _ := wb.GetCellValue(report.SheetSummary, c); got != w { //nolint:errcheck // compared
			t.Errorf("Ringkasan %s = %q, want %q", c, got, w)
		}
	}
	detail := sheetRows(t, wb, report.SheetPPHDetail)
	// Detail: ZREP0001 T901 (1001, 1000, 1000), T75 (Mar 500), THR T1 (2001); ZREP0002 T901 (500 ×3); then the total row
	checkLine(t, detail, "ZREP0001", report.PPHSourceSalary, "901", map[int]string{6: "1001", 7: "1000", 8: "1000", 9: "", 20: "3001"})
	checkLine(t, detail, "ZREP0001", report.PPHSourceSalary, "75", map[int]string{6: "", 8: "500", 20: "500"})
	checkLine(t, detail, "ZREP0001", report.PPHSourceTHR, "1", map[int]string{18: "2001", 20: "2001"})
	checkLine(t, detail, "ZREP0002", report.PPHSourceSalary, "901", map[int]string{6: "500", 20: "1500"})
	total := scalar(t, `SELECT (SUM(ROUND(d.psd_amount)) + 2001)::text FROM payroll.pyr_salary_detail d JOIN payroll.pyr_run r ON r.pr_id = d.psd_run_id
	  WHERE r.pr_company_id = 1 AND r.pr_division = 'SOLO' AND r.pr_yymm IN (`+itoa(jan)+`,`+itoa(feb)+`,`+itoa(mar)+`)
	    AND d.psd_tax = 2 AND COALESCE(d.psd_tax_paid_company, 'N') <> 'Y'`)
	checkLine(t, detail, "Total", "", "", map[int]string{6: "1501", 20: total})
	company := sheetRows(t, wb, report.SheetPPHCompany)
	checkLine(t, company, "ZREP0001", report.PPHSourceSalary, "903", map[int]string{8: "300", 20: "300"})
	if len(company) != 9 { // 5 title/header rows, 1 line, total, blank, footer
		t.Errorf("Ditanggung rows %d: %v", len(company), company)
	}

	// audit: counts, months, and run kinds only
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='pph_annual'
	  AND pal_after->>'yymm'='`+itoa(feb)+`' AND pal_after->>'months_closed'='3' AND pal_after->>'baris'='2'
	  AND pal_after->'run_kinds'->>0='LEGACY' AND pal_after->'run_kinds'->>2='ENGINE' AND pal_after->'run_kinds'->>3=''`); got != "1" {
		t.Fatalf("audit rows = %s; %s", got, scalar(t, `SELECT string_agg(pal_after::text, ' | ') FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='pph_annual'`))
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='pph_annual'
	  AND (pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%Rep %' OR pal_after::text LIKE '%5033%' OR pal_after::text LIKE '%2001%')`); got != "0" {
		t.Fatal("audit holds NIK, name, or amount")
	}

	// D-134 (1): identities are a union. ZPPHKTP gets its own 15-digit NPWP but keeps the KTP of ZREP0002: still one subject
	// (note). With another KTP too, nothing links them: no note. A failing build rolls back, nothing is audited.
	errStop := errors.New("stop before audit")
	notes := func() map[string]bool {
		other := map[string]bool{}
		if err := svc.ExportPPHAnnual(ctx, q, func(d report.PPHAnnualData) (int, error) {
			for _, e := range d.Emps {
				other[e.NIK] = e.OtherPlacement
			}
			return 0, errStop
		}); !errors.Is(err, errStop) {
			t.Fatalf("export: %v", err)
		}
		return other
	}
	if _, err = ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_npwp_hash = decode(repeat('cd', 32), 'hex'), pe_npwp_kind = 15 WHERE pe_company_id=1 AND pe_nik='ZPPHKTP'`); err != nil {
		t.Fatal(err)
	}
	if other := notes(); !other["ZREP0001"] || !other["ZREP0002"] {
		t.Fatalf("NPWP15 + same KTP: other=%v", other)
	}
	if _, err = ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_ktp_hash = decode(repeat('ef', 32), 'hex') WHERE pe_company_id=1 AND pe_nik='ZPPHKTP'`); err != nil {
		t.Fatal(err)
	}
	if other := notes(); !other["ZREP0001"] || other["ZREP0002"] {
		t.Fatalf("no shared identity: other=%v", other)
	}

	// a year without a CLOSED month, and a caller without SOLO in scope, find nothing (and audit nothing)
	if _, err = svc.PPHAnnualFile(ctx, report.Query{CompanyID: 1, YYMM: 204201, Division: "SOLO"}); !errors.Is(err, report.ErrNoRun) {
		t.Fatalf("year without CLOSED month: err=%v", err)
	}
	if _, err = svc.PPHAnnualFile(ctxFor(t, userJkt), q); !errors.Is(err, report.ErrNoRun) {
		t.Fatalf("JAKARTA caller on SOLO: err=%v", err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='pph_annual'`); got != "1" {
		t.Fatalf("audit rows = %s, want 1 (failed exports are not audited)", got)
	}
}

// dropPPHAnnualSeed removes the 2041 THR events, the extra placement, and the JAKARTA employee again: later tests delete
// the ZREP employees, which the THR lines reference. The CLOSED guard is switched off inside one owner transaction only.
func dropPPHAnnualSeed(t *testing.T) {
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
		`UPDATE payroll.pyr_thr_event SET pte_active_run_id = NULL WHERE pte_company_id = 1 AND pte_yymm BETWEEN 204101 AND 204112`,
		`DELETE FROM payroll.pyr_thr_run r USING payroll.pyr_thr_event e
		 WHERE e.pte_id = r.ptr_event_id AND e.pte_company_id = 1 AND e.pte_yymm BETWEEN 204101 AND 204112`,
		`DELETE FROM payroll.pyr_thr_event WHERE pte_company_id = 1 AND pte_yymm BETWEEN 204101 AND 204112`,
		`ALTER TABLE payroll.pyr_thr_event ENABLE TRIGGER trg_guard_thr_event`,
		`ALTER TABLE payroll.pyr_thr_run ENABLE TRIGGER trg_guard_thr_run`,
		`ALTER TABLE payroll.pyr_thr_detail ENABLE TRIGGER trg_guard_thr_detail`,
		`UPDATE payroll.pyr_employee SET pe_ktp_hash = NULL WHERE pe_company_id = 1 AND pe_nik = 'ZREP0002'`,
		`DELETE FROM payroll.pyr_employee WHERE pe_company_id = 1 AND (pe_nik IN ('ZPPHOLD', 'ZPPHKTP') OR (pe_nik = 'ZREP0001' AND pe_division = 'JAKARTA'))`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func sheetRows(t *testing.T, wb *excelize.File, sheet string) [][]string {
	t.Helper()
	rows, err := wb.GetRows(sheet)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// checkLine finds the row of nik/source/component id (columns A, C, E; "Total" matches column A only) and compares the
// given 0-based columns (6..17 = Jan..Des, 18 THR, 19 BONUS, 20 Total).
func checkLine(t *testing.T, rows [][]string, nik, source, id string, want map[int]string) {
	t.Helper()
	at := func(r []string, i int) string {
		if i < len(r) {
			return r[i]
		}
		return ""
	}
	for _, r := range rows {
		if at(r, 0) != nik || at(r, 2) != source || at(r, 4) != id {
			continue
		}
		for c, w := range want {
			if got := at(r, c); got != w {
				t.Errorf("%s %s %s col %d = %q, want %q (row %v)", nik, source, id, c, got, w, r)
			}
		}
		return
	}
	t.Errorf("no row %s %s %s in %v", nik, source, id, rows)
}
