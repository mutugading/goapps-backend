package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T222 (D-123): CreateDistribution / CancelDistribution / RetryFailedDistribution / ResendDistributionItem against PG18 as
// payroll_app (RLS). Queue only: no sender is wired (nil smtp.Sender), so nothing can be mailed.
const (
	distWrYYMM1 = 204901
	distWrYYMM2 = 204902
	distWrOpen  = 204903
	distWrDup   = 204904
	distWrDupOK = 204905
)

func TestDistributionWriteAPI(t *testing.T) {
	seedReportRun(t, distWrYYMM1, "APPROVED")
	seedReportRun(t, distWrYYMM2, "CLOSED")
	seedReportRun(t, distWrOpen, "OPEN")
	seedReportRun(t, distWrDup, "APPROVED")
	seedReportRun(t, distWrDupOK, "APPROVED")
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
	t.Cleanup(func() { // runs before the period cleanup of seedReportRun (LIFO): batches reference pyr_run
		for _, q := range []string{`DELETE FROM payroll.pyr_distribution_item`, `DELETE FROM payroll.pyr_distribution_batch`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action LIKE 'DISTRIBUTION\_%'`,
			`DELETE FROM payroll.pyr_idempotency_key WHERE pik_method LIKE '%Distribution%'`,
			`UPDATE payroll.pyr_employee SET pe_email=NULL WHERE pe_nik='ZREP0002'`,
			`UPDATE payroll.pyr_employee SET pe_email='satu@example.test' WHERE pe_nik='ZREP0001'`} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})

	svc := distribution.NewService(appDB, auditinfra.NewWriter(), nil, config.SMTPConfig{})
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithDistribution(svc)
	const permSend = "payroll.slip.mail.send"
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	withKey := func(ctx context.Context, user, key string) context.Context {
		ctx = context.WithValue(ctx, grpcdelivery.AuthUserIDKey, user)
		return metadata.NewIncomingContext(ctx, metadata.Pairs("idempotency-key", key))
	}
	rw := ctxFor(t, userRW, permSend)
	jk := ctxFor(t, userJkt, permSend)
	audits := func(action string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='`+action+`'`)
	}
	batches := func() string { return scalar(t, `SELECT count(*)::text FROM payroll.pyr_distribution_batch`) }

	// Create through the idempotency interceptor (D-19): a replay with the same key returns the stored response and creates
	// nothing; the same key with another body is a conflict.
	idem := grpcdelivery.IdempotencyInterceptor(postgres.NewIdempotencyStore(appDB, encKey))
	info := &grpc.UnaryServerInfo{FullMethod: "/payroll.v1.PayrollService/CreateDistribution"}
	create := func(ctx context.Context, r *payrollv1.CreateDistributionRequest) (*payrollv1.CreateDistributionResponse, error) {
		out, err := idem(ctx, r, info, func(ctx context.Context, req any) (any, error) {
			return h.CreateDistribution(ctx, req.(*payrollv1.CreateDistributionRequest)) //nolint:forcetypeassert // test
		})
		if err != nil {
			return nil, err
		}
		return out.(*payrollv1.CreateDistributionResponse), nil //nolint:forcetypeassert // test
	}
	req1 := &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM1}
	c1, err := create(withKey(rw, userRW, "dist-k1"), req1)
	if err != nil || c1.GetData().GetId() == 0 || c1.GetTotal() != 2 || c1.GetQueued() != 1 || c1.GetNoEmail() != 1 ||
		c1.GetData().GetStatus() != "DRAFT" || c1.GetData().GetCreatedBy() != userRW || c1.GetData().GetScheduledAt() != "" {
		t.Fatalf("create: %v %v", c1, err)
	}
	b1 := c1.GetData().GetId()
	replay, err := create(withKey(rw, userRW, "dist-k1"), req1)
	if err != nil || replay.GetData().GetId() != b1 || batches() != "1" {
		t.Fatalf("replay: %v %v (batches %s)", replay, err, batches())
	}
	if _, err := create(withKey(rw, userRW, "dist-k1"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM2}); code(err) != apperr.CodeIdemConflict {
		t.Fatalf("same key, other body: %v", err)
	}
	// A second live batch of the period is refused (new key), as in the CLI.
	if _, err := create(withKey(rw, userRW, "dist-k2"), req1); code(err) != apperr.CodeConflict {
		t.Fatalf("second batch: %v, want CONFLICT", err)
	}
	if got := audits("DISTRIBUTION_CREATE"); got != "1" {
		t.Fatalf("create audit rows = %s, want 1", got)
	}
	// Idempotency-Key is required; OPEN period refused (no allow-open via API); outside the scope = NOT_FOUND; no permission.
	if _, err := h.CreateDistribution(rw, req1); code(err) != apperr.CodeValidation {
		t.Fatalf("no key: %v", err)
	}
	if _, err := create(withKey(rw, userRW, "dist-open"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrOpen}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("OPEN period: %v, want BUSINESS_RULE", err)
	}
	if _, err := create(withKey(jk, userJkt, "dist-jk"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM2}); code(err) != apperr.CodeNotFound {
		t.Fatalf("userJkt SOLO: %v, want NOT_FOUND", err)
	}
	if _, err := create(withKey(ctxFor(t, userRW), userRW, "dist-np"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM2}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no slip.mail.send: %v", err)
	}
	if batches() != "1" {
		t.Fatalf("refused creates wrote batches: %s", batches())
	}

	// Scheduled create on the CLOSED period.
	c2, err := create(withKey(rw, userRW, "dist-k3"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM2,
		ScheduledAt: "2049-03-01T08:00:00+07:00"})
	if err != nil || c2.GetData().GetScheduledAt() != "2049-03-01T01:00:00Z" {
		t.Fatalf("scheduled create: %v %v", c2, err)
	}
	b2 := c2.GetData().GetId()
	if got := scalar(t, `SELECT pal_after->>'date' FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_SCHEDULE'`); got != "2049-03-01T01:00:00Z" {
		t.Fatalf("schedule audit = %s", got)
	}

	// Retry: ZREP0001 FAILED_FINAL after 5 attempts → QUEUED, due now, attempts kept, batch DONE → RUNNING.
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_item SET pdi_status='FAILED_FINAL', pdi_attempts=5,
	  pdi_next_attempt_at=NULL, pdi_last_error='550 rejected' WHERE pdi_batch_id=%d AND pdi_nik='ZREP0001';
	  UPDATE payroll.pyr_distribution_batch SET pdb_status='DONE', pdb_finished_at=now() WHERE pdb_id=%d`, b1, b1)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RetryFailedDistribution(rw, &payrollv1.RetryFailedDistributionRequest{BatchId: b1, Reason: "abc"}); code(err) != apperr.CodeValidation {
		t.Fatalf("short reason: %v", err)
	}
	if _, err := h.RetryFailedDistribution(jk, &payrollv1.RetryFailedDistributionRequest{BatchId: b1, Reason: "smtp sudah pulih"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("retry out of scope: %v, want NOT_FOUND", err)
	}
	rt, err := h.RetryFailedDistribution(rw, &payrollv1.RetryFailedDistributionRequest{BatchId: b1, Reason: "smtp sudah pulih"})
	if err != nil || rt.GetRetried() != 1 || rt.GetData().GetStatus() != "RUNNING" || rt.GetData().GetFailed() != 0 || rt.GetData().GetFinishedAt() != "" {
		t.Fatalf("retry: %v %v", rt, err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT pdi_status||'|'||pdi_attempts||'|'||(pdi_next_attempt_at <= now()) FROM payroll.pyr_distribution_item
	  WHERE pdi_batch_id=%d AND pdi_nik='ZREP0001'`, b1)); got != "QUEUED|5|true" {
		t.Fatalf("retried item = %s", got)
	}
	if _, err := h.RetryFailedDistribution(rw, &payrollv1.RetryFailedDistributionRequest{BatchId: b1, Reason: "smtp sudah pulih"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("nothing to retry: %v, want BUSINESS_RULE", err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after->>'alasan')||'|'||(pal_after->>'jumlah')||'/'||(pal_after->>'failed')||'|'||(pal_before->>'status')||'|'||pal_actor
	  FROM payroll.pyr_audit_log WHERE pal_action='DISTRIBUTION_RETRY' AND pal_entity_key='%d'`, b1)); got != "smtp sudah pulih|1/0|DONE|"+userRW {
		t.Fatalf("retry audit = %s", got)
	}

	// Resend: the QUEUED item is refused (send pending), ZREP0002 has no address until HR fixes it, then it is queued once.
	item := func(nik string) int64 {
		var id int64
		if err := ownDB.QueryRow(`SELECT max(pdi_id) FROM payroll.pyr_distribution_item WHERE pdi_batch_id=$1 AND pdi_nik=$2`, b1, nik).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: item("ZREP0001"), Reason: "minta kirim ulang"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("resend QUEUED: %v, want BUSINESS_RULE", err)
	}
	old2 := item("ZREP0002")
	if _, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: old2, Reason: "alamat sudah diisi"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("resend without address: %v, want BUSINESS_RULE", err)
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_email='dua@example.test' WHERE pe_nik='ZREP0002'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ResendDistributionItem(jk, &payrollv1.ResendDistributionItemRequest{ItemId: old2, Reason: "alamat sudah diisi"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("resend out of scope: %v, want NOT_FOUND", err)
	}
	rs, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: old2, Reason: "alamat sudah diisi"})
	if err != nil || rs.GetNewItemId() <= old2 || rs.GetData().GetId() != b1 {
		t.Fatalf("resend: %v %v", rs, err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT pdi_status||'|'||pdi_resend_of_item_id||'|'||pdi_resend_reason||'|'||pdi_resend_by FROM payroll.pyr_distribution_item WHERE pdi_id=%d`,
		rs.GetNewItemId())); got != fmt.Sprintf("QUEUED|%d|alamat sudah diisi|%s", old2, userRW) {
		t.Fatalf("resent item = %s", got)
	}
	// Clicking the old row again does not queue a second mail.
	if _, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: old2, Reason: "alamat sudah diisi"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("resend old item twice: %v, want BUSINESS_RULE", err)
	}
	if _, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: 999999999, Reason: "alamat sudah diisi"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("missing item: %v", err)
	}
	if got := audits("DISTRIBUTION_RESEND"); got != "1" {
		t.Fatalf("resend audit = %s", got)
	}

	// Review T222 BLOCKER: resend after FAILED_FINAL, the new item is SENT, then retry. The old FAILED_FINAL item is history
	// and must not be queued again (no second mail); the latest FAILED item of another NIK is retried (FAILED, not final).
	oldA := item("ZREP0001")
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_item SET pdi_status='FAILED_FINAL', pdi_attempts=5, pdi_next_attempt_at=NULL
	  WHERE pdi_id=%d`, oldA)); err != nil {
		t.Fatal(err)
	}
	rsA, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: oldA, Reason: "kirim ulang manual"})
	if err != nil {
		t.Fatalf("resend FAILED_FINAL: %v", err)
	}
	if _, err := ownDB.Exec(fmt.Sprintf(`UPDATE payroll.pyr_distribution_item SET pdi_status='SENT', pdi_attempts=1, pdi_sent_at=now(), pdi_next_attempt_at=NULL
	  WHERE pdi_id=%d; UPDATE payroll.pyr_distribution_item SET pdi_status='FAILED', pdi_attempts=2, pdi_next_attempt_at=now() + interval '1 hour'
	  WHERE pdi_id=%d`, rsA.GetNewItemId(), rs.GetNewItemId())); err != nil {
		t.Fatal(err)
	}
	rt2, err := h.RetryFailedDistribution(rw, &payrollv1.RetryFailedDistributionRequest{BatchId: b1, Reason: "smtp sudah pulih lagi"})
	if err != nil || rt2.GetRetried() != 1 {
		t.Fatalf("retry after resend: %v %v, want 1 (only ZREP0002's latest)", rt2, err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT string_agg(pdi_nik||':'||pdi_status, ',' ORDER BY pdi_id) FROM payroll.pyr_distribution_item WHERE pdi_batch_id=%d`, b1)); got !=
		"ZREP0001:FAILED_FINAL,ZREP0002:BLOCKED_NO_EMAIL,ZREP0002:QUEUED,ZREP0001:SENT" {
		t.Fatalf("items after resend → retry = %s", got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT count(*)::text FROM payroll.pyr_distribution_item WHERE pdi_batch_id=%d AND pdi_nik='ZREP0001' AND pdi_status IN ('QUEUED','SENDING')`, b1)); got != "0" {
		t.Fatalf("ZREP0001 queued again (double mail): %s", got)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after->>'jumlah')||'/'||(pal_after->>'failed') FROM payroll.pyr_audit_log
	  WHERE pal_action='DISTRIBUTION_RETRY' AND pal_entity_key='%d' ORDER BY pal_id DESC LIMIT 1`, b1)); got != "1/1" {
		t.Fatalf("second retry audit = %s", got)
	}

	// allow_duplicate_email: a shared address is EXCLUDED without it, queued with it (Create), and an EXCLUDED item is resent
	// only with the flag (Resend).
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_email='Shared@Example.test' WHERE pe_nik='ZREP0001';
	  UPDATE payroll.pyr_employee SET pe_email='shared@example.test' WHERE pe_nik='ZREP0002'`); err != nil {
		t.Fatal(err)
	}
	dup, err := create(withKey(rw, userRW, "dist-dup"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrDup})
	if err != nil || dup.GetDuplicateEmail() != 2 || dup.GetQueued() != 0 || len(dup.GetDuplicateEmailNiks()) != 2 {
		t.Fatalf("create shared address: %v %v", dup, err)
	}
	dupOK, err := create(withKey(rw, userRW, "dist-dup-ok"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrDupOK,
		AllowDuplicateEmail: true})
	if err != nil || dupOK.GetDuplicateEmail() != 0 || dupOK.GetQueued() != 2 {
		t.Fatalf("create allow_duplicate_email: %v %v", dupOK, err)
	}
	var excl int64
	if err := ownDB.QueryRow(`SELECT min(pdi_id) FROM payroll.pyr_distribution_item WHERE pdi_batch_id=$1 AND pdi_status='EXCLUDED'`, dup.GetData().GetId()).Scan(&excl); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: excl, Reason: "alamat dikonfirmasi"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("resend EXCLUDED without flag: %v, want BUSINESS_RULE", err)
	}
	if r, err := h.ResendDistributionItem(rw, &payrollv1.ResendDistributionItemRequest{ItemId: excl, Reason: "alamat dikonfirmasi", AllowDuplicateEmail: true}); err != nil || r.GetNewItemId() <= excl {
		t.Fatalf("resend EXCLUDED with flag: %v %v", r, err)
	}

	// Cancel: out of scope NOT_FOUND, then CANCELLED with the reason audited; afterwards every write is refused.
	if _, err := h.CancelDistribution(jk, &payrollv1.CancelDistributionRequest{BatchId: b2, Reason: "jadwal transfer mundur"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("cancel out of scope: %v", err)
	}
	if _, err := h.CancelDistribution(ctxFor(t, userRW), &payrollv1.CancelDistributionRequest{BatchId: b2, Reason: "jadwal transfer mundur"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("cancel no perm: %v", err)
	}
	cn, err := h.CancelDistribution(rw, &payrollv1.CancelDistributionRequest{BatchId: b2, Reason: "jadwal transfer mundur"})
	if err != nil || cn.GetData().GetStatus() != "CANCELLED" || cn.GetData().GetFinishedAt() == "" {
		t.Fatalf("cancel: %v %v", cn, err)
	}
	if got := scalar(t, fmt.Sprintf(`SELECT (pal_after->>'alasan')||'|'||(pal_after->>'status')||'|'||pal_actor FROM payroll.pyr_audit_log
	  WHERE pal_action='DISTRIBUTION_CANCEL' AND pal_entity_key='%d'`, b2)); got != "jadwal transfer mundur|CANCELLED|"+userRW {
		t.Fatalf("cancel audit = %s", got)
	}
	if _, err := h.CancelDistribution(rw, &payrollv1.CancelDistributionRequest{BatchId: b2, Reason: "jadwal transfer mundur"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("cancel twice: %v", err)
	}
	if _, err := h.RetryFailedDistribution(rw, &payrollv1.RetryFailedDistributionRequest{BatchId: b2, Reason: "smtp sudah pulih"}); code(err) != apperr.CodeBusinessRule {
		t.Fatalf("retry cancelled: %v", err)
	}
	// A new batch for the cancelled period may now be created.
	if _, err := create(withKey(rw, userRW, "dist-k4"), &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: distWrYYMM2}); err != nil {
		t.Fatalf("create after cancel: %v", err)
	}

	// No address, SMTP evidence or Message-ID leaks into the responses; audit rows hold no address.
	for _, s := range []string{c1.String(), rt.String(), rs.String(), cn.String()} {
		if strings.Contains(s, "@example") {
			t.Fatalf("response leaks an address: %s", s)
		}
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action LIKE 'DISTRIBUTION\_%' AND pal_after::text LIKE '%@%'`); got != "0" {
		t.Fatalf("audit holds addresses: %s", got)
	}
}
