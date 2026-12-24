package e2e

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T145 (D-102): ExportDistributionReport returns the batch workbook read only: masked address, scrubbed last_error, no
// Message-ID, counts from the items (no recount written back), one DISTRIBUTION_VIEW audit row, scope = NOT_FOUND outside.
const distRepYYMM = 204001

func TestDistributionReportAPI(t *testing.T) {
	seedReportRun(t, distRepYYMM, "APPROVED")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_mail_template (pmt_company_id, pmt_doc_type, pmt_version, pmt_subject, pmt_body_html, pmt_body_text, pmt_status, created_by, approved_by)
		 VALUES (1,'SLIP_GAJI',1,'Slip {{.PeriodName}}','<p>{{.Nama}}</p>','{{.Nama}}','ACTIVE','t','s') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date, pe_email) VALUES
		 (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','1990-03-07','satu@example.test'),
		 (1,'ZREP0002','SOLO','Rep Dua','ZREP0002','1991-04-08',NULL)
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_birth_date=EXCLUDED.pe_birth_date, pe_email=EXCLUDED.pe_email`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_distribution_item`, `DELETE FROM payroll.pyr_distribution_batch`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action LIKE 'DISTRIBUTION\_%'`,
			`UPDATE payroll.pyr_employee SET pe_birth_date=NULL WHERE pe_nik='ZREP0002'`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
		y := itoa(distRepYYMM)
		for _, q := range []string{
			`DELETE FROM payroll.pyr_salary_detail WHERE psd_run_id IN (SELECT pr_id FROM payroll.pyr_run WHERE pr_yymm=` + y + `)`,
			`DELETE FROM payroll.pyr_salary_head WHERE psh_yymm=` + y,
			`DELETE FROM payroll.pyr_run WHERE pr_yymm=` + y,
			`DELETE FROM payroll.pyr_att_snapshot WHERE pas_yymm=` + y,
			`DELETE FROM payroll.pyr_period WHERE pp_yymm=` + y + ` AND pp_division='SOLO'`} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	svc := distribution.NewService(appDB, auditinfra.NewWriter(), nil, config.SMTPConfig{})
	a, err := svc.Create(ctxFor(t, userRW), report.Query{CompanyID: 1, YYMM: distRepYYMM, Division: "SOLO"}, distribution.CreateOptions{})
	if err != nil || a.Total != 2 {
		t.Fatalf("create: %+v %v", a, err)
	}
	// ZREP0001: SENT with a Message-ID and an error text holding an address; the batch counters are left stale (0) on purpose.
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_item SET pdi_status='SENT', pdi_attempts=2, pdi_sent_at=now(),
	  pdi_last_error='550 <satu@example.test> rejected', pdi_smtp_response='SECRETRESP-250', pdi_message_id='<secretmsg@payroll>',
	  pdi_attachment_sha256='SECRETHASH' WHERE pdi_batch_id=%d AND pdi_nik='ZREP0001'`, a.BatchID)); err != nil {
		t.Fatal(err)
	}
	var jkt int64
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_distribution_batch (pdb_company_id, pdb_division, pdb_doc_type, pdb_yymm, pdb_status, pdb_total, created_by)
	  VALUES (1,'JAKARTA','SLIP_GAJI',204002,'DRAFT',0,'test') RETURNING pdb_id`).Scan(&jkt); err != nil {
		t.Fatal(err)
	}
	batchState := func() string {
		return scalar(t, fmt.Sprintf(`SELECT xmin::text||'|'||pdb_sent||'|'||pdb_failed||'|'||pdb_blocked||'|'||pdb_status FROM payroll.pyr_distribution_batch WHERE pdb_id=%d`, a.BatchID))
	}
	itemState := func() string {
		return scalar(t, fmt.Sprintf(`SELECT string_agg(xmin::text||pdi_status||pdi_attempts, ',' ORDER BY pdi_id) FROM payroll.pyr_distribution_item WHERE pdi_batch_id=%d`, a.BatchID))
	}
	before, beforeItems := batchState(), itemState()

	const permSend = "payroll.slip.mail.send"
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithDistribution(svc)
	rw, jk := ctxFor(t, userRW, permSend), ctxFor(t, userJkt, permSend)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }

	r, err := h.ExportDistributionReport(rw, &payrollv1.ExportDistributionReportRequest{Id: a.BatchID})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if r.GetFileName() != fmt.Sprintf("distribusi_SOLO_4001_batch%d.xlsx", a.BatchID) || r.GetRowCount() != 2 {
		t.Fatalf("response %q rows=%d", r.GetFileName(), r.GetRowCount())
	}
	f, err := excelize.OpenReader(bytes.NewReader(r.GetFileContent()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read only
	rows, err := f.GetRows("item")
	if err != nil || len(rows) != 6 {
		t.Fatalf("sheet rows=%d %v", len(rows), err)
	}
	// Counts come from the items (Sent 1, Blocked 1) although the stored batch counters are still 0.
	if rows[1][1] != "2" || rows[1][3] != "1" || rows[1][5] != "0" || rows[1][7] != "1" {
		t.Fatalf("counts row: %v", rows[1])
	}
	if h := strings.Join(rows[3], "|"); strings.Contains(h, "Message-ID") || len(rows[3]) != 9 {
		t.Fatalf("header: %s", h)
	}
	r1, r2 := rows[4], rows[5]
	if r1[1] != "ZREP0001" || r1[2] != "Rep Satu" || r1[3] != "s***@example.test" || r1[4] != "SENT" || r1[5] != "2" || r1[6] == "" {
		t.Fatalf("row 1: %v", r1)
	}
	if !strings.Contains(r1[7], "s***@example.test") || strings.Contains(r1[7], "satu@") {
		t.Fatalf("last_error not scrubbed: %q", r1[7])
	}
	if r2[1] != "ZREP0002" || r2[3] != "" || r2[4] != "BLOCKED_NO_EMAIL" {
		t.Fatalf("row 2: %v", r2)
	}
	for _, row := range rows {
		for _, cell := range row {
			for _, bad := range []string{"SECRETRESP", "secretmsg", "SECRETHASH", "satu@example", "payroll>"} {
				if strings.Contains(cell, bad) {
					t.Fatalf("workbook leaks %q: %v", bad, row)
				}
			}
		}
	}

	// Read only: batch and items untouched (xmin, counters), exactly one audit row, counts only.
	if got := batchState(); got != before {
		t.Fatalf("batch changed: %s -> %s", before, got)
	}
	if got := itemState(); got != beforeItems {
		t.Fatalf("items changed: %s -> %s", beforeItems, got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW'
	  AND pal_entity_key='%d' AND pal_after->>'jenis'='report'`, a.BatchID)); got != "1" {
		t.Fatalf("report audit rows = %s", got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after->>'baris') FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW'
	  AND pal_entity_key='%d' AND pal_after->>'jenis'='report'`, a.BatchID)); got != "2" {
		t.Fatalf("audit baris = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW'
	  AND (pal_after::text LIKE '%@%' OR pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%example%')`); got != "0" {
		t.Fatalf("audit holds PII: %s", got)
	}

	// Outside the scope and missing ids are NOT_FOUND (no audit row); no slip.mail.send = PERMISSION_DENIED; bad id = validation.
	for name, c := range map[string]int64{"JAKARTA batch by userRW": jkt, "missing id": 999999999} {
		if _, err := h.ExportDistributionReport(rw, &payrollv1.ExportDistributionReportRequest{Id: c}); code(err) != apperr.CodeNotFound {
			t.Errorf("%s: %v, want NOT_FOUND", name, err)
		}
	}
	if _, err := h.ExportDistributionReport(jk, &payrollv1.ExportDistributionReportRequest{Id: a.BatchID}); code(err) != apperr.CodeNotFound {
		t.Errorf("SOLO batch by userJkt: %v, want NOT_FOUND", err)
	}
	if _, err := h.ExportDistributionReport(ctxFor(t, userRW), &payrollv1.ExportDistributionReportRequest{Id: a.BatchID}); code(err) != apperr.CodePermissionDenied {
		t.Errorf("no slip.mail.send: %v", err)
	}
	if _, err := h.ExportDistributionReport(rw, &payrollv1.ExportDistributionReportRequest{Id: 0}); code(err) != apperr.CodeValidation {
		t.Errorf("id 0: %v", err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW' AND pal_after->>'jenis'='report'`); got != "1" {
		t.Fatalf("refused calls wrote audit: %s", got)
	}
}
