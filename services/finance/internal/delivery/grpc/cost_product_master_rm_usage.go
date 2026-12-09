package grpc

import (
	"context"

	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	app "github.com/mutugading/goapps-backend/services/finance/internal/application/costproductmaster"
	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
)

// WithRmUsages wires the reader backing ListCostProductRmUsages; nil → the RPC returns an error response.
func (h *CostProductMasterHandler) WithRmUsages(r domain.RmUsageReader) {
	h.rmUsageHandler = app.NewListRmUsagesHandler(r)
}

// ListCostProductRmUsages lists the products whose own routing uses the given product as RM.
func (h *CostProductMasterHandler) ListCostProductRmUsages(ctx context.Context, req *financev1.ListCostProductRmUsagesRequest) (*financev1.ListCostProductRmUsagesResponse, error) {
	if baseResp := h.validation.ValidateRequest(req); baseResp != nil {
		return &financev1.ListCostProductRmUsagesResponse{Base: baseResp}, nil
	}
	if h.rmUsageHandler == nil {
		return &financev1.ListCostProductRmUsagesResponse{Base: InternalErrorResponse("rm usage not configured")}, nil
	}
	page, pageSize := paginationFromProto(req.Pagination)
	res, err := h.rmUsageHandler.Handle(ctx, app.ListRmUsagesQuery{
		ProductSysID:    req.GetProductSysId(),
		Search:          req.GetSearch(),
		IncludeInactive: req.GetIncludeInactive(),
		Page:            int(page),
		PageSize:        int(pageSize),
	})
	if err != nil {
		return &financev1.ListCostProductRmUsagesResponse{Base: productMasterErrToBase(err)}, nil
	}
	items := make([]*financev1.CostProductRmUsage, 0, len(res.Items))
	for _, u := range res.Items {
		items = append(items, &financev1.CostProductRmUsage{
			ParentProductSysId:    u.ParentProductSysID,
			ParentProductCode:     u.ParentProductCode,
			ParentProductName:     u.ParentProductName,
			ParentProductTypeCode: u.ParentTypeCode,
			ParentProductTypeName: u.ParentTypeName,
			ParentShadeCode:       u.ParentShadeCode,
			ParentErpItemCode:     u.ParentErpItemCode,
			ParentIsActive:        u.ParentIsActive,
			Ratio:                 u.Ratio.InexactFloat64(),
			RouteHeadId:           u.RouteHeadID,
			RoutingStatus:         u.RoutingStatus,
			RoutingVersion:        u.RoutingVersion,
		})
	}
	return &financev1.ListCostProductRmUsagesResponse{
		Base:       successResponse("OK"),
		Data:       items,
		Pagination: paginationResponse(safeIntToInt32(res.Page), safeIntToInt32(res.PageSize), res.Total),
	}, nil
}
