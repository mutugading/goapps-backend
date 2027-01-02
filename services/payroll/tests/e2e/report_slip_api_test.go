package e2e

import (
	"archive/zip"
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/peer"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T105 (D-92): ExportReport kind PAYSLIP against PG18 as payroll_app: one NIK = one encrypted PDF, no NIK = a zip of the
// division with one encrypted PDF per NIK that has a birth date; only APPROVED/CLOSED periods; no NIK or password in
// the audit row. Two synthetic NIKs: 0001 has a birth date, 0002 has none.
const (
	slipAPIYYMM     = 203901
	slipAPIOpenYYMM = 203902
)

func TestReport_SlipAPI(t *testing.T) {
	seedReportRun(t, slipAPIYYMM, "CLOSED")
	seedReportRun(t, slipAPIOpenYYMM, "DRAFT")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001'), (1,'ZREP0002','SOLO','Rep Dua','ZREP0002') ON CONFLICT DO NOTHING`,
		`UPDATE payroll.pyr_employee SET pe_birth_date = DATE '1990-03-07' WHERE pe_nik = 'ZREP0001'`,
		`UPDATE payroll.pyr_employee SET pe_birth_date = NULL WHERE pe_nik = 'ZREP0002'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() { // later tests seed these NIKs with their own birth dates
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_employee WHERE pe_nik IN ('ZREP0001','ZREP0002')`); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, expText)
	solo := peer.NewContext(ctxFor(t, userRW, permsExport...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4242}})
	req := func(yymm int, nik string) *payrollv1.ExportReportRequest {
		return &payrollv1.ExportReportRequest{Yymm: int32(yymm), Division: "SOLO", Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: nik} //nolint:gosec // test constant
	}
	audits := func(where string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='payslip'`+where)
	}

	// one NIK: a valid PDF that opens with the DOB password only
	one, err := h.ExportReport(solo, req(slipAPIYYMM, "ZREP0001"))
	if err != nil {
		t.Fatal(err)
	}
	if one.GetFileName() != "203901GZREP0001.pdf" || one.GetRowCount() != 1 || one.GetSkippedCount() != 0 {
		t.Fatalf("one: name %q rows %d skipped %d", one.GetFileName(), one.GetRowCount(), one.GetSkippedCount())
	}
	if err := pdf.Validate(one.GetFileContent(), "07031990"); err != nil {
		t.Fatalf("password benar: %v", err)
	}
	if err := pdf.Validate(one.GetFileContent(), "00000000"); err == nil {
		t.Fatal("password salah lolos")
	}
	if !bytes.Contains(one.GetFileContent(), []byte("/Encrypt")) {
		t.Fatal("PDF tidak terenkripsi")
	}

	// division zip: only NIKs with a birth date, in NIK order, fixed mtime, every entry encrypted
	zipResp, err := h.ExportReport(solo, req(slipAPIYYMM, ""))
	if err != nil {
		t.Fatal(err)
	}
	if zipResp.GetFileName() != "slip_SOLO_203901.zip" || zipResp.GetRowCount() != 1 || zipResp.GetSkippedCount() != 1 {
		t.Fatalf("zip: name %q rows %d skipped %d", zipResp.GetFileName(), zipResp.GetRowCount(), zipResp.GetSkippedCount())
	}
	names, mtimes := zipEntries(t, zipResp.GetFileContent(), func(name string, b []byte) {
		if name != "203901GZREP0001.pdf" {
			t.Errorf("entry %q", name)
		}
		if err := pdf.Validate(b, "07031990"); err != nil {
			t.Errorf("entry %s: %v", name, err)
		}
	})
	again, err := h.ExportReport(solo, req(slipAPIYYMM, ""))
	if err != nil {
		t.Fatal(err)
	}
	names2, mtimes2 := zipEntries(t, again.GetFileContent(), nil)
	// The PDF bytes differ per export (AES IV and owner password are random); the zip layout does not.
	if strings.Join(names, ",") != strings.Join(names2, ",") || !mtimes[0].Equal(mtimes2[0]) {
		t.Fatalf("zip layout not deterministic: %v %v vs %v %v", names, mtimes, names2, mtimes2)
	}

	// a NIK without a birth date: FAILED_PRECONDITION without the NIK in the message; an unknown NIK: NOT_FOUND
	before := audits("")
	_, err = h.ExportReport(solo, req(slipAPIYYMM, "ZREP0002"))
	wantCode(t, "NIK tanpa tanggal lahir", err, apperr.CodeBusinessRule)
	if strings.Contains(err.Error(), "ZREP0002") {
		t.Fatalf("NIK di pesan error: %v", err)
	}
	_, err = h.ExportReport(solo, req(slipAPIYYMM, "ZNOPE999"))
	wantCode(t, "NIK tidak ada", err, apperr.CodeNotFound)

	// period not APPROVED/CLOSED, other division, missing permission: nothing built, nothing audited
	_, err = h.ExportReport(solo, req(slipAPIOpenYYMM, ""))
	wantCode(t, "periode belum APPROVED", err, apperr.CodeBusinessRule)
	_, err = h.ExportReport(ctxFor(t, userJkt, permsExport...), req(slipAPIYYMM, ""))
	wantCode(t, "divisi lain", err, apperr.CodeDivisionForbidden)
	_, err = h.ExportReport(ctxFor(t, userRW, permsExportNoAmnt...), req(slipAPIYYMM, ""))
	wantCode(t, "tanpa salary.amount.view", err, apperr.CodePermissionDenied)
	if after := audits(""); after != before {
		t.Fatalf("refused exports audited: %s -> %s", before, after)
	}

	// no PII key on the server: FAILED_PRECONDITION
	hNoKey := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, "", expText)
	_, err = hNoKey.ExportReport(solo, req(slipAPIYYMM, "ZREP0001"))
	wantCode(t, "tanpa kunci PII", err, apperr.CodeBusinessRule)

	// audit: counts and flags only; three successful exports (one NIK, zip, zip again), period status recorded
	if got := audits(` AND pal_after->>'yymm'='` + itoa(slipAPIYYMM) + `' AND pal_after->>'period_status'='CLOSED' AND pal_after->>'allow_open'='false'` +
		` AND host(pal_ip)='10.9.8.7'`); got != "3" {
		t.Fatalf("audit rows = %s, want 3", got)
	}
	if got := audits(` AND pal_after->>'yymm'='` + itoa(slipAPIYYMM) + `' AND pal_after->>'nik_filter'='true' AND (pal_after->>'baris')::int=1 AND (pal_after->>'skipped')::int=0`); got != "1" {
		t.Fatalf("nik_filter audit = %s", got)
	}
	if got := audits(` AND pal_after->>'nik_filter'='false' AND (pal_after->>'baris')::int=1 AND (pal_after->>'skipped')::int=1`); got != "2" {
		t.Fatalf("zip audit = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND (pal_after::text LIKE '%ZREP%'
	  OR pal_after::text LIKE '%07031990%' OR pal_after::text LIKE '%`+encKey+`%')`); got != "0" {
		t.Fatalf("NIK/password di audit: %s", got)
	}
}

// zipEntries lists the entry names and mtimes of a zip; visit (optional) gets every entry's content.
func zipEntries(t *testing.T, b []byte, visit func(name string, content []byte)) ([]string, []time.Time) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var mtimes []time.Time
	for _, f := range zr.File {
		names = append(names, f.Name)
		mtimes = append(mtimes, f.Modified)
		if visit == nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		c, err := io.ReadAll(rc)
		_ = rc.Close() //nolint:errcheck // read side
		if err != nil {
			t.Fatal(err)
		}
		visit(f.Name, c)
	}
	return names, mtimes
}
