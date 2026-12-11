package grpc

import (
	"context"

	erpapp "github.com/mutugading/goapps-backend/services/finance/internal/application/erpintegration"
	erpdomain "github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"

	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
)

// ListErpAdjControlReport returns the pre-valuate control report (PG only).
func (h *ErpIntegrationHandler) ListErpAdjControlReport(ctx context.Context, req *financev1.ListErpAdjControlReportRequest) (*financev1.ListErpAdjControlReportResponse, error) {
	rows, tot, err := h.adjControl(ctx, req.GetBatchId(), req.GetFlag())
	if err != nil {
		return &financev1.ListErpAdjControlReportResponse{Base: erpErrBase(err)}, nil
	}
	return &financev1.ListErpAdjControlReportResponse{
		Base: erpOK("OK"), Data: erpAdjControlRows(rows), Totals: erpAdjControlTotals(tot),
	}, nil
}

// ExportErpAdjControlReport renders the control report as .xlsx.
func (h *ErpIntegrationHandler) ExportErpAdjControlReport(ctx context.Context, req *financev1.ExportErpAdjControlReportRequest) (*financev1.ExportErpAdjControlReportResponse, error) {
	b, err := h.d.Batches.GetByID(ctx, req.GetBatchId())
	if err != nil {
		return &financev1.ExportErpAdjControlReportResponse{Base: erpErrBase(err)}, nil
	}
	rows, _, err := h.adjControl(ctx, req.GetBatchId(), req.GetFlag())
	if err != nil {
		return &financev1.ExportErpAdjControlReportResponse{Base: erpErrBase(err)}, nil
	}
	content, name, err := erpapp.ExportAdjControl(b.Period(), req.GetBatchId(), rows)
	if err != nil {
		return &financev1.ExportErpAdjControlReportResponse{Base: erpErrBase(err)}, nil
	}
	return &financev1.ExportErpAdjControlReportResponse{Base: erpOK("Control report exported"), FileContent: content, FileName: name}, nil
}

func (h *ErpIntegrationHandler) adjControl(ctx context.Context, batchID int64, flag string) ([]erpdomain.AdjControlRow, erpdomain.AdjControlTotals, error) {
	if _, err := h.d.Batches.GetByID(ctx, batchID); err != nil {
		return nil, erpdomain.AdjControlTotals{}, err
	}
	in, err := h.d.AdjControl.ListAdjControl(ctx, batchID)
	if err != nil {
		return nil, erpdomain.AdjControlTotals{}, err
	}
	rows, tot := erpdomain.BuildAdjControl(in, flag)
	return rows, tot, nil
}

func erpAdjControlRows(rows []erpdomain.AdjControlRow) []*financev1.ErpAdjControlRow {
	out := make([]*financev1.ErpAdjControlRow, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, &financev1.ErpAdjControlRow{
			TxnCode: r.TxnCode, ItemCode: r.ItemCode, ItemName: r.ItemName,
			Grade1: r.Grade1, Grade2: r.Grade2, ItemCount: int32(r.ItemCount), //nolint:gosec // count fits int32
			QtyKg:      erpdomain.Round5(r.QtyKg).String(),
			OldMinRate: erpDec5(r.OldMinRate), OldMaxRate: erpDec5(r.OldMaxRate), OldValue: erpDec5(r.OldValue),
			NewRate: erpDec5(r.NewRate), NewValue: erpDec5(r.NewValue), Delta: erpDec5(r.Delta),
			Flags: r.Flags,
		})
	}
	return out
}

func erpAdjControlTotals(t erpdomain.AdjControlTotals) *financev1.ErpAdjControlTotals {
	return &financev1.ErpAdjControlTotals{
		RowCount: int32(t.RowCount), //nolint:gosec // count fits int32
		QtyKg:    erpdomain.Round5(t.QtyKg).String(), OldValue: erpdomain.Round5(t.OldValue).String(),
		NewValue: erpdomain.Round5(t.NewValue).String(), Delta: erpdomain.Round5(t.Delta).String(),
		NotCoveredCount: int32(t.NotCoveredCount), //nolint:gosec // count fits int32
		RateGt_20Count:  int32(t.RateGT20Count),   //nolint:gosec // count fits int32
		PostedCount:     int32(t.PostedCnt),       //nolint:gosec // count fits int32
	}
}
