package grpc

import (
	"bytes"
	"context"
	"errors"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Distribution read RPCs (D-99, T139). Every RPC is mapped to payroll.report.data.view (interceptor) and additionally needs
// payroll.slip.mail.send in the handler (IAM 000102). No nominals: no salary.amount.view. Scope and RLS decide which
// batches are visible; a batch outside the scope is NOT_FOUND.

const permSlipMailSend = "payroll.slip.mail.send"

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"ListDistributionBatches", "GetDistributionBatch", "ListDistributionItems", "PrecheckDistribution", "ExportDistributionReport"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// DistributionReader reads the distribution outbox (distribution.Service).
type DistributionReader interface {
	ListBatches(ctx context.Context, f distribution.BatchFilter) ([]distribution.Batch, string, error)
	GetBatch(ctx context.Context, id int64) (distribution.BatchDetail, error)
	ListItems(ctx context.Context, f distribution.ItemFilter) ([]distribution.Item, string, error)
	Precheck(ctx context.Context, q report.Query, o distribution.CreateOptions) (distribution.PrecheckResult, error)
	ExportReport(ctx context.Context, id int64) (distribution.BatchReport, error)
}

// WithDistribution wires the distribution read RPCs (T139); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithDistribution(d DistributionReader) *RunHandler {
	h.dist = d
	return h
}

func (h *RunHandler) distReady(ctx context.Context) error {
	if h.dist == nil {
		return apperr.New(apperr.CodeInternal, "distribution read is not configured", nil)
	}
	if !HasPermission(ctx, permSlipMailSend) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permSlipMailSend, nil)
	}
	return nil
}

func distBad(field string) error {
	return apperr.New(apperr.CodeValidation, field+" tidak valid", map[string]string{keyField: field})
}

// validateListDistributionBatches repeats the proto rules.
func validateListDistributionBatches(r *payrollv1.ListDistributionBatchesRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
	case len(r.GetDivision()) > 30:
		return distBad(keyDivision)
	case len(r.GetDocType()) > 15:
		return distBad("doc_type")
	case r.GetYymm() < 0 || r.GetYymm() > 999912:
		return distBad("yymm")
	case !inSet(r.GetStatus(), "", "DRAFT", "RUNNING", "DONE", "CANCELLED", "SUPERSEDED"):
		return distBad("status")
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return distBad("limit")
	case len(r.GetCursor()) > 100:
		return distBad("cursor")
	}
	return nil
}

