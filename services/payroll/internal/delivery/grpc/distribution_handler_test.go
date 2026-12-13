package grpc

import (
	"context"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeDist struct {
	calls   int
	bf      distribution.BatchFilter
	batches []distribution.Batch
	detail  distribution.BatchDetail
	itf     distribution.ItemFilter
	items   []distribution.Item
	next    string
	err     error
}

func (f *fakeDist) ListBatches(_ context.Context, fl distribution.BatchFilter) ([]distribution.Batch, string, error) {
	f.calls++
	f.bf = fl
	return f.batches, f.next, f.err
}

func (f *fakeDist) GetBatch(context.Context, int64) (distribution.BatchDetail, error) {
	f.calls++
	return f.detail, f.err
}

func (f *fakeDist) ListItems(_ context.Context, fl distribution.ItemFilter) ([]distribution.Item, string, error) {
	f.calls++
	f.itf = fl
	return f.items, f.next, f.err
}

func TestDistributionRPCs_Mapped(t *testing.T) {
	for _, m := range []string{"ListDistributionBatches", "GetDistributionBatch", "ListDistributionItems"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Errorf("%s mapped to %q", m, p)
		}
	}
	if _, ok := rpcPermissions["/payroll.v1.PayrollService/PrecheckDistribution"]; ok {
		t.Error("PrecheckDistribution is T140, not mapped yet")
	}
}

// Permission first, then validation; nothing reaches the service for a refused request.
func TestDistributionRPCs_Rejects(t *testing.T) {
	f := &fakeDist{}
	h := (&RunHandler{}).WithDistribution(f)
	good := glCtx(t, permReportView, permSlipMailSend)
	noPerm := glCtx(t, permReportView)
	for name, c := range map[string]struct {
		call func(ctx context.Context) error
		ctx  context.Context
		want apperr.Code
	}{
		"list no mail.send": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1})
			return err
		}, noPerm, apperr.CodePermissionDenied},
		"get no mail.send": {func(ctx context.Context) error {
			_, err := h.GetDistributionBatch(ctx, &payrollv1.GetDistributionBatchRequest{Id: 1})
			return err
		}, noPerm, apperr.CodePermissionDenied},
		"items no mail.send": {func(ctx context.Context) error {
			_, err := h.ListDistributionItems(ctx, &payrollv1.ListDistributionItemsRequest{Id: 1})
			return err
		}, noPerm, apperr.CodePermissionDenied},
		"list no company": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{})
			return err
		}, good, apperr.CodeValidation},
		"list bad status": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Status: "X"})
			return err
		}, good, apperr.CodeValidation},
		"list limit 201": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Limit: 201})
			return err
		}, good, apperr.CodeValidation},
		"list long cursor": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Cursor: strings.Repeat("1", 101)})
			return err
		}, good, apperr.CodeValidation},
		"list bad yymm": {func(ctx context.Context) error {
			_, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Yymm: 1000000})
			return err
		}, good, apperr.CodeValidation},
		"get no id": {func(ctx context.Context) error {
			_, err := h.GetDistributionBatch(ctx, &payrollv1.GetDistributionBatchRequest{})
			return err
		}, good, apperr.CodeValidation},
		"items no id": {func(ctx context.Context) error {
			_, err := h.ListDistributionItems(ctx, &payrollv1.ListDistributionItemsRequest{})
			return err
		}, good, apperr.CodeValidation},
		"items bad status": {func(ctx context.Context) error {
			_, err := h.ListDistributionItems(ctx, &payrollv1.ListDistributionItemsRequest{Id: 1, Status: "DONE"})
			return err
		}, good, apperr.CodeValidation},
		"items limit": {func(ctx context.Context) error {
			_, err := h.ListDistributionItems(ctx, &payrollv1.ListDistributionItemsRequest{Id: 1, Limit: -1})
			return err
		}, good, apperr.CodeValidation},
	} {
		if err := c.call(c.ctx); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times for refused requests", f.calls)
	}
	if _, err := (&RunHandler{}).GetDistributionBatch(good, &payrollv1.GetDistributionBatchRequest{Id: 1}); err == nil {
		t.Fatal("unconfigured handler must fail")
	}
}

// Mapping: filters reach the service, counts and cursor come back, no field outside the proto message can leak.
func TestDistributionRPCs_Mapping(t *testing.T) {
	f := &fakeDist{next: "7",
		batches: []distribution.Batch{{ID: 9, CompanyID: 1, Division: "SOLO", DocType: "SLIP_GAJI", YYMM: 203605, Status: "DONE",
			Total: 3, Sent: 2, Failed: 1, CreatedBy: "u", CreatedAt: "2036-06-01T08:00:00Z"}},
		detail: distribution.BatchDetail{Batch: distribution.Batch{ID: 9, Division: "SOLO"}, StatusCounts: map[string]int{"SENT": 2, "FAILED": 1}},
		items: []distribution.Item{{ID: 1, NIK: "N1", Nama: "Satu", EmailMasked: "s***@example.test", Status: "FAILED", Attempts: 2,
			LastError: "rcpt s***@example.test refused"}}}
	h := (&RunHandler{}).WithDistribution(f)
	ctx := glCtx(t, permReportView, permSlipMailSend)

	lr, err := h.ListDistributionBatches(ctx, &payrollv1.ListDistributionBatchesRequest{CompanyId: 1, Division: "SOLO", DocType: "SLIP_GAJI",
		Yymm: 203605, Status: "DONE", Limit: 10, Cursor: "20"})
	if err != nil || len(lr.GetData()) != 1 || lr.GetNextCursor() != "7" || lr.GetData()[0].GetSent() != 2 || lr.GetData()[0].GetYymm() != 203605 {
		t.Fatalf("list: %v %v", lr, err)
	}
	if f.bf.CompanyID != 1 || f.bf.Division != "SOLO" || f.bf.DocType != "SLIP_GAJI" || f.bf.YYMM != 203605 || f.bf.Status != "DONE" || f.bf.Limit != 10 || f.bf.Cursor != "20" {
		t.Fatalf("filter %+v", f.bf)
	}
	gr, err := h.GetDistributionBatch(ctx, &payrollv1.GetDistributionBatchRequest{Id: 9})
	if err != nil || gr.GetStatusCounts()["SENT"] != 2 || gr.GetStatusCounts()["FAILED"] != 1 || gr.GetData().GetId() != 9 {
		t.Fatalf("get: %v %v", gr, err)
	}
	ir, err := h.ListDistributionItems(ctx, &payrollv1.ListDistributionItemsRequest{Id: 9, Status: "FAILED", Limit: 5})
	if err != nil || len(ir.GetData()) != 1 || ir.GetData()[0].GetEmailMasked() != "s***@example.test" || ir.GetData()[0].GetAttempts() != 2 {
		t.Fatalf("items: %v %v", ir, err)
	}
	if f.itf.BatchID != 9 || f.itf.Status != "FAILED" || f.itf.Limit != 5 {
		t.Fatalf("item filter %+v", f.itf)
	}
	// Service errors (e.g. NOT_FOUND for a batch outside the scope) keep their code.
	f.err = apperr.New(apperr.CodeNotFound, "batch distribusi tidak ditemukan", nil)
	if _, err := h.GetDistributionBatch(ctx, &payrollv1.GetDistributionBatchRequest{Id: 9}); glCode(err) != apperr.CodeNotFound {
		t.Fatalf("not found: %v", err)
	}
}
