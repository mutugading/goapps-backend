package grpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// fakeDistW is fakeDist plus the queue writes (T222).
type fakeDistW struct {
	fakeDist
	q        report.Query
	o        distribution.CreateOptions
	at       time.Time
	id       int64
	reason   string
	allowDup bool
	created  distribution.Created
}

func (f *fakeDistW) CreateQueued(_ context.Context, q report.Query, o distribution.CreateOptions, at time.Time) (distribution.Created, error) {
	f.calls++
	f.q, f.o, f.at = q, o, at
	return f.created, f.err
}

func (f *fakeDistW) CancelBatch(_ context.Context, id int64, reason string) (distribution.Batch, error) {
	f.calls++
	f.id, f.reason = id, reason
	return distribution.Batch{ID: id, Status: "CANCELLED"}, f.err
}

func (f *fakeDistW) RetryFailed(_ context.Context, id int64, reason string) (distribution.Batch, int, error) {
	f.calls++
	f.id, f.reason = id, reason
	return distribution.Batch{ID: id}, 3, f.err
}

func (f *fakeDistW) ResendItem(_ context.Context, id int64, reason string, allowDup bool) (distribution.Batch, int64, error) {
	f.calls++
	f.id, f.reason, f.allowDup = id, reason, allowDup
	return distribution.Batch{ID: 7}, 99, f.err
}

func withIdemKey(ctx context.Context) context.Context {
	return metadata.NewIncomingContext(ctx, metadata.Pairs("idempotency-key", "k-1"))
}

func TestDistributionWriteRPCs_Mapped(t *testing.T) {
	for _, m := range []string{"CreateDistribution", "CancelDistribution", "RetryFailedDistribution", "ResendDistributionItem"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permSlipMailSend {
			t.Errorf("%s mapped to %q", m, p)
		}
	}
}

