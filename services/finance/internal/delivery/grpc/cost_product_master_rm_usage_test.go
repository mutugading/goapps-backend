package grpc

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonv1 "github.com/mutugading/goapps-backend/gen/common/v1"
	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
)

type fakeRmUsageReader struct {
	got   domain.RmUsageFilter
	items []domain.RmUsage
	total int64
}

func (f *fakeRmUsageReader) ListRmUsages(_ context.Context, fl domain.RmUsageFilter) ([]domain.RmUsage, int64, error) {
	f.got = fl
	return f.items, f.total, nil
}

func TestListCostProductRmUsages_MapsAndPaginates(t *testing.T) {
	h, _ := newCPMHandlerForTest(t)
	r := &fakeRmUsageReader{total: 41, items: []domain.RmUsage{{
		ParentProductSysID: 5, ParentProductCode: "P5", Ratio: decimal.RequireFromString("0.75"),
		RouteHeadID: 9, RoutingStatus: "COMPLETE", RoutingVersion: 2,
	}}}
	h.WithRmUsages(r)

	resp, err := h.ListCostProductRmUsages(context.Background(), &financev1.ListCostProductRmUsagesRequest{
		ProductSysId: 1906, Search: "p", Pagination: &commonv1.PaginationRequest{Page: 2, PageSize: 20},
	})
	require.NoError(t, err)
	require.True(t, resp.GetBase().GetIsSuccess(), resp.GetBase().GetMessage())
	assert.Equal(t, domain.RmUsageFilter{ProductSysID: 1906, Search: "p", Page: 2, PageSize: 20}, r.got)
	require.Len(t, resp.GetData(), 1)
	assert.Equal(t, 0.75, resp.GetData()[0].GetRatio())
	assert.Equal(t, "COMPLETE", resp.GetData()[0].GetRoutingStatus())
	assert.Equal(t, int32(3), resp.GetPagination().GetTotalPages())
	assert.Equal(t, int64(41), resp.GetPagination().GetTotalItems())
}

func TestListCostProductRmUsages_PaginationReportsClampedSize(t *testing.T) {
	h, _ := newCPMHandlerForTest(t)
	h.WithRmUsages(&fakeRmUsageReader{total: 450})
	resp, err := h.ListCostProductRmUsages(context.Background(), &financev1.ListCostProductRmUsagesRequest{
		ProductSysId: 1, Pagination: &commonv1.PaginationRequest{Page: 1, PageSize: 500},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(200), resp.GetPagination().GetPageSize())
	assert.Equal(t, int32(3), resp.GetPagination().GetTotalPages())
}

func TestListCostProductRmUsages_NotConfigured(t *testing.T) {
	h, _ := newCPMHandlerForTest(t)
	resp, err := h.ListCostProductRmUsages(context.Background(), &financev1.ListCostProductRmUsagesRequest{ProductSysId: 1})
	require.NoError(t, err)
	assert.False(t, resp.GetBase().GetIsSuccess())
}
