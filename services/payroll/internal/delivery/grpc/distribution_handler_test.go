package grpc

import (
	"bytes"
	"context"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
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
	pq      report.Query
	po      distribution.CreateOptions
	pres    distribution.PrecheckResult
	rep     distribution.BatchReport
	repID   int64
}

func (f *fakeDist) ExportReport(_ context.Context, id int64) (distribution.BatchReport, error) {
	f.calls++
	f.repID = id
	return f.rep, f.err
}

func (f *fakeDist) Precheck(_ context.Context, q report.Query, o distribution.CreateOptions) (distribution.PrecheckResult, error) {
	f.calls++
	f.pq, f.po = q, o
	return f.pres, f.err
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
	for _, m := range []string{"ListDistributionBatches", "GetDistributionBatch", "ListDistributionItems", "PrecheckDistribution", "ExportDistributionReport"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Errorf("%s mapped to %q", m, p)
		}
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
		"precheck no mail.send": {func(ctx context.Context) error {
			_, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 203605})
			return err
		}, noPerm, apperr.CodePermissionDenied},
		"precheck no company": {func(ctx context.Context) error {
			_, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{Division: "SOLO", Yymm: 203605})
			return err
		}, good, apperr.CodeValidation},
		"precheck no division": {func(ctx context.Context) error {
			_, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Yymm: 203605})
			return err
		}, good, apperr.CodeValidation},
		"precheck bad yymm": {func(ctx context.Context) error {
			_, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 1000000})
			return err
		}, good, apperr.CodeValidation},
		"precheck other division": {func(ctx context.Context) error {
			_, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "JAKARTA", Yymm: 203605})
			return err
		}, good, apperr.CodeDivisionForbidden},
		"export no mail.send": {func(ctx context.Context) error {
			_, err := h.ExportDistributionReport(ctx, &payrollv1.ExportDistributionReportRequest{Id: 1})
			return err
		}, noPerm, apperr.CodePermissionDenied},
		"export no id": {func(ctx context.Context) error {
			_, err := h.ExportDistributionReport(ctx, &payrollv1.ExportDistributionReportRequest{})
			return err
		}, good, apperr.CodeValidation},
		"export negative id": {func(ctx context.Context) error {
			_, err := h.ExportDistributionReport(ctx, &payrollv1.ExportDistributionReportRequest{Id: -3})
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

// Precheck: the request reaches the service as a plain Query (no AllowOpen) and the counts/lists come back unchanged;
// business errors keep their code.
func TestPrecheckDistribution_Mapping(t *testing.T) {
	f := &fakeDist{pres: distribution.PrecheckResult{ExistingBatchID: 5, CreateResult: distribution.CreateResult{
		Total: 4, Queued: 1, NoEmail: 1, NoBirthDate: 1, Dup: 1,
		NoEmailNIK: []string{"A"}, NoBirthDateNIK: []string{"B"}, DuplicateEmailNIK: []string{"C"}}}}
	h := (&RunHandler{}).WithDistribution(f)
	ctx := glCtx(t, permReportView, permSlipMailSend)
	r, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 203605, AllowDuplicateEmail: true})
	if err != nil || r.GetTotal() != 4 || r.GetQueued() != 1 || r.GetNoEmail() != 1 || r.GetNoBirthDate() != 1 || r.GetDuplicateEmail() != 1 ||
		r.GetExistingBatchId() != 5 || r.GetNoEmailNiks()[0] != "A" || r.GetNoBirthDateNiks()[0] != "B" || r.GetDuplicateEmailNiks()[0] != "C" {
		t.Fatalf("precheck: %v %v", r, err)
	}
	if f.pq.CompanyID != 1 || f.pq.Division != "SOLO" || f.pq.YYMM != 203605 || f.pq.AllowOpen || !f.po.AllowDuplicateEmail {
		t.Fatalf("query %+v opts %+v", f.pq, f.po)
	}
	f.err = report.ErrPeriodNotApproved
	if _, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 203605}); glCode(err) != apperr.CodeBusinessRule {
		t.Fatalf("open period: %v", err)
	}
	f.err = distribution.ErrNoTemplate
	if _, err := h.PrecheckDistribution(ctx, &payrollv1.PrecheckDistributionRequest{CompanyId: 1, Division: "SOLO", Yymm: 203605}); glCode(err) != apperr.CodeBusinessRule {
		t.Fatalf("no template: %v", err)
	}
}

// Export: the id reaches the service; the workbook, name and row count come back; service errors keep their code.
func TestExportDistributionReport_Mapping(t *testing.T) {
	f := &fakeDist{rep: distribution.BatchReport{BatchID: 12, YYMM: 202701, Division: "SOLO", Status: "DONE", Total: 1, Sent: 1,
		Rows: []distribution.ItemRow{{ItemID: 1, NIK: "N1", Nama: "Satu", Email: "s***@example.test", Status: "SENT", Message: "<secret@payroll>"}}}}
	h := (&RunHandler{}).WithDistribution(f)
	ctx := glCtx(t, permReportView, permSlipMailSend)
	r, err := h.ExportDistributionReport(ctx, &payrollv1.ExportDistributionReportRequest{Id: 12})
	if err != nil || f.repID != 12 || r.GetFileName() != "distribusi_SOLO_2701_batch12.xlsx" || r.GetRowCount() != 1 || len(r.GetFileContent()) == 0 {
		t.Fatalf("export: %v %v", r, err)
	}
	if bytes.Contains(r.GetFileContent(), []byte("secret@payroll")) {
		t.Fatal("Message-ID leaked")
	}
	f.err = apperr.New(apperr.CodeNotFound, "batch distribusi tidak ditemukan", nil)
	if _, err := h.ExportDistributionReport(ctx, &payrollv1.ExportDistributionReportRequest{Id: 12}); glCode(err) != apperr.CodeNotFound {
		t.Fatalf("not found: %v", err)
	}
}
