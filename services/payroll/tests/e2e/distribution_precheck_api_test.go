package e2e

import (
	"reflect"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T140 (D-99 (3)): PrecheckDistribution gives the same verdict as Create on the same data, writes nothing but one audit row
// with counts, and refuses what Create refuses. Scope/RLS and permissions as the other distribution RPCs.
const (
	distPreYYMM1 = 203801
	distPreYYMM2 = 203802
	distPreOpen  = 203803
)

func TestDistributionPrecheckAPI(t *testing.T) {
	seedReportRun(t, distPreYYMM1, "APPROVED")
	seedReportRun(t, distPreYYMM2, "APPROVED")
	seedReportRun(t, distPreOpen, "OPEN")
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
			`UPDATE payroll.pyr_employee SET pe_email=NULL, pe_birth_date='1991-04-08' WHERE pe_nik='ZREP0002'`,
			`UPDATE payroll.pyr_employee SET pe_email='satu@example.test' WHERE pe_nik='ZREP0001'`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
		for _, ym := range []int{distPreYYMM1, distPreYYMM2, distPreOpen} {
			y := itoa(ym)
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
		}
	})
	svc := distribution.NewService(appDB, auditinfra.NewWriter(), nil, config.SMTPConfig{})
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithDistribution(svc)
	const permSend = "payroll.slip.mail.send"
	rw, jk := ctxFor(t, userRW, permSend), ctxFor(t, userJkt, permSend)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	rows := func() string {
		return scalar(t, `SELECT (SELECT count(*) FROM payroll.pyr_distribution_batch)||'|'||(SELECT count(*) FROM payroll.pyr_distribution_item)`)
	}
	pre := func(ym int, allowDup bool) (*payrollv1.PrecheckDistributionResponse, error) {
		return h.PrecheckDistribution(rw, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: int32(ym), AllowDuplicateEmail: allowDup}) //nolint:gosec // test yymm
	}
	// same compares the pre-check to what Create did on the same data.
	same := func(name string, p *payrollv1.PrecheckDistributionResponse, c distribution.CreateResult) {
		t.Helper()
		if int(p.GetTotal()) != c.Total || int(p.GetQueued()) != c.Queued || int(p.GetNoEmail()) != c.NoEmail ||
			int(p.GetNoBirthDate()) != c.NoBirthDate || int(p.GetDuplicateEmail()) != c.Dup {
			t.Errorf("%s: counts precheck %v vs create %+v", name, p, c)
		}
		for k, pair := range map[string][2][]string{
			"no_email":   {p.GetNoEmailNiks(), c.NoEmailNIK},
			"no_birth":   {p.GetNoBirthDateNiks(), c.NoBirthDateNIK},
			"dup_emails": {p.GetDuplicateEmailNiks(), c.DuplicateEmailNIK},
		} {
			if len(pair[0]) == 0 && len(pair[1]) == 0 {
				continue
			}
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("%s: %s precheck %v vs create %v", name, k, pair[0], pair[1])
			}
		}
	}

	// Case 1: ZREP0001 queued, ZREP0002 without e-mail.
	before := rows()
	p1, err := pre(distPreYYMM1, false)
	if err != nil || p1.GetTotal() != 2 || p1.GetQueued() != 1 || p1.GetNoEmail() != 1 || p1.GetExistingBatchId() != 0 {
		t.Fatalf("precheck 1: %v %v", p1, err)
	}
	if after := rows(); after != before {
		t.Fatalf("precheck wrote batch/item rows: %s -> %s", before, after)
	}
	c1, err := svc.Create(ctxFor(t, userRW), report.Query{CompanyID: 1, YYMM: distPreYYMM1, Division: "SOLO"}, distribution.CreateOptions{})
	if err != nil {
		t.Fatalf("create 1: %v", err)
	}
	same("case 1", p1, c1)
	// After Create the live batch is reported (not an error), with the same counts.
	p1b, err := pre(distPreYYMM1, false)
	if err != nil || p1b.GetExistingBatchId() != c1.BatchID || p1b.GetTotal() != 2 || p1b.GetQueued() != 1 {
		t.Fatalf("precheck after create: %v %v (batch %d)", p1b, err, c1.BatchID)
	}
	if got := rows(); got != "1|2" {
		t.Fatalf("rows after create + precheck = %s, want 1|2", got)
	}

	// Case 2: shared address (different case) on both NIKs, ZREP0002 without a birth date after the allow run.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_email='Shared@Example.test' WHERE pe_nik='ZREP0002';
	  UPDATE payroll.pyr_employee SET pe_email='shared@example.test' WHERE pe_nik='ZREP0001'`); err != nil {
		t.Fatal(err)
	}
	p2, err := pre(distPreYYMM2, false)
	if err != nil || p2.GetDuplicateEmail() != 2 || p2.GetQueued() != 0 || len(p2.GetDuplicateEmailNiks()) != 2 {
		t.Fatalf("precheck 2: %v %v", p2, err)
	}
	pAllow, err := pre(distPreYYMM2, true)
	if err != nil || pAllow.GetDuplicateEmail() != 0 || pAllow.GetQueued() != 2 {
		t.Fatalf("precheck 2 allow_duplicate_email: %v %v", pAllow, err)
	}
	if got := rows(); got != "1|2" {
		t.Fatalf("rows after prechecks = %s", got)
	}
	c2, err := svc.Create(ctxFor(t, userRW), report.Query{CompanyID: 1, YYMM: distPreYYMM2, Division: "SOLO"}, distribution.CreateOptions{})
	if err != nil {
		t.Fatalf("create 2: %v", err)
	}
	same("case 2", p2, c2)
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_birth_date=NULL WHERE pe_nik='ZREP0002'`); err != nil {
		t.Fatal(err)
	}
	p3, err := pre(distPreYYMM2, true)
	if err != nil || p3.GetNoBirthDate() != 1 || p3.GetQueued() != 1 || len(p3.GetNoBirthDateNiks()) != 1 || p3.GetNoBirthDateNiks()[0] != "ZREP0002" {
		t.Fatalf("precheck no birth date: %v %v", p3, err)
	}

	// Refusals: OPEN period (same as Create), outside the scope, no slip.mail.send, no run.
	if _, err := pre(distPreOpen, false); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("OPEN period: %v, want BUSINESS_RULE", err)
	}
	if _, err := svc.Create(ctxFor(t, userRW), report.Query{CompanyID: 1, YYMM: distPreOpen, Division: "SOLO"}, distribution.CreateOptions{}); err == nil {
		t.Fatal("Create must refuse the OPEN period too")
	}
	if _, err := h.PrecheckDistribution(jk, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distPreYYMM1}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("userJkt SOLO: %v", err)
	}
	if _, err := h.PrecheckDistribution(ctxFor(t, userRW), &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distPreYYMM1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no slip.mail.send: %v", err)
	}
	if _, err := pre(209901, false); code(err) != apperr.CodeNotFound {
		t.Fatalf("no period: %v, want NOT_FOUND", err)
	}
	if got := rows(); got != "2|4" {
		t.Fatalf("rows at the end = %s, want 2|4 (only the two Creates)", got)
	}

	// Audit: one DISTRIBUTION_PRECHECK per successful call (p1, p1b, p2, pAllow, p3), counts only.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_PRECHECK'`); got != "5" {
		t.Fatalf("precheck audit rows = %s, want 5", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_PRECHECK'
	  AND (pal_after::text LIKE '%@%' OR pal_after::text LIKE '%ZREP%' OR pal_after::text ILIKE '%example%')`); got != "0" {
		t.Fatalf("precheck audit leaks NIK/e-mail: %s", got)
	}
	if got := scalar(t, `SELECT (pal_after->>'total')||'|'||(pal_after->>'queued')||'|'||(pal_after->>'tanpa_email')
	  FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_PRECHECK' ORDER BY pal_id LIMIT 1`); got != "2|1|1" {
		t.Fatalf("first precheck audit = %s", got)
	}
}
