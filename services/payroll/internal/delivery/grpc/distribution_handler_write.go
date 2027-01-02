package grpc

import (
	"context"
	"time"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Distribution queue writes (D-123, T222): CreateDistribution, CancelDistribution, RetryFailedDistribution and
// ResendDistributionItem only write the outbox; payroll-api has no SMTP sender (cmd/server wires NewService with a nil
// sender) and `mailer send-due` delivers. Every RPC needs payroll.slip.mail.send (interceptor and handler, IAM 000102). A
// batch, item or division outside the caller's scope is NOT_FOUND. CreateDistribution requires an Idempotency-Key (D-19
// interceptor stores and replays the response). Reasons are 5..500 characters and audited.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"CreateDistribution", "CancelDistribution", "RetryFailedDistribution", "ResendDistributionItem"} {
		rpcPermissions[svc+m] = permSlipMailSend
	}
}

// DistributionWriter queues distribution work (distribution.Service). The service given to WithDistribution must implement
// it too; otherwise the write RPCs answer INTERNAL "not configured".
type DistributionWriter interface {
	CreateQueued(ctx context.Context, q report.Query, o distribution.CreateOptions, scheduledAt time.Time) (distribution.Created, error)
	CancelBatch(ctx context.Context, id int64, reason string) (distribution.Batch, error)
	RetryFailed(ctx context.Context, id int64, reason string) (distribution.Batch, int, error)
	ResendItem(ctx context.Context, itemID int64, reason string, allowDuplicateEmail bool) (distribution.Batch, int64, error)
}

// distWriter checks the permission and returns the writer.
func (h *RunHandler) distWriter(ctx context.Context) (DistributionWriter, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, err
	}
	w, isWriter := h.dist.(DistributionWriter)
	if !isWriter {
		return nil, apperr.New(apperr.CodeInternal, "distribution write is not configured", nil)
	}
	return w, nil
}

func distReason(reason string) error {
	_, err := distribution.CheckReason(reason)
	return err
}

// validateCreateDistribution repeats the proto rules and parses scheduled_at (empty = due now).
func validateCreateDistribution(ctx context.Context, r *payrollv1.CreateDistributionRequest) (time.Time, error) {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return time.Time{}, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return time.Time{}, distBad(keyDivision)
	case r.GetYymm() < 190001 || r.GetYymm() > 999912:
		return time.Time{}, distBad("yymm")
	case len(r.GetScheduledAt()) > 40:
		return time.Time{}, distBad("scheduled_at")
	case idempotencyHeader(ctx) == "":
		return time.Time{}, apperr.New(apperr.CodeValidation, "header Idempotency-Key wajib", map[string]string{keyField: "Idempotency-Key"})
	}
	if r.GetScheduledAt() == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, r.GetScheduledAt())
	if err != nil {
		return time.Time{}, apperr.New(apperr.CodeValidation, "scheduled_at harus RFC 3339", map[string]string{keyField: "scheduled_at"})
	}
	return at, nil
}

// CreateDistribution queues a SLIP_GAJI batch for an APPROVED/CLOSED period: permissions → validation (Idempotency-Key) →
// scope (outside = NOT_FOUND) → service. The response carries the pre-check counts and NIK lists (no address).
func (h *RunHandler) CreateDistribution(ctx context.Context, r *payrollv1.CreateDistributionRequest) (*payrollv1.CreateDistributionResponse, error) {
	w, err := h.distWriter(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	at, err := validateCreateDistribution(ctx, r)
	if err != nil {
		return nil, fail(ctx, err)
	}
	company := i16(r.GetCompanyId())
	if run.InScope(ctx, company, r.GetDivision()) != nil {
		return nil, fail(ctx, apperr.New(apperr.CodeNotFound, "periode tidak ditemukan", nil))
	}
	c, err := w.CreateQueued(ctx, report.Query{CompanyID: company, YYMM: int(r.GetYymm()), Division: r.GetDivision()},
		distribution.CreateOptions{AllowDuplicateEmail: r.GetAllowDuplicateEmail()}, at)
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.CreateDistributionResponse{Base: ok("Batch distribusi dibuat"), Data: distributionBatchPB(c.Batch),
		Total: int32(c.Total), Queued: int32(c.Queued), NoEmail: int32(c.NoEmail), //nolint:gosec // bounded by headcount
		NoBirthDate: int32(c.NoBirthDate), DuplicateEmail: int32(c.Dup), //nolint:gosec // bounded by headcount
		NoEmailNiks: c.NoEmailNIK, NoBirthDateNiks: c.NoBirthDateNIK, DuplicateEmailNiks: c.DuplicateEmailNIK}, nil
}

// CancelDistribution cancels a batch (reason audited); outside the scope = NOT_FOUND.
func (h *RunHandler) CancelDistribution(ctx context.Context, r *payrollv1.CancelDistributionRequest) (*payrollv1.CancelDistributionResponse, error) {
	w, err := h.distWriter(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetBatchId() <= 0 {
		return nil, fail(ctx, distBad("batch_id"))
	}
	if err := distReason(r.GetReason()); err != nil {
		return nil, fail(ctx, err)
	}
	b, err := w.CancelBatch(ctx, r.GetBatchId(), r.GetReason())
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.CancelDistributionResponse{Base: ok("Batch distribusi dibatalkan"), Data: distributionBatchPB(b)}, nil
}

// RetryFailedDistribution queues the FAILED/FAILED_FINAL items of a batch again (reason audited).
func (h *RunHandler) RetryFailedDistribution(ctx context.Context, r *payrollv1.RetryFailedDistributionRequest) (*payrollv1.RetryFailedDistributionResponse, error) {
	w, err := h.distWriter(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetBatchId() <= 0 {
		return nil, fail(ctx, distBad("batch_id"))
	}
	if err := distReason(r.GetReason()); err != nil {
		return nil, fail(ctx, err)
	}
	b, n, err := w.RetryFailed(ctx, r.GetBatchId(), r.GetReason())
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.RetryFailedDistributionResponse{Base: ok("Item gagal diantrekan ulang"), Data: distributionBatchPB(b),
		Retried: int32(n)}, nil //nolint:gosec // bounded by batch size
}

// ResendDistributionItem queues a new item for the NIK of item_id (reason audited, current address).
func (h *RunHandler) ResendDistributionItem(ctx context.Context, r *payrollv1.ResendDistributionItemRequest) (*payrollv1.ResendDistributionItemResponse, error) {
	w, err := h.distWriter(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetItemId() <= 0 {
		return nil, fail(ctx, distBad("item_id"))
	}
	if err := distReason(r.GetReason()); err != nil {
		return nil, fail(ctx, err)
	}
	b, id, err := w.ResendItem(ctx, r.GetItemId(), r.GetReason(), r.GetAllowDuplicateEmail())
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.ResendDistributionItemResponse{Base: ok("Item diantrekan untuk dikirim ulang"), Data: distributionBatchPB(b),
		NewItemId: id}, nil
}
