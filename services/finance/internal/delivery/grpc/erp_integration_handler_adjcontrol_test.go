package grpc

import (
	"context"
	"errors"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"
)

type fakeAdjControl struct {
	in  []domain.AdjControlInput
	err error
}

func (f fakeAdjControl) ListAdjControl(context.Context, int64) ([]domain.AdjControlInput, error) {
	return f.in, f.err
}

func TestErpIntegrationHandler_AdjControl(t *testing.T) {
	std := decimal.NewNullDecimal(decimal.RequireFromString("21.123456"))
	in := []domain.AdjControlInput{
		{TxnCode: "T", ItemCode: "POY1", GradeCode: "A", ShadeCode: "S", ItemCount: 2, QtyKg: decimal.NewFromInt(10), StdRate: std},
		{TxnCode: "T", ItemCode: "X", QtyKg: decimal.NewFromInt(1)},
	}
	mk := func(ctrl fakeAdjControl, b fakeBatchReader) *ErpIntegrationHandler {
		return NewErpIntegrationGRPCHandler(ErpIntegrationDeps{Batches: b, AdjControl: ctrl})
	}
	ok := fakeBatchReader{b: newTestBatch(t)}

	t.Run("list maps rows and totals", func(t *testing.T) {
		resp, err := mk(fakeAdjControl{in: in}, ok).ListErpAdjControlReport(ctxWith(), &financev1.ListErpAdjControlReportRequest{BatchId: 1})
		require.NoError(t, err)
		require.True(t, resp.Base.IsSuccess)
		require.Len(t, resp.Data, 2)
		assert.Equal(t, "POY1", resp.Data[0].ItemCode)
		assert.Equal(t, "21.12346", resp.Data[0].NewRate)
		assert.Equal(t, "211.2346", resp.Data[0].NewValue)
		assert.Equal(t, []string{"RATE_GT_20"}, resp.Data[0].Flags)
		assert.Equal(t, []string{"NOT_COVERED"}, resp.Data[1].Flags)
		assert.Empty(t, resp.Data[1].NewValue)
		assert.Equal(t, int32(2), resp.Totals.RowCount)
		assert.Equal(t, int32(1), resp.Totals.RateGt_20Count)
	})
	t.Run("flag filter", func(t *testing.T) {
		resp, err := mk(fakeAdjControl{in: in}, ok).ListErpAdjControlReport(ctxWith(), &financev1.ListErpAdjControlReportRequest{BatchId: 1, Flag: "NOT_COVERED"})
		require.NoError(t, err)
		assert.Len(t, resp.Data, 1)
	})
	t.Run("batch missing", func(t *testing.T) {
		resp, err := mk(fakeAdjControl{}, fakeBatchReader{err: domain.ErrBatchNotFound}).ListErpAdjControlReport(ctxWith(), &financev1.ListErpAdjControlReportRequest{BatchId: 1})
		require.NoError(t, err)
		assert.Equal(t, "404", resp.Base.StatusCode)
	})
	t.Run("repo error", func(t *testing.T) {
		resp, err := mk(fakeAdjControl{err: errors.New("boom")}, ok).ListErpAdjControlReport(ctxWith(), &financev1.ListErpAdjControlReportRequest{BatchId: 1})
		require.NoError(t, err)
		assert.False(t, resp.Base.IsSuccess)
	})
	t.Run("export", func(t *testing.T) {
		resp, err := mk(fakeAdjControl{in: in}, ok).ExportErpAdjControlReport(ctxWith(), &financev1.ExportErpAdjControlReportRequest{BatchId: 1})
		require.NoError(t, err)
		assert.True(t, resp.Base.IsSuccess)
		assert.NotEmpty(t, resp.FileContent)
		assert.Contains(t, resp.FileName, "erp_adj_control_")
	})
}
