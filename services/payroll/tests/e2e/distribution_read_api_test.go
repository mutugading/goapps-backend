package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// T139 (D-99): ListDistributionBatches / GetDistributionBatch / ListDistributionItems against PG18 as payroll_app (RLS).
// Batches are made by distribution.Create (SOLO) or inserted directly (JAKARTA, another company).
const (
	distReadYYMM1 = 203710
	distReadYYMM2 = 203711
	distReadYYMM3 = 203712
)

func TestDistributionReadAPI(t *testing.T) {
	seedReportRun(t, distReadYYMM1, "APPROVED")
	seedReportRun(t, distReadYYMM2, "APPROVED")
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
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action = 'DISTRIBUTION_VIEW'`,
			`UPDATE payroll.pyr_employee SET pe_birth_date=NULL WHERE pe_nik='ZREP0002'`} {
			_, _ = ownDB.Exec(q) //nolint:errcheck // cleanup
		}
		// This file sorts before the level-change tests, which refuse an effective date before an APPROVED period: remove ours.
		for _, ym := range []int{distReadYYMM1, distReadYYMM2} {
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
	rwCtx := ctxFor(t, userRW)
	a, err := svc.Create(rwCtx, report.Query{CompanyID: 1, YYMM: distReadYYMM1, Division: "SOLO"}, distribution.CreateOptions{})
	if err != nil || a.Total != 2 {
		t.Fatalf("create A: %+v %v", a, err)
	}
	b, err := svc.Create(rwCtx, report.Query{CompanyID: 1, YYMM: distReadYYMM2, Division: "SOLO"}, distribution.CreateOptions{})
	if err != nil {
		t.Fatalf("create B: %v", err)
	}
	var jkt, other int64
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_distribution_batch (pdb_company_id, pdb_division, pdb_doc_type, pdb_yymm, pdb_status, pdb_total, created_by)
	  VALUES (1,'JAKARTA','SLIP_GAJI',` + itoa(distReadYYMM3) + `,'DRAFT',0,'test') RETURNING pdb_id`).Scan(&jkt); err != nil {
		t.Fatal(err)
	}
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT139','Other 139') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ownDB.Exec(`DELETE FROM payroll.pyr_distribution_batch WHERE pdb_company_id=$1`, otherCo) //nolint:errcheck // cleanup
		_, _ = ownDB.Exec(`DELETE FROM payroll.pyr_company WHERE pco_company_id=$1`, otherCo)            //nolint:errcheck // cleanup
	})
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_distribution_batch (pdb_company_id, pdb_division, pdb_doc_type, pdb_yymm, pdb_status, pdb_total, created_by)
	  VALUES ($1,'SOLO','SLIP_GAJI',`+itoa(distReadYYMM1)+`,'DRAFT',0,'test') RETURNING pdb_id`, otherCo).Scan(&other); err != nil {
		t.Fatal(err)
	}
	// Item state: ZREP0001 failed twice with an address in the error and the SMTP evidence that must never be sent out.
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_item SET pdi_status='FAILED', pdi_attempts=2,
	  pdi_last_error='550 <satu@example.test> rejected; also dua.x@mail.example.co.id', pdi_smtp_response='SECRETRESP-250', pdi_message_id='<secretmsg@payroll>',
	  pdi_attachment_sha256='SECRETHASH' WHERE pdi_batch_id=%d AND pdi_nik='ZREP0001'`, a.BatchID)); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_batch SET pdb_status='DONE', pdb_sent=1, pdb_finished_at=now() WHERE pdb_id=%d`, b.BatchID)); err != nil {
		t.Fatal(err)
	}

	const permSend = "payroll.slip.mail.send"
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithDistribution(svc)
	rw, both, jk := ctxFor(t, userRW, permSend), ctxFor(t, userBoth, permSend), ctxFor(t, userJkt, permSend)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	ids := func(r *payrollv1.ListDistributionBatchesResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, fmt.Sprint(x.GetId()))
		}
		return strings.Join(s, ",")
	}
	want := func(ids ...int64) string {
		var s []string
		for _, i := range ids {
			s = append(s, fmt.Sprint(i))
		}
		return strings.Join(s, ",")
	}

	// List: newest id first; filters; RLS per user.
	r, err := h.ListDistributionBatches(rw, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1})
	if err != nil || ids(r) != want(b.BatchID, a.BatchID) || r.GetNextCursor() != "" {
		t.Fatalf("userRW list = %s %v", ids(r), err)
	}
	if r, err = h.ListDistributionBatches(jk, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1}); err != nil || ids(r) != want(jkt) {
		t.Fatalf("userJkt list = %s %v", ids(r), err)
	}
	// Two pages of 2 + 1 for userBoth.
	p1, err := h.ListDistributionBatches(both, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Limit: 2})
	if err != nil || ids(p1) != want(jkt, b.BatchID) || p1.GetNextCursor() != fmt.Sprint(b.BatchID) {
		t.Fatalf("page 1 = %s next %q %v", ids(p1), p1.GetNextCursor(), err)
	}
	p2, err := h.ListDistributionBatches(both, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Limit: 2, Cursor: p1.GetNextCursor()})
	if err != nil || ids(p2) != want(a.BatchID) || p2.GetNextCursor() != "" {
		t.Fatalf("page 2 = %s next %q %v", ids(p2), p2.GetNextCursor(), err)
	}
	for name, c := range map[string]struct {
		req  *payrollv1.ListDistributionBatchesRequest
		want string
	}{
		"status DONE":   {&payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Status: "DONE"}, want(b.BatchID)},
		"yymm":          {&payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Yymm: distReadYYMM1}, want(a.BatchID)},
		"division":      {&payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Division: "JAKARTA"}, want(jkt)},
		"doc type none": {&payrollv1.ListDistributionBatchesRequest{CompanyId: 1, DocType: "THR"}, ""},
	} {
		if r, err := h.ListDistributionBatches(both, c.req); err != nil || ids(r) != c.want {
			t.Errorf("%s = %q (%v), want %q", name, ids(r), err, c.want)
		}
	}
	if r, err = h.ListDistributionBatches(rw, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Yymm: distReadYYMM1}); err != nil || len(r.GetData()) != 1 {
		t.Fatalf("yymm: %v %v", r, err)
	}
	if x := r.GetData()[0]; x.GetDocType() != "SLIP_GAJI" || x.GetDivision() != "SOLO" || x.GetTotal() != 2 || x.GetStatus() != "DRAFT" || x.GetCreatedAt() == "" || x.GetCreatedBy() != userRW {
		t.Fatalf("batch fields %v", x)
	}
	if _, err := h.ListDistributionBatches(rw, &payrollv1.ListDistributionBatchesRequest{CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("other company list: %v", err)
	}
	if _, err := h.ListDistributionBatches(jk, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Division: "SOLO"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	if _, err := h.ListDistributionBatches(rw, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Cursor: "zz"}); code(err) != apperr.CodeValidation {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, err := h.ListDistributionBatches(ctxFor(t, userRW), &payrollv1.ListDistributionBatchesRequest{CompanyId: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no slip.mail.send: %v", err)
	}

	// Detail: status_counts from GROUP BY, nothing recounted/written back.
	g, err := h.GetDistributionBatch(rw, &payrollv1.GetDistributionBatchRequest{Id: a.BatchID})
	if err != nil || g.GetData().GetId() != a.BatchID || g.GetStatusCounts()["FAILED"] != 1 || g.GetStatusCounts()["BLOCKED_NO_EMAIL"] != 1 || len(g.GetStatusCounts()) != 2 {
		t.Fatalf("detail: %v %v", g, err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT pdb_sent||'|'||pdb_failed||'|'||pdb_blocked FROM payroll.pyr_distribution_batch WHERE pdb_id=%d`, a.BatchID)); got != "0|0|1" {
		t.Fatalf("GetDistributionBatch must not recount: %s", got)
	}
	// Out of scope = NOT_FOUND (no leak): other company, another division, and a missing id.
	for name, c := range map[string]struct {
		ctx context.Context
		id  int64
	}{
		"other company (userBoth)": {both, other},
		"JAKARTA batch by userRW":  {rw, jkt},
		"SOLO batch by userJkt":    {jk, a.BatchID},
		"missing id":               {rw, 999999999},
	} {
		if _, err := h.GetDistributionBatch(c.ctx, &payrollv1.GetDistributionBatchRequest{Id: c.id}); code(err) != apperr.CodeNotFound {
			t.Errorf("%s: %v, want NOT_FOUND", name, err)
		}
		if _, _, e := svc.ListItems(c.ctx, distribution.ItemFilter{BatchID: c.id}); svcCode(e) != apperr.CodeNotFound {
			t.Errorf("%s items: %v, want NOT_FOUND", name, e)
		}
	}

	// Items: per status, masked address, scrubbed last_error, two pages; no SMTP evidence anywhere in the response.
	all, err := h.ListDistributionItems(rw, &payrollv1.ListDistributionItemsRequest{Id: a.BatchID})
	if err != nil || len(all.GetData()) != 2 || all.GetData()[0].GetNik() != "ZREP0001" || all.GetData()[0].GetId() >= all.GetData()[1].GetId() {
		t.Fatalf("items: %v %v", all, err)
	}
	f1, f2 := all.GetData()[0], all.GetData()[1]
	if f1.GetEmailMasked() != "s***@example.test" || f1.GetStatus() != "FAILED" || f1.GetAttempts() != 2 || f1.GetNama() != "Rep Satu" || f2.GetEmailMasked() != "" || f2.GetStatus() != "BLOCKED_NO_EMAIL" {
		t.Fatalf("item fields %v / %v", f1, f2)
	}
	if e := f1.GetLastError(); strings.Contains(e, "satu@") || strings.Contains(e, "dua.x@") || !strings.Contains(e, "s***@example.test") || !strings.Contains(e, "d***@mail.example.co.id") {
		t.Fatalf("last_error not masked: %q", e)
	}
	if byStatus, err := h.ListDistributionItems(rw, &payrollv1.ListDistributionItemsRequest{Id: a.BatchID, Status: "BLOCKED_NO_EMAIL"}); err != nil ||
		len(byStatus.GetData()) != 1 || byStatus.GetData()[0].GetNik() != "ZREP0002" {
		t.Fatalf("status filter: %v %v", byStatus, err)
	}
	q1, err := h.ListDistributionItems(rw, &payrollv1.ListDistributionItemsRequest{Id: a.BatchID, Limit: 1})
	if err != nil || len(q1.GetData()) != 1 || q1.GetNextCursor() != fmt.Sprint(f1.GetId()) {
		t.Fatalf("item page 1: %v %v", q1, err)
	}
	q2, err := h.ListDistributionItems(rw, &payrollv1.ListDistributionItemsRequest{Id: a.BatchID, Limit: 1, Cursor: q1.GetNextCursor()})
	if err != nil || len(q2.GetData()) != 1 || q2.GetData()[0].GetId() != f2.GetId() || q2.GetNextCursor() != "" {
		t.Fatalf("item page 2: %v %v", q2, err)
	}
	for _, s := range []string{all.String(), g.String(), r.String()} {
		for _, bad := range []string{"SECRETRESP", "secretmsg", "SECRETHASH", "satu@example", "dua.x@"} {
			if strings.Contains(s, bad) {
				t.Fatalf("response leaks %q: %s", bad, s)
			}
		}
	}

	// Audit: one DISTRIBUTION_VIEW per RPC, counts only (no address, no NIK).
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW'`); got == "0" {
		t.Fatal("no DISTRIBUTION_VIEW audit row")
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_VIEW'
	  AND (pal_after::text LIKE '%@%' OR pal_after::text LIKE '%ZREP%' OR pal_after::text LIKE '%example%')`); got != "0" {
		t.Fatalf("audit holds PII: %s", got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after->>'baris')||'|'||(pal_after->>'jenis') FROM payroll.pyr_audit_log
	  WHERE pal_action='DISTRIBUTION_VIEW' AND pal_entity_key='%d' AND pal_after->>'jenis'='items' ORDER BY pal_id LIMIT 1`, a.BatchID)); got != "2|items" {
		t.Fatalf("items audit = %s", got)
	}
}

// svcCode reads the code of an error straight from the service (no gRPC status in between).
func svcCode(err error) apperr.Code {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}
