package e2e

import (
	"net"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"google.golang.org/grpc/peer"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T125 (D-97 (3)(4)): PreviewGLJournal against PG18 as payroll_app. The preview is the same journal as ExportGL
// (BuildGL), stores nothing in pyr_gl_export, audits format=preview without NIKs, and returns the problems with their
// NIK as an OK response. Own level/group/component ids (931/932) so the other GL tests keep their data.
const glPreviewYYMM = 204601

func TestGLPreviewAPI(t *testing.T) {
	seedReportRun(t, glPreviewYYMM, "APPROVED")
	y := itoa(glPreviewYYMM)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level, pe_cost_group)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','Executive','MGT'),(1,'ZREP0002','SOLO','Rep Dua','ZREP0002','Executive','MGT')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_cost_group = EXCLUDED.pe_cost_group`,
		`UPDATE payroll.pyr_period SET pp_status = 'OPEN' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',931,'GLP Gaji',2),('Potongan',932,'GLP BPJS',1)
		 ON CONFLICT DO NOTHING`,
		`UPDATE payroll.pyr_salary_detail d SET psd_id = d.psd_id + 30 FROM payroll.pyr_run r
		 WHERE r.pr_id = d.psd_run_id AND r.pr_yymm = ` + y + ` AND r.pr_kind = 'ENGINE'`,
		`UPDATE payroll.pyr_salary_head SET psh_emp_type = 'ZGP Level', psh_dept_code = 'ZGP', psh_rounding = CASE psh_nik WHEN 'ZREP0001' THEN 50 ELSE 0 END
		 WHERE psh_yymm = ` + y,
		`INSERT INTO payroll.pyr_gl_group_map (pggm_company_id, pggm_division, pggm_level, pggm_gl_group) VALUES (1,'SOLO','ZGP Level','ZGP Group')
		 ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from) VALUES
		 (1,'TGP931','Tunjangan','GLP Gaji',200001),(1,'PGP932','Potongan','GLP BPJS',200001) ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_component_legacy_map (pclm_legacy_type, pclm_legacy_id, pclm_legacy_division, pclm_sysid, pclm_company_id)
		 SELECT CASE pc_code WHEN 'TGP931' THEN 'Tunjangan' ELSE 'Potongan' END::payroll.comp_type,
		   CASE pc_code WHEN 'TGP931' THEN 931 ELSE 932 END,'SOLO',pc_sysid,1
		 FROM payroll.pyr_component WHERE pc_company_id = 1 AND pc_code IN ('TGP931','PGP932')
		 ON CONFLICT (pclm_company_id, pclm_legacy_type, pclm_legacy_id, pclm_legacy_division) DO UPDATE SET pclm_sysid = EXCLUDED.pclm_sysid`,
		`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_cost_group, pgs_component_sysid,
		   pgs_line_kind, pgs_account_main, pgs_account_sub, pgs_drcr, pgs_description, pgs_valid_from)
		 SELECT 1,'SOLO','GAJI','ZGP Group','MGT',lm.pclm_sysid,'COMPONENT',
		   CASE lm.pclm_legacy_id WHEN 931 THEN '403000' ELSE '205037' END, CASE lm.pclm_legacy_id WHEN 931 THEN '403001' END,
		   CASE lm.pclm_legacy_id WHEN 931 THEN 'D' ELSE 'C' END, CASE lm.pclm_legacy_id WHEN 931 THEN 'Gaji Solo' ELSE 'Hutang BPJS GLP' END, 200001
		 FROM payroll.pyr_component_legacy_map lm WHERE lm.pclm_company_id = 1 AND lm.pclm_legacy_division = 'SOLO'
		   AND (lm.pclm_legacy_type, lm.pclm_legacy_id) IN (('Tunjangan',931),('Potongan',932))
		 UNION ALL SELECT 1,'SOLO','GAJI','ZGP Group',NULL,NULL,'PAYABLE','205012',NULL,'C','Salary Payables',200001`,
		`INSERT INTO payroll.pyr_fx_rate (pfr_rate_date, pfr_from_ccy, pfr_to_ccy, pfr_rate_type, pfr_rate, pfr_source)
		 VALUES ('2046-01-01','IDR','USD','BOOK',0.000055561729,'TEST')`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGL(svc)
	const permGL = "payroll.gl.export.execute"
	withGL := peer.NewContext(ctxFor(t, userRW, append([]string{permGL}, permsExport...)...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.6"), Port: 4242}})
	req := &payrollv1.PreviewGLJournalRequest{CompanyId: 1, Yymm: glPreviewYYMM, Division: "SOLO"}
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	exports := func() string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_gl_export x JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id WHERE r.pr_yymm = `+y)
	}
	audits := func() string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='gl'
		  AND pal_after->>'yymm'='`+y+`' AND pal_after->>'format'='preview' AND pal_after->>'via'='api'
		  AND pal_after->>'nik'='2' AND pal_ip = '10.9.8.6' AND pal_after::text NOT LIKE '%ZREP%'`)
	}

	// Missing permissions: PERMISSION_DENIED, nothing audited.
	for _, perms := range [][]string{permsExport, {"payroll.report.data.view", permGL}} {
		if _, err := h.PreviewGLJournal(ctxFor(t, userRW, perms...), req); code(err) != apperr.CodePermissionDenied {
			t.Fatalf("perms %v: %v", perms, err)
		}
	}

	// Valid journal (CLOSED period): Σ rows D = ΣD = ΣC, rate in full, one audit row, no pyr_gl_export row.
	resp, err := h.PreviewGLJournal(withGL, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetProblems()) != 0 || len(resp.GetRows()) != 3 || resp.GetNikCount() != 2 || resp.GetRate() != "0.000055561729" {
		t.Fatalf("preview %v", resp)
	}
	sumD, sumC := decimal.Zero, decimal.Zero
	for _, r := range resp.GetRows() {
		v := decimal.RequireFromString(r.GetFc())
		if r.GetDrcr() == "D" {
			sumD = sumD.Add(v)
		} else {
			sumC = sumC.Add(v)
		}
	}
	if !sumD.Equal(decimal.RequireFromString(resp.GetDebit())) || !sumC.Equal(decimal.RequireFromString(resp.GetCredit())) || !sumD.Equal(sumC) {
		t.Fatalf("ΣD rows %s, ΣC rows %s, debit %s, credit %s", sumD, sumC, resp.GetDebit(), resp.GetCredit())
	}
	if exports() != "0" || audits() != "1" {
		t.Fatalf("after preview: exports=%s audits=%s, want 0 and 1", exports(), audits())
	}

	// Same journal as ExportGL (BuildGL); done last for the valid data since it records a PREVIEW export.
	q := report.Query{CompanyID: 1, YYMM: glPreviewYYMM, Division: "SOLO", PreviewOnly: true}
	j, err := svc.ExportGL(ctxFor(t, userRW), q, func(report.GLJournal) ([]byte, error) { return []byte("x"), nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Rows) != len(resp.GetRows()) || j.Debit.StringFixed(2) != resp.GetDebit() || j.Rate.String() != resp.GetRate() {
		t.Fatalf("export %+v vs preview %v", j, resp)
	}
	for i, r := range j.Rows {
		p := resp.GetRows()[i]
		if p.GetMain() != r.Main || p.GetSub() != r.Sub || p.GetDrcr() != r.DrCr || p.GetDesc() != r.Desc ||
			p.GetFc() != r.FC.StringFixed(2) || p.GetLc() != r.LC.StringFixed(2) || p.GetDept() != r.Dept {
			t.Fatalf("row %d: export %+v preview %v", i, r, p)
		}
	}
	if len(resp.GetAccountTotals()) != len(j.AccountTotals()) {
		t.Fatalf("account totals %d vs %d", len(resp.GetAccountTotals()), len(j.AccountTotals()))
	}
	baseExports := exports()

	// Unmapped line: OK response with the problems and their NIK, no rows, still nothing stored.
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'ZGP Group' AND pgs_description = 'Hutang BPJS GLP'`); err != nil {
		t.Fatal(err)
	}
	resp, err = h.PreviewGLJournal(withGL, req)
	if err != nil {
		t.Fatalf("unmapped: %v", err)
	}
	if p := resp.GetProblems(); len(p) != 1 || p[0].GetCode() != report.GLUnmapped || p[0].GetNik() != "ZREP0001" || len(resp.GetRows()) != 0 {
		t.Fatalf("unmapped: problems %v rows %d", p, len(resp.GetRows()))
	}
	if exports() != baseExports || audits() != "2" {
		t.Fatalf("after unmapped: exports=%s (want %s) audits=%s", exports(), baseExports, audits())
	}

	// OPEN period: BUSINESS_RULE (no AllowOpen over the API), nothing audited.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status = 'OPEN' WHERE pp_yymm = ` + y + ` AND pp_division = 'SOLO'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PreviewGLJournal(withGL, req); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("open period: %v", err)
	}
	if exports() != baseExports || audits() != "2" {
		t.Fatalf("after open: exports=%s audits=%s", exports(), audits())
	}
	// Audit never holds a NIK.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_after->>'format'='preview' AND pal_after::text LIKE '%ZREP%'`); got != "0" {
		t.Fatal("preview audit holds NIK")
	}
	if strings.Contains(resp.GetBase().GetMessage(), "ZREP") {
		t.Fatal("NIK in message")
	}
}