// Permission, validation (reason, Idempotency-Key, scheduled_at) and scope come before the service.
func TestDistributionWriteRPCs_Rejects(t *testing.T) {
	f := &fakeDistW{}
	h := (&RunHandler{}).WithDistribution(f)
	good := withIdemKey(glCtx(t, permSlipMailSend))
	noPerm := withIdemKey(glCtx(t, permReportView))
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	create := func(ctx context.Context, r *payrollv1.CreateDistributionRequest) error {
		_, err := h.CreateDistribution(ctx, r)
		return err
	}
	okCreate := &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 202701}
	for name, c := range map[string]struct {
		err  error
		want apperr.Code
	}{
		"create no perm":       {create(noPerm, okCreate), apperr.CodePermissionDenied},
		"create no idem key":   {create(glCtx(t, permSlipMailSend), okCreate), apperr.CodeValidation},
		"create bad yymm":      {create(good, &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 1}), apperr.CodeValidation},
		"create bad schedule":  {create(good, &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 202701, ScheduledAt: "besok"}), apperr.CodeValidation},
		"create out of scope":  {create(good, &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "JAKARTA", Yymm: 202701}), apperr.CodeNotFound},
		"create other company": {create(good, &payrollv1.CreateDistributionRequest{CompanyId: 2, Division: "SOLO", Yymm: 202701}), apperr.CodeNotFound},
		"cancel no perm": {func() error {
			_, err := h.CancelDistribution(noPerm, &payrollv1.CancelDistributionRequest{BatchId: 1, Reason: "salah periode"})
			return err
		}(), apperr.CodePermissionDenied},
		"cancel short reason": {func() error {
			_, err := h.CancelDistribution(good, &payrollv1.CancelDistributionRequest{BatchId: 1, Reason: "  abc  "})
			return err
		}(), apperr.CodeValidation},
		"cancel no id": {func() error {
			_, err := h.CancelDistribution(good, &payrollv1.CancelDistributionRequest{Reason: "salah periode"})
			return err
		}(), apperr.CodeValidation},
		"retry short reason": {func() error {
			_, err := h.RetryFailedDistribution(good, &payrollv1.RetryFailedDistributionRequest{BatchId: 1, Reason: "abcd"})
			return err
		}(), apperr.CodeValidation},
		"retry no perm": {func() error {
			_, err := h.RetryFailedDistribution(noPerm, &payrollv1.RetryFailedDistributionRequest{BatchId: 1, Reason: "smtp pulih"})
			return err
		}(), apperr.CodePermissionDenied},
		"resend long reason": {func() error {
			_, err := h.ResendDistributionItem(good, &payrollv1.ResendDistributionItemRequest{ItemId: 1, Reason: strings.Repeat("x", 501)})
			return err
		}(), apperr.CodeValidation},
		"resend no item": {func() error {
			_, err := h.ResendDistributionItem(good, &payrollv1.ResendDistributionItemRequest{Reason: "alamat baru"})
			return err
		}(), apperr.CodeValidation},
	} {
		if got := code(c.err); got != c.want {
			t.Errorf("%s: %v (%s), want %s", name, c.err, got, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
}

func TestDistributionWriteRPCs_Pass(t *testing.T) {
	f := &fakeDistW{created: distribution.Created{CreateResult: distribution.CreateResult{BatchID: 5, Total: 2, Queued: 1, NoEmail: 1,
		NoEmailNIK: []string{"N2"}}, Batch: distribution.Batch{ID: 5, Status: "DRAFT", ScheduledAt: "2027-01-02T01:00:00Z"}}}
	h := (&RunHandler{}).WithDistribution(f)
	ctx := withIdemKey(glCtx(t, permSlipMailSend))
	r, err := h.CreateDistribution(ctx, &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 202701,
		AllowDuplicateEmail: true, ScheduledAt: "2027-01-02T08:00:00+07:00"})
	if err != nil || r.GetData().GetId() != 5 || r.GetQueued() != 1 || r.GetNoEmailNiks()[0] != "N2" || !r.GetBase().GetIsSuccess() {
		t.Fatalf("create: %v %v", r, err)
	}
	if f.q.AllowOpen || f.q.YYMM != 202701 || !f.o.AllowDuplicateEmail || !f.at.Equal(time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("create args: %+v %+v %v", f.q, f.o, f.at)
	}
	c, err := h.CancelDistribution(ctx, &payrollv1.CancelDistributionRequest{BatchId: 4, Reason: "salah periode"})
	if err != nil || c.GetData().GetStatus() != "CANCELLED" || f.id != 4 || f.reason != "salah periode" {
		t.Fatalf("cancel: %v %v", c, err)
	}
	rt, err := h.RetryFailedDistribution(ctx, &payrollv1.RetryFailedDistributionRequest{BatchId: 6, Reason: "smtp pulih"})
	if err != nil || rt.GetRetried() != 3 || f.id != 6 {
		t.Fatalf("retry: %v %v", rt, err)
	}
	rs, err := h.ResendDistributionItem(ctx, &payrollv1.ResendDistributionItemRequest{ItemId: 8, Reason: "alamat baru", AllowDuplicateEmail: true})
	if err != nil || rs.GetNewItemId() != 99 || rs.GetData().GetId() != 7 || f.id != 8 || !f.allowDup {
		t.Fatalf("resend: %v %v", rs, err)
	}
	// Service errors are mapped (report sentinels → BUSINESS_RULE / NOT_FOUND).
	f.err = report.ErrPeriodNotApproved
	if _, err := h.CreateDistribution(ctx, &payrollv1.CreateDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 202701}); func() apperr.Code {
		c, _ := CodeFromError(err)
		return c
	}() != apperr.CodeBusinessRule {
		t.Fatalf("OPEN period: %v", err)
	}
}

// A reader that cannot write answers INTERNAL, never panics.
func TestDistributionWriteRPCs_NotConfigured(t *testing.T) {
	h := (&RunHandler{}).WithDistribution(&fakeDist{})
	_, err := h.CancelDistribution(glCtx(t, permSlipMailSend), &payrollv1.CancelDistributionRequest{BatchId: 1, Reason: "salah periode"})
	if c, _ := CodeFromError(err); c != apperr.CodeInternal {
		t.Fatalf("not configured: %v", err)
	}
}
