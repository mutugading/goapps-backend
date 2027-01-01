package e2e

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// a1Line is one salary detail line of the A1 fixture.
type a1Line struct {
	nik, typ string
	id       int
	amt      string
	tax2     bool
}

// seedA1Month seeds one ENGINE run (period, snapshot, run, heads, details) of company co, division div; status is set last.
func seedA1Month(t *testing.T, co, yymm int, div, status string, lines []a1Line) {
	t.Helper()
	key := fmt.Sprintf("a1-%d-%d-%s", co, yymm, div)
	stmts := []string{
		fmt.Sprintf(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
		 VALUES (%d,%d,'%s','2054-01-01','2054-01-31','OPEN')`, co, yymm, div),
		fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 VALUES (%d,%d,'%s','{1}','%s',true)`, co, yymm, div, key),
		fmt.Sprintf(`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 SELECT %d,%d,'%s','2054-01-26',1,pas_snapshot_id,'ACTIVE','ENGINE' FROM payroll.pyr_att_snapshot WHERE pas_checksum='%s'`, co, yymm, div, key),
	}
	run := fmt.Sprintf(`(SELECT pr_id FROM payroll.pyr_run WHERE pr_company_id=%d AND pr_yymm=%d AND pr_division='%s')`, co, yymm, div)
	heads := map[string]bool{}
	for _, l := range lines {
		if !heads[l.nik] {
			heads[l.nik] = true
			stmts = append(stmts, fmt.Sprintf(`INSERT INTO payroll.pyr_salary_head (psh_run_id, psh_company_id, psh_nik, psh_yymm, psh_division, psh_nama,
			 psh_tot_tunjangan, psh_tot_potongan, psh_rounding) VALUES (%s,%d,'%s',%d,'%s','x',0,0,0)`, run, co, l.nik, yymm, div))
		}
		tax := "NULL"
		if l.tax2 {
			tax = "2"
		}
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_tax)
		 VALUES (%s,'%s','%s',%d,%s,%s)`, run, l.nik, l.typ, l.id, l.amt, tax))
	}
	stmts = append(stmts, fmt.Sprintf(`UPDATE payroll.pyr_period SET pp_status='%s' WHERE pp_company_id=%d AND pp_yymm=%d AND pp_division='%s'`,
		status, co, yymm, div))
	for _, q := range stmts {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
}

func dropA1Data(t *testing.T, co2 string) {
	t.Helper()
	const yr = `BETWEEN 205401 AND 205412`
	for _, q := range []string{
		`UPDATE payroll.pyr_period SET pp_status='OPEN' WHERE pp_yymm ` + yr + ` AND pp_status='CLOSED'`,
		`DELETE FROM payroll.pyr_salary_detail WHERE psd_run_id IN (SELECT pr_id FROM payroll.pyr_run WHERE pr_yymm ` + yr + `)`,
		`DELETE FROM payroll.pyr_salary_head WHERE psh_yymm ` + yr,
		`DELETE FROM payroll.pyr_run WHERE pr_yymm ` + yr,
		`DELETE FROM payroll.pyr_att_snapshot WHERE pas_yymm ` + yr,
		`DELETE FROM payroll.pyr_period WHERE pp_yymm ` + yr,
		`DELETE FROM payroll.pyr_a1_line_map WHERE pam_year = 2054`,
		`UPDATE payroll.pyr_employee SET pe_prev_employee_id = NULL WHERE pe_nik LIKE 'ZA1%'`,
		`DELETE FROM payroll.pyr_employee WHERE pe_nik LIKE 'ZA1%'`,
		`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id = ` + co2,
		`DELETE FROM payroll.pyr_company WHERE pco_company_id = ` + co2,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Errorf("cleanup: %v\n%s", err, q)
		}
	}
}

// T228 (D-124 (2)(3)(4a), D-125) against PG18 as payroll_app. Tax year 2054, company 1:
// - ZA1OLD (NPWP H1) → ZA1NEW (no NPWP, pe_prev_employee_id): one subject through the chain;
// - ZA1X, ZA1Y (SOLO) and ZA1J (JAKARTA) share NPWP H2: one subject through the key, but ZA1J is outside a SOLO-only scope;
// - ZA1C1 (H3) → ZA1C2 (H4): two NPWPs (kind unknown = 16 digits) in one chain: split per placement, CEK TAX (D-134 (5));
// - ZA1MV also works in company 2 (same NPWP H5): moving company = separate bukti potong, company 2 never read;
// - SOLO June is APPROVED (not counted); JAKARTA December starts APPROVED (year refused while in scope).
func TestA1_Annual(t *testing.T) {
	co2 := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('A1X','A1 other') RETURNING pco_company_id::text`)
	t.Cleanup(func() { dropA1Data(t, co2) })
	h := func(b string) string { return `decode(repeat('` + b + `', 32), 'hex')` }
	npwp := `payroll.pgp_sym_encrypt('` + rawNPWP + `','` + encKey + `')`
	for _, q := range []string{
		`INSERT INTO payroll.pyr_division_ref VALUES (` + co2 + `,'SOLO','Solo')`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_npwp_enc) VALUES
		 (1,'ZA1OLD','SOLO','Ani Lama','x',` + h("a1") + `,` + npwp + `),
		 (1,'ZA1X','SOLO','Xena','x',` + h("a2") + `,NULL),(1,'ZA1Y','SOLO','Xena Baru','x',` + h("a2") + `,NULL),
		 (1,'ZA1J','JAKARTA','Xena Jkt','x',` + h("a2") + `,NULL),
		 (1,'ZA1C1','SOLO','Cici','x',` + h("a3") + `,NULL),
		 (1,'ZA1MV','SOLO','Moko','x',` + h("a5") + `,NULL),(` + co2 + `,'ZA1MV','SOLO','Moko 2','x',` + h("a5") + `,NULL)`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_hash, pe_prev_employee_id)
		 SELECT 1,'ZA1NEW','SOLO','Ani','x',NULL,pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='ZA1OLD'
		 UNION ALL SELECT 1,'ZA1C2','SOLO','Cici Baru','x',` + h("a4") + `,pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='ZA1C1'`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',901,'Rep Gaji',2) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, created_by) VALUES
		 (1,2054,'Tunjangan',901,'1','t'),(1,2054,'Tunjangan',902,'3','t'),(1,2054,'Potongan',14,'10','t')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	seedA1Month(t, 1, 205401, "SOLO", "CLOSED", []a1Line{
		{"ZA1OLD", "Tunjangan", 901, "1000.50", true}, {"ZA1OLD", "Potongan", 14, "20", false},
		{"ZA1X", "Tunjangan", 901, "100", true}, {"ZA1C1", "Tunjangan", 901, "10", true}, {"ZA1MV", "Tunjangan", 901, "70", true}})
	seedA1Month(t, 1, 205406, "SOLO", "APPROVED", []a1Line{{"ZA1OLD", "Tunjangan", 901, "5555", true}})
	seedA1Month(t, 1, 205412, "SOLO", "CLOSED", []a1Line{
		{"ZA1NEW", "Tunjangan", 901, "2000.49", true}, {"ZA1NEW", "Tunjangan", 902, "300", true}, {"ZA1NEW", "Potongan", 1, "50", false},
		{"ZA1Y", "Tunjangan", 901, "200", true}, {"ZA1C2", "Tunjangan", 901, "10", true}})
	seedA1Month(t, 1, 205412, "JAKARTA", "APPROVED", []a1Line{{"ZA1J", "Tunjangan", 901, "400", true}})
	var co2n int
	if _, err := fmt.Sscan(co2, &co2n); err != nil {
		t.Fatal(err)
	}
	seedA1Month(t, co2n, 205412, "SOLO", "CLOSED", []a1Line{{"ZA1MV", "Tunjangan", 901, "9999", true}})

	svc := report.NewService(appDB, auditinfra.NewWriter())
	q := report.Query{CompanyID: 1, YYMM: 205412, Division: "SOLO"}
	cfg := report.A1Config{PIIKey: encKey}
	both := ctxFor(t, userBoth)
	load := func(user string, c report.A1Config) (report.A1Data, error) {
		var d report.A1Data
		errStop := errors.New("stop")
		err := svc.A1Annual(ctxFor(t, user), q, c, func(x report.A1Data) (int, error) { d = x; return 0, errStop })
		if errors.Is(err, errStop) {
			err = nil
		}
		return d, err
	}

	// December of JAKARTA (in scope of user-both) is not CLOSED: refused, nothing audited
	if _, err := svc.A1File(both, q, cfg); !errors.Is(err, report.ErrA1NotClosed) {
		t.Fatalf("JAKARTA December APPROVED: err=%v", err)
	}
	// SOLO-only caller: JAKARTA is invisible, but ZA1J has income there → the X/Y subject is rejected, not merged silently
	d, err := load(userRW, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Rows) != 4 || len(d.Rejected) != 1 || d.Rejected[0].NIKs[0] != "ZA1X (SOLO)" ||
		d.Rejected[0].Reasons[0] != report.A1RejectOutOfScope {
		t.Fatalf("SOLO scope: rows=%+v rejected=%+v", d.Rows, d.Rejected)
	}
	if _, err = ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status='CLOSED' WHERE pp_company_id=1 AND pp_yymm=205412 AND pp_division='JAKARTA'`); err != nil {
		t.Fatal(err)
	}

	d, err = load(userBoth, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Draft || len(d.Rows) != 5 || len(d.Rejected) != 0 || strings.Join(d.Divisions, ",") != "JAKARTA,SOLO" || d.Conflicts() != 2 {
		t.Fatalf("draft=%v rows=%+v rejected=%+v divs=%v", d.Draft, d.Rows, d.Rejected, d.Divisions)
	}
	rows := map[string]report.A1Row{}
	for _, r := range d.Rows {
		rows[strings.Join(r.NIKs, ",")] = r
	}
	// D-134 (5): the C1/C2 conflict is split, each placement with its own sum and the CEK TAX flag, like the run YTD
	for _, nik := range []string{"ZA1C1 (SOLO)", "ZA1C2 (SOLO)"} {
		if c, ok := rows[nik]; !ok || !c.IDConflict || c.WiderThanYTD || c.Lines[0].String() != "10" {
			t.Fatalf("conflict split %s: %+v (rows %v)", nik, c, rows)
		}
	}
	// the PPh annual report reads the same split (fn_ytd_subject): ZA1C2 carries the CEK TAX note, Ani's chain does not
	var pph report.PPHAnnualData
	errStop := errors.New("stop")
	if err := svc.ExportPPHAnnual(both, q, func(x report.PPHAnnualData) (int, error) { pph = x; return 0, errStop }); !errors.Is(err, errStop) {
		t.Fatal(err)
	}
	conflict := map[string]bool{}
	for _, e := range pph.Emps {
		conflict[e.NIK] = e.IDConflict
	}
	if !conflict["ZA1C1"] || !conflict["ZA1C2"] || conflict["ZA1NEW"] || conflict["ZA1X"] {
		t.Fatalf("PPh annual conflict flags: %v", conflict)
	}
	ani, ok := rows["ZA1NEW (SOLO),ZA1OLD (SOLO)"]
	// line 1 = ROUND(1000.50) + ROUND(2000.49) = 1001 + 2000 (June APPROVED 5555 left out), line 3 = 300, line 10 = 20, PPh 50
	if !ok || ani.Lines[0].String() != "3001" || ani.Lines[2].String() != "300" || ani.Lines[7].String() != "20" ||
		ani.Bruto().String() != "3301" || ani.Gap().String() != "0" || ani.PPhPaid.String() != "50" || ani.Nama != "Ani" ||
		ani.TaxIDSource != "NPWP" || ani.TaxID == rawNPWP || !strings.HasSuffix(ani.TaxID, "1.000") ||
		ani.FirstYYMM != 205401 || ani.LastYYMM != 205412 {
		t.Fatalf("chain subject: %+v (rows %v)", ani, rows)
	}
	if x := rows["ZA1J (JAKARTA),ZA1X (SOLO),ZA1Y (SOLO)"]; x.Lines[0].String() != "700" {
		t.Fatalf("key subject: %+v (rows %v)", x, rows)
	}
	if mv := rows["ZA1MV (SOLO)"]; mv.Lines[0].String() != "70" {
		t.Fatalf("company move: company 2 must not be summed: %+v", mv)
	}

	// API: company of the division, file DRAFT, NPWP full only with payroll.slip.file.export; audit holds no NIK/amount/NPWP
	hd := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, nil)
	req := &payrollv1.ExportReportRequest{Yymm: 205412, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_A1}
	cell := func(perms []string, sheet, ref string) string {
		t.Helper()
		resp, err := hd.ExportReport(ctxFor(t, userBoth, perms...), req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetFileName() != "a1_1_2054.xlsx" || resp.GetRowCount() != 5 || resp.GetSkippedCount() != 0 {
			t.Fatalf("resp: %s rows=%d skipped=%d", resp.GetFileName(), resp.GetRowCount(), resp.GetSkippedCount())
		}
		wb, err := excelize.OpenReader(bytes.NewReader(resp.GetFileContent()))
		if err != nil {
			t.Fatal(err)
		}
		v, err := wb.GetCellValue(sheet, ref)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := cell(permsExport, report.SheetA1, "A1"); v != report.A1DraftLabel {
		t.Errorf("label = %q", v)
	}
	if v := cell(permsExport, report.SheetA1, "C9"); v == rawNPWP || !strings.HasSuffix(v, "1.000") {
		t.Errorf("masked NPWP: C9=%q", v)
	}
	if v := cell(permsExport, report.SheetA1, "Y5"); v != report.A1WiderFlag { // ZA1C1, column "Konflik identitas"
		t.Errorf("conflict flag: Y5=%q", v)
	}
	full := append([]string{"payroll.slip.file.export"}, permsExport...)
	// rows sorted by first "NIK (divisi)": ZA1C1 row 5, ZA1C2 row 6, ZA1J (JAKARTA)… row 7, ZA1MV row 8, ZA1NEW (Ani, NPWP)
	// row 9; column C = NPWP/NIK
	if v := cell(full, report.SheetA1, "C9"); v != rawNPWP {
		t.Errorf("unmasked NPWP: C9=%q", v)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='a1_annual'
	  AND pal_after->>'status'='DRAFT' AND pal_after->>'baris'='5' AND pal_after->>'skipped'='0' AND pal_after->>'konflik_identitas'='2'`); got != "4" {
		t.Fatalf("audit rows = %s; %s", got, scalar(t, `SELECT string_agg(pal_after::text, ' | ') FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='a1_annual'`))
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='a1_annual'
	  AND (pal_after::text LIKE '%ZA1%' OR pal_after::text LIKE '%3001%' OR pal_after::text LIKE '%901.000%')`); got != "0" {
		t.Fatal("audit holds NIK, amount or NPWP")
	}
	if got := scalar(t, `SELECT string_agg(pal_after->>'format', ',' ORDER BY pal_id) FROM payroll.pyr_audit_log WHERE pal_after->>'jenis'='a1_annual'`); got != "npwp_mask,npwp_mask,npwp_mask,npwp_full" {
		t.Fatalf("audit format = %s", got)
	}

	// Tax sign-off on every map row of company+year (D-125 (3)); payroll_app cannot set it itself
	if err = appDB.ScopedTx(both, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(both, `UPDATE payroll.pyr_a1_line_map SET pam_signed_off_at = now(), pam_signed_off_by = 'x'`)
		return e
	}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("app sign-off: err=%v", err)
	}
	if _, err = ownDB.Exec(`UPDATE payroll.pyr_a1_line_map SET pam_signed_off_at = now(), pam_signed_off_by = 'tax' WHERE pam_year = 2054`); err != nil {
		t.Fatal(err)
	}
	// D-127 (3)(5): still DRAFT, SOLO June APPROVED is listed and lines 9, 11, 12-23 are not computed; only the sign-off reason is gone
	if d, err = load(userBoth, cfg); err != nil || !d.Draft || !d.Signed || len(d.OpenMonths) != 1 || d.OpenMonths[0].YYMM != 205406 ||
		strings.Join(d.DraftReasons(), "|") != report.A1DraftOpenMonths+"|"+report.A1DraftNotComputed {
		t.Fatalf("signed: draft=%v reasons=%v open=%+v err=%v", d.Draft, d.DraftReasons(), d.OpenMonths, err)
	}
	// no map for the year, and a year without runs
	if _, err = svc.A1File(both, report.Query{CompanyID: 1, YYMM: 205312, Division: "SOLO"}, cfg); !errors.Is(err, report.ErrNoRun) {
		t.Fatalf("year without runs: err=%v", err)
	}
	if _, err = ownDB.Exec(`DELETE FROM payroll.pyr_a1_line_map WHERE pam_year = 2054`); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.A1File(both, q, cfg); !errors.Is(err, report.ErrA1NoMap) {
		t.Fatalf("no map: err=%v", err)
	}
}

// T228: the two migrations go up → down → up cleanly (in one owner transaction, rolled back): the down restores
// fn_ytd_out_of_scope with its own logic, the second up the shared key and the seeded map table.
func TestA1_MigrationsUpDownUp(t *testing.T) {
	tx, err := ownDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // test transaction is always rolled back
	read := func(f string) string {
		b, err := os.ReadFile("../../migrations/postgres/" + f) //nolint:gosec // repo migrations
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, f := range []string{"20261219065439_a1_line_map.down.sql", "20261219065438_ytd_key.down.sql",
		"20261219065438_ytd_key.up.sql", "20261219065439_a1_line_map.up.sql",
		"20261219065439_a1_line_map.down.sql", "20261219065438_ytd_key.down.sql",
		"20261219065438_ytd_key.up.sql", "20261219065439_a1_line_map.up.sql",
		"20270101054013_ytd_id_conflict_split.down.sql", "20270101054013_ytd_id_conflict_split.up.sql"} {
		if _, err := tx.Exec(read(f)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM pg_proc WHERE proname IN ('fn_ytd_members','fn_ytd_ids_out_of_scope','fn_ytd_out_of_scope',
	  'fn_ytd_subject','fn_ytd_conflicts') AND pronamespace = 'payroll'::regnamespace`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("functions after up: %d %v", n, err)
	}
	// seed: 82 rows for company MGT (A1-MAP §3 usulan + line 10), none of the TANYA TAX components
	if err := tx.QueryRow(`SELECT count(*) FROM payroll.pyr_a1_line_map m JOIN payroll.pyr_company c ON c.pco_company_id = m.pam_company_id
	  WHERE c.pco_code = 'MGT' AND m.pam_year = 2026 AND m.pam_comp_id NOT IN (33, 42, 74, 41, 76, 78, 77, 57, 70, 71, 72, 75, 901)`).Scan(&n); err != nil || n != 82 {
		t.Fatalf("seed rows: %d %v", n, err)
	}
}
