package e2e

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/peer"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T211 (D-116 (6)): retain_pdf. Off = nothing stored. On = the password-protected PDF of the first download is stored
// encrypted with the PII key (unreadable without it), the second download and the mailer hand out that very copy
// (byte-equal: every fresh encryption draws a random IV), an expired copy or one whose sha256 does not match is
// rendered again. A CLOSED run, two synthetic NIKs (ZREP0001 with birth date and email).
const retainYYMM = 204801

func TestSlipPayslipRetainPDF(t *testing.T) {
	seedReportRun(t, retainYYMM, "CLOSED")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_mail_template (pmt_company_id, pmt_doc_type, pmt_version, pmt_subject, pmt_body_html, pmt_body_text, pmt_status, created_by, approved_by)
		 VALUES (1,'SLIP_GAJI',1,'Slip {{.PeriodName}}','<p>{{.Nama}}</p>','{{.Nama}}','ACTIVE','t','s') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date, pe_email)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','1990-03-07','satu@example.test'), (1,'ZREP0002','SOLO','Rep Dua','ZREP0002',NULL,NULL)
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_birth_date=EXCLUDED.pe_birth_date, pe_email=EXCLUDED.pe_email`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_distribution_item`, `DELETE FROM payroll.pyr_distribution_batch`,
			`DELETE FROM payroll.pyr_slip_pdf`,
			`UPDATE payroll.pyr_employee SET pe_birth_date=NULL, pe_email=NULL WHERE pe_nik = 'ZREP0002'`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
	})
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, expText)
	ctx := peer.NewContext(ctxFor(t, userRW, permsExport...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4242}})
	download := func() []byte {
		t.Helper()
		r, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: retainYYMM, Division: "SOLO",
			Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: "ZREP0001"})
		if err != nil {
			t.Fatal(err)
		}
		if err := pdf.Validate(r.GetFileContent(), "07031990"); err != nil {
			t.Fatalf("password DOB: %v", err)
		}
		return r.GetFileContent()
	}
	rows := func() string { return scalar(t, `SELECT count(*)::text FROM payroll.pyr_slip_pdf`) }

	// off (default): rendered every time, nothing stored
	t.Setenv(config.SlipRetainPDFEnv, "")
	if a, b := download(), download(); bytes.Equal(a, b) || rows() != "0" {
		t.Fatalf("off: rows=%s, equal downloads=%v", rows(), bytes.Equal(a, b))
	}
	t.Setenv(config.SlipRetainPDFEnv, "maybe")
	if _, err := h.ExportReport(ctx, &payrollv1.ExportReportRequest{Yymm: retainYYMM, Division: "SOLO",
		Kind: payrollv1.ReportKind_REPORT_KIND_PAYSLIP, Nik: "ZREP0001"}); err == nil {
		t.Fatal("nilai PAYROLL_SLIP_RETAIN_PDF tidak valid harus ditolak")
	}

	// on: first download stores, second reuses the same bytes
	t.Setenv(config.SlipRetainPDFEnv, "true")
	first := download()
	if rows() != "1" {
		t.Fatalf("on: rows = %s, want 1", rows())
	}
	if !bytes.Equal(download(), first) {
		t.Fatal("unduh kedua harus memakai salinan")
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='payslip'
	  AND pal_after->>'yymm'='`+itoa(retainYYMM)+`' AND (pal_after->>'salinan')::int=1 AND (pal_after->>'retain_pdf')::boolean
	  AND (pal_after->>'disimpan')::int=0`); got != "1" {
		t.Fatalf("audit salinan = %s", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT' AND pal_after->>'jenis'='payslip'
	  AND pal_after->>'yymm'='`+itoa(retainYYMM)+`' AND (pal_after->>'salinan')::int=0 AND (pal_after->>'disimpan')::int=1`); got != "1" {
		t.Fatalf("audit disimpan = %s", got)
	}
	// stored: ciphertext (not the PDF), sha256 of the handed-out PDF, +90 days; unreadable without/with a wrong key
	var stored, sum []byte
	var days float64
	if err := ownDB.QueryRow(`SELECT psf_pdf, psf_sha256, extract(epoch FROM psf_expires_at - psf_created_at)/86400 FROM payroll.pyr_slip_pdf
	  WHERE psf_nik='ZREP0001'`).Scan(&stored, &sum, &days); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte("%PDF")) || bytes.Equal(stored, first) || days < 89.9 || days > 90.1 {
		t.Fatalf("baris salinan tidak terenkripsi atau masa simpan %.2f hari", days)
	}
	if _, err := ownDB.Exec(`SELECT payroll.pgp_sym_decrypt_bytea(psf_pdf, 'kunci-salah-0123456789abcdef') FROM payroll.pyr_slip_pdf`); err == nil {
		t.Fatal("salinan terbaca dengan kunci salah")
	}
	var plain []byte
	if err := ownDB.QueryRow(`SELECT payroll.pgp_sym_decrypt_bytea(psf_pdf, $1::text) FROM payroll.pyr_slip_pdf WHERE psf_nik='ZREP0001'`, encKey).
		Scan(&plain); err != nil || !bytes.Equal(plain, first) {
		t.Fatalf("salinan bukan PDF ber-password yang diunduh (%v)", err)
	}

	// the mailer sends the kept copy
	fake := newFakeSMTP(t)
	now := time.Date(2048, 2, 1, 8, 0, 0, 0, time.UTC)
	ms := mailSvc(fake, &now)
	mctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: retainYYMM, Division: "SOLO"}
	cr, err := ms.Create(mctx, q, distribution.CreateOptions{})
	if err != nil || cr.Queued != 1 {
		t.Fatalf("create %+v %v", cr, err)
	}
	res, err := ms.Send(mctx, distribution.SendOptions{BatchID: cr.BatchID, Query: q, SlipConfig: report.SlipConfig{PIIKey: encKey, RetainPDF: true}})
	if err != nil || res.Sent != 1 {
		t.Fatalf("send %+v %v", res, err)
	}
	if !bytes.Equal(attachment(t, fake.msgs[0]), first) {
		t.Fatal("mailer harus melampirkan salinan yang disimpan")
	}

	// sha256 mismatch: rendered again (the row stays: payroll_app cannot replace it)
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_slip_pdf SET psf_sha256 = sha256('x'::bytea)`); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(download(), first) {
		t.Fatal("salinan dengan sha256 tidak cocok tidak boleh dipakai")
	}
	// expired: rendered again, no second row
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_slip_pdf SET psf_sha256 = $1, psf_expires_at = now() - interval '1 minute'`, sum); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(download(), first) || rows() != "1" {
		t.Fatalf("kedaluwarsa harus render ulang (rows=%s)", rows())
	}
	// restored copy is used again (proves the two checks above were the only reason for the re-render)
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_slip_pdf SET psf_expires_at = now() + interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(download(), first) {
		t.Fatal("salinan yang dipulihkan harus dipakai lagi")
	}
}

