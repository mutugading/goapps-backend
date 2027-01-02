package etl

import (
	"context"
	"fmt"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres/empsyncdb"
)

// T242 (D-133): the HRIS sync derives pe_employment_status from HMEMD_HMEMPS_CODE and pe_cost_group from it plus
// the GoApps-managed department list pyr_dept_cost_group. Own company (HRC) so the other HRIS-sync tests keep
// their exact counts.
func TestSyncHRISEmp_EmploymentAndCostGroup(t *testing.T) {
	ctx := context.Background()
	var co int16
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('HRC','HRIS cost group test')
		ON CONFLICT (pco_code) DO UPDATE SET pco_name = EXCLUDED.pco_name RETURNING pco_company_id`).Scan(&co); err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		fmt.Sprintf(`INSERT INTO payroll.pyr_division_ref VALUES (%d,'SOLO','Solo'),(%d,'JAKARTA','Jakarta') ON CONFLICT DO NOTHING`, co, co),
		fmt.Sprintf(`INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code) VALUES (%d,'SOLO','MB')
			ON CONFLICT DO NOTHING`, co),
	}
	for i, nik := range []string{"P1", "P2", "C1", "C2", "R1", "U1"} {
		dept := "D1"
		if nik == "P2" || nik == "C2" {
			dept = "MB"
		}
		resign := "NULL"
		if nik == "R1" {
			resign = "'2026-06-30'"
		}
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO payroll.pyr_employee (pe_company_id, pe_division, pe_nik, pe_nama, pe_orion_sub_acnt,
			pe_hris_sys_id, pe_dept_id, pe_birth_date, pe_date_join, pe_resign_date, pe_sts_payroll, pe_employment_status, pe_cost_group)
			VALUES (%d,'SOLO','%s','Nama %s','%s','HRCSLO%d','%s','1990-01-02','2015-03-04',%s,2,
			        CASE WHEN '%s'='R1' THEN 'PERMANENT' END, CASE WHEN '%s'='R1' THEN 'MGT' END)`, co, nik, nik, nik, i+1, dept, resign, nik, nik))
	}
	for _, q := range stmts {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	row := func(sys, nik, dept, code string) etl.HRISEmpRow {
		r := hrisEmpRow(sys, nik, etl.DivSolo)
		r.CompanyID, r.DeptID, r.EmpStatus = "HRC", dept, code
		return r
	}
	// R1 resigned in payroll: the work status follows HRIS, the cost group stays MGT.
	rs := hrisEmpRow("HRCSLO5", "R1", etl.DivSolo)
	rs.CompanyID, rs.DeptID, rs.EmpStatus, rs.ResignDate = "HRC", "D1", "02", hday("2026-06-30")
	src := &fakeHRIS{rows: []etl.HRISEmpRow{
		row("HRCSLO1", "P1", "D1", "01"), row("HRCSLO2", "P2", "MB", "01"),
		row("HRCSLO3", "C1", "D1", "02"), row("HRCSLO4", "C2", "MB", "02"),
		rs, row("HRCSLO6", "U1", "D1", "05"), // 05 Daily: unknown to D-133, reported and not guessed
	}}
	o := hrisOpts(co)
	o.Apply = true
	res, err := empsyncdb.SyncHRISEmp(ctx, etlDB, src, o)
	if err != nil || !res.Applied {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if res.Counts["EMP_STATUS_UNKNOWN"] != 1 {
		t.Fatalf("status 05 must be reported once: %+v", res.Counts)
	}
	for nik, want := range map[string]string{
		"P1": "PERMANENT|MGT", "P2": "PERMANENT|MB", "C1": "CONTRACT|CONTRACT", "C2": "CONTRACT|CONTRACT",
		"R1": "CONTRACT|MGT", "U1": "|",
	} {
		got := scalar(t, fmt.Sprintf(`SELECT coalesce(pe_employment_status,'')||'|'||coalesce(pe_cost_group,'') FROM payroll.pyr_employee
			WHERE pe_company_id=%d AND pe_nik='%s'`, co, nik))
		if got != want {
			t.Errorf("%s: got %q want %q", nik, got, want)
		}
	}
	// Second run: idempotent.
	res, err = empsyncdb.SyncHRISEmp(ctx, etlDB, src, o)
	if err != nil || res.Writes() != 0 {
		t.Fatalf("2nd run writes %d err %v", res.Writes(), err)
	}
}
