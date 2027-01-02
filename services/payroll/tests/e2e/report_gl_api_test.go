package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc/peer"

	"github.com/xuri/excelize/v2"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T119 (D-95): ExportReport GL against PG18 as payroll_app. The API always records PREVIEW (also for a CLOSED period)
// and never takes the FINAL slot, so the CLI path (ExportGL without PreviewOnly) can still make the FINAL file after
// any number of downloads. Own level/group/component ids (921/922) so TestReport_GL keeps its data.
const glAPIYYMM = 204501

func TestReport_GLAPI(t *testing.T) {
	seedReportRun(t, glAPIYYMM, "APPROVED")
	y := itoa(glAPIYYMM)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level, pe_cost_group)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','Executive','MGT'),(1,'ZREP0002','SOLO','Rep Dua','ZREP0002','Executive','MGT')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_cost_group = EXCLUDED.pe_cost_group`,
		`UPDATE payroll.pyr_period SET pp_status = 'OPEN' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',921,'GLA Gaji',2),('Potongan',922,'GLA BPJS',1)
		 ON CONFLICT DO NOTHING`,
		`UPDATE payroll.pyr_salary_detail d SET psd_id = d.psd_id + 20 FROM payroll.pyr_run r
		 WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + y + ` AND r.pr_kind = 'ENGINE'`,
		`UPDATE payroll.pyr_salary_head SET psh_emp_type = 'ZGA Level', psh_dept_code = 'ZGA', psh_rounding = CASE psh_nik WHEN 'ZREP0001' THEN 50 ELSE 0 END
		 WHERE psh_yymm = ` + y,
		`INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group) VALUES (1,'SOLO','ZGA Level','ZGA Group')
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from) VALUES
		 (1,'TGA921','Tunjangan','GLA Gaji',200001),(1,'PGA922','Potongan','GLA BPJS',200001) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_component_legacy_map (pclm_legacy_type, pclm_legacy_id, pclm_legacy_division, pclm_sysid, pclm_company_id)
		 SELECT CASE pc_code WHEN 'TGA921' THEN 'Tunjangan' ELSE 'Potongan' END::payroll.comp_type,
		   CASE pc_code WHEN 'TGA921' THEN 921 ELSE 922 END,'SOLO',pc_sysid,1
		 FROM payroll.pyr_component WHERE pc_company_id = 1 AND pc_code IN ('TGA921','PGA922')
		 ON CONFLICT (pclm_company_id, pclm_legacy_type, pclm_legacy_id, pclm_legacy_division) DO UPDATE SET pclm_sysid = EXCLUDED.pclm_sysid`,
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_cost_group, pgs_component_sysid,
		   pgs_line_kind, pgs_account_main, pgs_account_sub, pgs_drcr, pgs_description, pgs_valid_from)
		 SELECT 1,'SOLO','GAJI','ZGA Group','MGT',lm.pclm_sysid,'COMPONENT',
		   CASE lm.pclm_legacy_id WHEN 921 THEN '403000' ELSE '205037' END, CASE lm.pclm_legacy_id WHEN 921 THEN '403001' END,
		   CASE lm.pclm_legacy_id WHEN 921 THEN 'D' ELSE 'C' END, CASE lm.pclm_legacy_id WHEN 921 THEN 'Gaji Solo' ELSE 'Hutang BPJS API' END, 200001
		 FROM payroll.pyr_component_legacy_map lm WHERE lm.pclm_company_id = 1 AND lm.pclm_legacy_division = 'SOLO'
		   AND (lm.pclm_legacy_type, lm.pclm_legacy_id) IN (('Tunjangan',921),('Potongan',922))
		 UNION ALL SELECT 1,'SOLO','GAJI','ZGA Group',NULL,NULL,'PAYABLE','205012',NULL,'C','Salary Payables',200001`,
		`INSERT INTO payroll.pyr_fx_rate (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type, pfr_rate, pfr_source)
		 VALUES ('2045-01-01','IDR','USD','BOOK',0.000055561729,'TEST')`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, expText)
	const permGL = "payroll.gl.export.execute"
	withGL := peer.NewContext(ctxFor(t, userRW, append([]string{permGL}, permsExport...)...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4242}})
	noGL := ctxFor(t, userRW, permsExport...)
	req := &payrollv1.ExportReportRequest{Yymm: glAPIYYMM, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL}
	count := func(status string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
		  WHERE r.pr_yymm = `+y+` AND pge_status = '`+status+`'`)
	}
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }

	// Without gl.export.execute: PERMISSION_DENIED and nothing recorded.
	if _, err := h.ExportReport(noGL, req); code(err) != apperr.CodePermissionDenied || count("PREVIEW") != "0" {
		t.Fatalf("no gl permission: %v", err)
	}

	// CLOSED period through the API: PREVIEW, twice in a row without a 409.
	for i := range 2 {
		resp, err := h.ExportReport(withGL, req)
		if err != nil {
			t.Fatalf("download %d: %v", i+1, err)
		}
		if resp.GetFileName() != "gl_SOLO_"+y+".xlsx" || resp.GetRowCount() != 3 {
			t.Fatalf("download %d: %q rows %d", i+1, resp.GetFileName(), resp.GetRowCount())
		}
		if _, err := excelize.OpenReader(bytes.NewReader(resp.GetFileContent())); err != nil {
			t.Fatal(err)
		}
	}
	if count("PREVIEW") != "2" || count("FINAL") != "0" {
		t.Fatalf("after API: PREVIEW=%s FINAL=%s, want 2 and 0", count("PREVIEW"), count("FINAL"))
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='gl'
	  AND pal_after->>'yymm'='`+y+`' AND pal_after->>'status'='PREVIEW' AND pal_after->>'via'='api' AND pal_after::text NOT LIKE '%ZREP%'`); got != "2" {
		t.Fatalf("api audit rows = %s", got)
	}

	// The CLI path (no PreviewOnly) may still make the FINAL file of the CLOSED period.
	write := func(j report.GLJournal) ([]byte, error) {
		var buf bytes.Buffer
		err := report.WriteGL(j, &buf)
		return buf.Bytes(), err
	}
	q := report.Query{CompanyID: 1, YYMM: glAPIYYMM, Division: "SOLO"}
	if _, err := svc.ExportGL(ctxFor(t, userRW), q, write); err != nil {
		t.Fatalf("CLI FINAL after API downloads: %v", err)
	}
	if count("FINAL") != "1" || count("PREVIEW") != "2" {
		t.Fatalf("after CLI: PREVIEW=%s FINAL=%s", count("PREVIEW"), count("FINAL"))
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='gl'
	  AND pal_after->>'yymm'='`+y+`' AND pal_after->>'status'='FINAL' AND pal_after->>'via' IS NULL`); got != "1" {
		t.Fatalf("cli audit rows = %s", got)
	}
	// With a FINAL on record the API still answers (PREVIEW), the FINAL stays the only one.
	if _, err := h.ExportReport(withGL, req); err != nil {
		t.Fatalf("API after FINAL: %v", err)
	}
	if count("FINAL") != "1" || count("PREVIEW") != "3" {
		t.Fatalf("after API 3: PREVIEW=%s FINAL=%s", count("PREVIEW"), count("FINAL"))
	}

	// GL_CSV (T122, D-96 (2)(4)): own PREVIEW rows with the sha256 of the CSV bytes, audit format=csv, FINAL untouched.
	csvReq := &payrollv1.ExportReportRequest{Yymm: glAPIYYMM, Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_GL_CSV}
	if _, err := h.ExportReport(noGL, csvReq); code(err) != apperr.CodePermissionDenied || count("PREVIEW") != "3" {
		t.Fatalf("gl_csv no gl permission: %v", err)
	}
	var csvHash string
	for i := range 2 {
		resp, err := h.ExportReport(withGL, csvReq)
		if err != nil {
			t.Fatalf("csv download %d: %v", i+1, err)
		}
		if resp.GetFileName() != "gl_SOLO_"+y+".csv" || resp.GetRowCount() != 3 {
			t.Fatalf("csv download %d: %q rows %d", i+1, resp.GetFileName(), resp.GetRowCount())
		}
		body := string(resp.GetFileContent())
		if !strings.HasPrefix(body, "No.,Processing Month,Dept,") || strings.Count(body, "\r\n") != 4 {
			t.Fatalf("csv body: %q", body)
		}
		sum := sha256.Sum256(resp.GetFileContent())
		csvHash = hex.EncodeToString(sum[:])
	}
	if count("PREVIEW") != "5" || count("FINAL") != "1" {
		t.Fatalf("after CSV: PREVIEW=%s FINAL=%s, want 5 and 1", count("PREVIEW"), count("FINAL"))
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
	  WHERE r.pr_yymm = `+y+` AND pge_status = 'PREVIEW' AND pge_file_sha256 = '`+csvHash+`' AND pge_row_count = 3`); got != "2" {
		t.Fatalf("csv export rows with the CSV hash = %s, want 2", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='gl'
	  AND pal_after->>'yymm'='`+y+`' AND pal_after->>'status'='PREVIEW' AND pal_after->>'via'='api' AND pal_after->>'format'='csv'
	  AND pal_after::text NOT LIKE '%ZREP%'`); got != "2" {
		t.Fatalf("csv audit rows = %s", got)
	}

	glLayoutE2E(withGL, t, h, svc, req, csvReq, code, count)

	// Unmapped line: BUSINESS_RULE with the per-code count only (no NIK), nothing recorded.
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'ZGA Group' AND pgs_description = 'Hutang BPJS API'`); err != nil {
		t.Fatal(err)
	}
	previewBeforeUnmapped := count("PREVIEW") // delta, not an absolute count: glLayoutE2E adds a variable number of exports
	resp, err := h.ExportReport(withGL, req)
	if code(err) != apperr.CodeBusinessRule || resp != nil || !strings.Contains(err.Error(), "GL_UNMAPPED=1") || strings.Contains(err.Error(), "ZREP") {
		t.Fatalf("unmapped: resp=%v err=%v", resp, err)
	}
	if count("PREVIEW") != previewBeforeUnmapped {
		t.Fatalf("a rejected journal was recorded: PREVIEW=%s", count("PREVIEW"))
	}

	// OPEN period: refused (no AllowOpen over the API).
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status = 'OPEN' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExportReport(withGL, req); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("open period: %v", err)
	}
}