// T211 review: the zip path keeps one copy per NIK with a birth date (none for NIKs without), the second zip reuses
// them; a changed birth date (D-118 fingerprint) is rendered again with the new password; concurrent first stores of the
// same run/NIK both succeed and leave one row; an OPEN period (mailer -allow-open rehearsal) stores nothing.
const (
	retainZipYYMM  = 204802
	retainOpenYYMM = 204803
)

func TestSlipPayslipRetainZipFingerprintConcurrent(t *testing.T) {
	seedReportRun(t, retainZipYYMM, "APPROVED")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','1990-03-07'), (1,'ZREP0002','SOLO','Rep Dua','ZREP0002',NULL)
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_birth_date=EXCLUDED.pe_birth_date`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_slip_pdf`,
			`UPDATE payroll.pyr_employee SET pe_birth_date='1990-03-07' WHERE pe_nik = 'ZREP0001'`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
	})
	t.Setenv(config.SlipRetainPDFEnv, "true")
	svc := report.NewService(appDB, auditinfra.NewWriter())
	ctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: retainZipYYMM, Division: "SOLO"}
	cfg := report.SlipConfig{PIIKey: encKey, RetainPDF: true}
	rows := func() string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_slip_pdf s JOIN payroll.pyr_run r ON r.pr_id = s.psf_run_id WHERE r.pr_yymm = `+itoa(retainZipYYMM))
	}
	zipPDF := func() []byte {
		t.Helper()
		f, err := svc.SlipFile(ctx, q, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if f.Rows != 1 || f.Skipped != 1 {
			t.Fatalf("zip rows %d skipped %d", f.Rows, f.Skipped)
		}
		var one []byte
		zipEntries(t, f.Content, func(_ string, b []byte) { one = b })
		return one
	}

	// zip: one copy (ZREP0002 has no birth date: no PDF, no copy); the second zip reuses it
	first := zipPDF()
	if rows() != "1" || scalar(t, `SELECT count(*)::text FROM payroll.pyr_slip_pdf WHERE psf_nik='ZREP0002'`) != "0" {
		t.Fatalf("zip: rows=%s, NIK tanpa tanggal lahir tidak boleh punya salinan", rows())
	}
	if !bytes.Equal(zipPDF(), first) {
		t.Fatal("zip kedua harus memakai salinan")
	}

	// D-118: birth date corrected by HR -> fingerprint differs -> rendered again with the new password, row unchanged
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_birth_date='1991-04-08', pe_version=pe_version+1 WHERE pe_nik='ZREP0001'`); err != nil {
		t.Fatal(err)
	}
	fresh := zipPDF()
	if bytes.Equal(fresh, first) {
		t.Fatal("tanggal lahir berubah: salinan lama tidak boleh dipakai")
	}
	if err := pdf.Validate(fresh, "08041991"); err != nil {
		t.Fatalf("slip baru harus memakai password tanggal lahir baru: %v", err)
	}
	if rows() != "1" {
		t.Fatalf("rows = %s", rows())
	}

	// concurrent first stores of the same run/NIK: both downloads succeed, one row
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_slip_pdf`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := cfg
			c.OnlyNIK = "ZREP0001"
			_, errs[i] = svc.SlipFile(ctx, q, c)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("unduhan bersamaan %d: %v", i, err)
		}
	}
	if rows() != "1" {
		t.Fatalf("penyimpan bersamaan: rows = %s, want 1", rows())
	}
}

func TestSlipPayslipRetainOpenPeriodStoresNothing(t *testing.T) {
	seedReportRun(t, retainOpenYYMM, "OPEN")
	for _, q := range []string{
		`INSERT INTO payroll.pyr_slip_password_policy (pspp_company_id, pspp_valid_from, pspp_policy_code, pspp_status, created_by, approved_by)
		 VALUES (1, DATE '2020-01-01', 'DOB_DDMMYYYY', 'ACTIVE', 'test', 'system') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_mail_template (pmt_company_id, pmt_doc_type, pmt_version, pmt_subject, pmt_body_html, pmt_body_text, pmt_status, created_by, approved_by)
		 VALUES (1,'SLIP_GAJI',1,'Slip {{.PeriodName}}','<p>{{.Nama}}</p>','{{.Nama}}','ACTIVE','t','s') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_birth_date, pe_email)
		 VALUES (1,'ZREP0001','SOLO','Rep Satu','ZREP0001','1990-03-07','satu@example.test')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO UPDATE SET pe_birth_date=EXCLUDED.pe_birth_date, pe_email=EXCLUDED.pe_email`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_distribution_item`, `DELETE FROM payroll.pyr_distribution_batch`, `DELETE FROM payroll.pyr_slip_pdf`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
	})
	fake := newFakeSMTP(t)
	now := time.Date(2048, 4, 1, 8, 0, 0, 0, time.UTC)
	ms := mailSvc(fake, &now)
	ctx := ctxFor(t, userRW)
	q := report.Query{CompanyID: 1, YYMM: retainOpenYYMM, Division: "SOLO", AllowOpen: true}
	cr, err := ms.Create(ctx, q, distribution.CreateOptions{})
	if err != nil || cr.Queued != 1 {
		t.Fatalf("create %+v %v", cr, err)
	}
	res, err := ms.Send(ctx, distribution.SendOptions{BatchID: cr.BatchID, Query: q, SlipConfig: report.SlipConfig{PIIKey: encKey, RetainPDF: true}})
	if err != nil || res.Sent != 1 {
		t.Fatalf("send %+v %v", res, err)
	}
	n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_slip_pdf s JOIN payroll.pyr_run r ON r.pr_id = s.psf_run_id WHERE r.pr_yymm = `+itoa(retainOpenYYMM))
	if n != "0" {
		t.Fatalf("periode OPEN tidak boleh menyimpan salinan: %s", n)
	}
	if !strings.Contains(fmt.Sprint(fake.to()), "satu@") {
		t.Fatalf("penerima: %v", fake.to())
	}
}