// ListDistributionBatches lists batches of a company, newest first: permissions → validation → service (scope).
func (h *RunHandler) ListDistributionBatches(ctx context.Context, r *payrollv1.ListDistributionBatchesRequest) (*payrollv1.ListDistributionBatchesResponse, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateListDistributionBatches(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.dist.ListBatches(ctx, distribution.BatchFilter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		DocType: r.GetDocType(), YYMM: int(r.GetYymm()), Status: r.GetStatus(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListDistributionBatchesResponse{Base: ok("OK"), NextCursor: next}
	for _, b := range out {
		resp.Data = append(resp.Data, distributionBatchPB(b))
	}
	return resp, nil
}

// GetDistributionBatch returns one batch with its item count per status; outside the scope = NOT_FOUND.
func (h *RunHandler) GetDistributionBatch(ctx context.Context, r *payrollv1.GetDistributionBatchRequest) (*payrollv1.GetDistributionBatchResponse, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetId() <= 0 {
		return nil, fail(ctx, distBad("id"))
	}
	d, err := h.dist.GetBatch(ctx, r.GetId())
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.GetDistributionBatchResponse{Base: ok("OK"), Data: distributionBatchPB(d.Batch), StatusCounts: map[string]int32{}}
	for st, n := range d.StatusCounts {
		resp.StatusCounts[st] = int32(n) //nolint:gosec // bounded by batch size
	}
	return resp, nil
}

// ListDistributionItems lists the items of one batch (masked address, scrubbed last_error); outside the scope = NOT_FOUND.
func (h *RunHandler) ListDistributionItems(ctx context.Context, r *payrollv1.ListDistributionItemsRequest) (*payrollv1.ListDistributionItemsResponse, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetId() <= 0:
		return nil, fail(ctx, distBad("id"))
	case !inSet(r.GetStatus(), "", "PENDING", "RENDERED", "QUEUED", "SENDING", "SENT", "FAILED", "FAILED_FINAL", "BOUNCED",
		"BLOCKED_NO_EMAIL", "BLOCKED_NO_PASSWORD", "EXCLUDED"):
		return nil, fail(ctx, distBad("status"))
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return nil, fail(ctx, distBad("limit"))
	case len(r.GetCursor()) > 100:
		return nil, fail(ctx, distBad("cursor"))
	}
	out, next, err := h.dist.ListItems(ctx, distribution.ItemFilter{BatchID: r.GetId(), Status: r.GetStatus(),
		Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListDistributionItemsResponse{Base: ok("OK"), NextCursor: next}
	for _, it := range out {
		resp.Data = append(resp.Data, &payrollv1.DistributionItem{Id: it.ID, Nik: it.NIK, Nama: it.Nama, EmailMasked: it.EmailMasked,
			Status: it.Status, Attempts: int32(it.Attempts), SentAt: it.SentAt, LastError: it.LastError, //nolint:gosec // small counter
			ResendReason: it.ResendReason})
	}
	return resp, nil
}

// distributionBatchPB maps a batch (no template/run ids) to its message.
func distributionBatchPB(b distribution.Batch) *payrollv1.DistributionBatch {
	return &payrollv1.DistributionBatch{Id: b.ID, CompanyId: int32(b.CompanyID), Division: b.Division, DocType: b.DocType,
		Yymm: int32(b.YYMM), Status: b.Status, Total: int32(b.Total), Sent: int32(b.Sent), Failed: int32(b.Failed), //nolint:gosec // YYYYMM and counters
		Blocked: int32(b.Blocked), IsRevision: b.IsRevision, SupersedesBatchId: b.SupersedesID, ThrEventId: b.THREventID, //nolint:gosec // counters
		ScheduledAt: b.ScheduledAt, CreatedBy: b.CreatedBy, CreatedAt: b.CreatedAt, FinishedAt: b.FinishedAt}
}

// PrecheckDistribution tells what `create` would do for a SLIP_GAJI period, read only (D-99 (3)): permissions → validation →
// scope → service. The period must be APPROVED/CLOSED like create; an existing live batch is reported, not an error.
func (h *RunHandler) PrecheckDistribution(ctx context.Context, r *payrollv1.PrecheckDistributionRequest) (*payrollv1.PrecheckDistributionResponse, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID}))
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return nil, fail(ctx, distBad(keyDivision))
	case r.GetYymm() < 190001 || r.GetYymm() > 999912:
		return nil, fail(ctx, distBad("yymm"))
	}
	company := i16(r.GetCompanyId())
	if err := run.InScope(ctx, company, r.GetDivision()); err != nil {
		return nil, fail(ctx, err)
	}
	q := report.Query{CompanyID: company, YYMM: int(r.GetYymm()), Division: r.GetDivision()}
	p, err := h.dist.Precheck(ctx, q, distribution.CreateOptions{AllowDuplicateEmail: r.GetAllowDuplicateEmail()})
	if err != nil {
		if errors.Is(err, distribution.ErrNoTemplate) {
			err = apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
		}
		return nil, fail(ctx, reportErr(err))
	}
	return &payrollv1.PrecheckDistributionResponse{Base: ok("OK"), Total: int32(p.Total), Queued: int32(p.Queued), //nolint:gosec // bounded by headcount
		NoEmail: int32(p.NoEmail), NoBirthDate: int32(p.NoBirthDate), DuplicateEmail: int32(p.Dup), //nolint:gosec // bounded by headcount
		NoEmailNiks: p.NoEmailNIK, NoBirthDateNiks: p.NoBirthDateNIK, DuplicateEmailNiks: p.DuplicateEmailNIK,
		ExistingBatchId: p.ExistingBatchID}, nil
}

// ExportDistributionReport returns the batch report workbook (D-102): permissions → id → service (scope, one audit row). Read
// only; masked addresses, scrubbed last_error, no Message-ID. A batch outside the scope is NOT_FOUND.
func (h *RunHandler) ExportDistributionReport(ctx context.Context, r *payrollv1.ExportDistributionReportRequest) (*payrollv1.ExportDistributionReportResponse, error) {
	if err := h.distReady(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetId() <= 0 {
		return nil, fail(ctx, distBad("id"))
	}
	br, err := h.dist.ExportReport(ctx, r.GetId())
	if err != nil {
		return nil, fail(ctx, err)
	}
	var buf bytes.Buffer
	if err := distribution.WriteExportReport(br, &buf); err != nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gagal menulis laporan", nil))
	}
	return &payrollv1.ExportDistributionReportResponse{Base: ok("OK"), FileContent: buf.Bytes(), FileName: distribution.ExportFileName(br),
		RowCount: int32(len(br.Rows))}, nil //nolint:gosec // bounded by batch size
}
