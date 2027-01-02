package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// T134 (D-98 (6)): pyr_gl_export_layout against PG18, called from TestReport_GLAPI (it owns the seeded GL period).
// payroll_app only reads the table; a custom order/header reaches sheet `upload` and the CSV with unchanged cells; a
// layout missing a key is BUSINESS_RULE GL_LAYOUT_INVALID (export and preview, nothing recorded); the seed is restored.
func glLayoutE2E(ctx context.Context, t *testing.T, h *grpcdelivery.RunHandler, svc *report.Service,
	req, csvReq *payrollv1.ExportReportRequest, code func(error) apperr.Code, count func(string) string) {
	t.Helper()
	restore := func() {
		t.Helper()
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = 'GAJI'`); err != nil {
			t.Fatal(err)
		}
		if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_export_layout (pgl_journal_type, pgl_position, pgl_field_key, pgl_header) VALUES
		  ('GAJI',1,'no','No.'),('GAJI',2,'yymm','Processing Month'),('GAJI',3,'dept','Dept'),('GAJI',4,'status','Status'),
		  ('GAJI',5,'level','Level Status'),('GAJI',6,'cost','MGT MB Contract'),('GAJI',7,'main','Main Account'),
		  ('GAJI',8,'sub','Sub Account'),('GAJI',9,'drcr','Dr / Cr'),('GAJI',10,'desc','Description'),
		  ('GAJI',11,'fc','FC Amount'),('GAJI',12,'rate','Exchange Rate'),('GAJI',13,'lc','LC Amount')`); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(restore)
	startPreview := count("PREVIEW")

	// The seed is the 13 columns of SALARY001.
	if got := scalar(t, `SELECT string_agg(pgl_field_key || '=' || pgl_header, '|' ORDER BY pgl_position) FROM payroll.pyr_gl_export_layout
	  WHERE pgl_journal_type = 'GAJI'`); !strings.HasPrefix(got, "no=No.|yymm=Processing Month|dept=Dept|") || !strings.HasSuffix(got, "|rate=Exchange Rate|lc=LC Amount") {
		t.Fatalf("seed layout = %s", got)
	}
	// payroll_app has SELECT only (deploy/grants.sql).
	if _, err := appDB.ExecContext(context.Background(), `UPDATE payroll.pyr_gl_export_layout SET pgl_header = 'x'`); err == nil {
		t.Fatal("payroll_app updated pyr_gl_export_layout")
	}

	// Custom layout: swap no <-> lc (deferred unique check), rename two headers.
	tx, err := ownDB.BeginTx(context.Background(), &sql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SET CONSTRAINTS ALL DEFERRED`,
		`UPDATE payroll.pyr_gl_export_layout SET pgl_position = 14 - pgl_position WHERE pgl_journal_type = 'GAJI' AND pgl_position IN (1, 13)`,
		`UPDATE payroll.pyr_gl_export_layout SET pgl_header = 'Periode' WHERE pgl_journal_type = 'GAJI' AND pgl_field_key = 'yymm'`,
		`UPDATE payroll.pyr_gl_export_layout SET pgl_header = 'Kurs' WHERE pgl_journal_type = 'GAJI' AND pgl_field_key = 'rate'`} {
		if _, err := tx.Exec(q); err != nil {
			_ = tx.Rollback() //nolint:errcheck // already failing
			t.Fatalf("custom layout: %v\n%s", err, q)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	resp, err := h.ExportReport(ctx, req)
	if err != nil {
		t.Fatalf("xlsx with custom layout: %v", err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(resp.GetFileContent()))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.GetRows(report.SheetUpload)
	if err != nil || len(rows) != 3+1+3 {
		t.Fatalf("upload rows %d %v", len(rows), err)
	}
	if got := strings.Join(rows[3], "|"); got != "LC Amount|Periode|Dept|Status|Level Status|MGT MB Contract|Main Account|Sub Account|Dr / Cr|Description|FC Amount|Kurs|No." {
		t.Fatalf("xlsx header = %s", got)
	}
	if rows[0][0] != "SALARY SETUP Gaji" || rows[4][12] != "1" || rows[4][1] != "204501" || rows[4][5] != "MGT" {
		t.Errorf("xlsx cells: %v / %v", rows[0], rows[4])
	}
	cresp, err := h.ExportReport(ctx, csvReq)
	if err != nil {
		t.Fatalf("csv with custom layout: %v", err)
	}
	body := string(cresp.GetFileContent())
	if !strings.HasPrefix(body, "LC Amount,Periode,Dept,Status,Level Status,MGT MB Contract,Main Account,Sub Account,Dr / Cr,Description,FC Amount,Kurs,No.\r\n") {
		t.Fatalf("csv header: %q", body)
	}
	if lines := strings.Split(body, "\r\n"); !strings.HasSuffix(lines[1], ",1") || !strings.Contains(lines[1], ",204501,") {
		t.Errorf("csv first row: %q", lines[1])
	}

	// A layout missing one key: GL_LAYOUT_INVALID, BUSINESS_RULE, nothing recorded (the preview reads the layout too).
	before := count("PREVIEW")
	if before != afterThree(t, startPreview, 2) {
		t.Fatalf("PREVIEW after two exports = %s", before)
	}
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = 'GAJI' AND pgl_field_key = 'lc'`); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]*payrollv1.ExportReportRequest{"xlsx": req, "csv": csvReq} {
		if _, err := h.ExportReport(ctx, r); code(err) != apperr.CodeBusinessRule || !strings.Contains(err.Error(), "GL_LAYOUT_INVALID=1") {
			t.Fatalf("missing key (%s): %v", name, err)
		}
	}
	pv, err := svc.PreviewGL(ctx, report.Query{CompanyID: 1, YYMM: 204501, Division: "SOLO"})
	if err != nil || len(pv.Problems) != 1 || pv.Problems[0].Code != report.GLLayoutInvalid || len(pv.Journal.Rows) != 0 {
		t.Fatalf("preview with a broken layout: %+v %v", pv, err)
	}
	if count("PREVIEW") != before {
		t.Fatalf("a rejected layout was recorded: PREVIEW %s -> %s", before, count("PREVIEW"))
	}
	restore()
	if _, err := h.ExportReport(ctx, req); err != nil {
		t.Fatalf("export after restoring the layout: %v", err)
	}
	if got := count("PREVIEW"); got != afterThree(t, startPreview, 3) {
		t.Fatalf("PREVIEW after layout checks = %s, want %s", got, afterThree(t, startPreview, 3))
	}

	// T209 (D-116 (5)): a layout saved through UpdateGLExportLayout (SECURITY DEFINER function, no DBA SQL) reaches the
	// xlsx and the CSV; the export is recorded as before (2 more PREVIEW rows).
	h.WithGLLayout(svc)
	order := []string{"lc", "rate", "fc", "desc", "drcr", "sub", "main", "cost", "level", "status", "dept", "yymm", "no"}
	up := &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI"}
	for _, k := range order {
		up.Columns = append(up.Columns, &payrollv1.GLExportLayoutColumn{FieldKey: k, Header: "C-" + k})
	}
	if _, err := h.UpdateGLExportLayout(ctxFor(t, userRW, "payroll.gl.setup.update"), up); err != nil {
		t.Fatalf("UpdateGLExportLayout: %v", err)
	}
	resp, err = h.ExportReport(ctx, req)
	if err != nil {
		t.Fatalf("xlsx with the RPC layout: %v", err)
	}
	if f, err = excelize.OpenReader(bytes.NewReader(resp.GetFileContent())); err != nil {
		t.Fatal(err)
	}
	if rows, err = f.GetRows(report.SheetUpload); err != nil || len(rows) != 3+1+3 ||
		strings.Join(rows[3], "|") != "C-lc|C-rate|C-fc|C-desc|C-drcr|C-sub|C-main|C-cost|C-level|C-status|C-dept|C-yymm|C-no" || rows[4][12] != "1" || rows[4][11] != "204501" {
		t.Fatalf("xlsx with the RPC layout: %v %v", rows, err)
	}
	if cresp, err = h.ExportReport(ctx, csvReq); err != nil {
		t.Fatalf("csv with the RPC layout: %v", err)
	}
	if body = string(cresp.GetFileContent()); !strings.HasPrefix(body, "C-lc,C-rate,C-fc,C-desc,C-drcr,C-sub,C-main,C-cost,C-level,C-status,C-dept,C-yymm,C-no\r\n") {
		t.Fatalf("csv header with the RPC layout: %q", body)
	}
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_export_layout'`); err != nil {
		t.Fatal(err)
	}
	restore()
}

// afterThree is start + n as the string count() returns.
func afterThree(t *testing.T, start string, n int) string {
	t.Helper()
	v, err := strconv.Atoi(start)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(v + n)
}
