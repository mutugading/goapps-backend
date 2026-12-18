package costproductmaster

import (
	"context"

	"github.com/shopspring/decimal"
)

// RmUsage is one parent product whose own routing (COMPLETE, else LOCKED) uses a given product as RM.
type RmUsage struct {
	ParentProductSysID int64
	ParentProductCode  string
	ParentProductName  string
	ParentTypeCode     string
	ParentTypeName     string
	ParentShadeCode    string
	ParentErpItemCode  string
	ParentIsActive     bool
	Ratio              decimal.Decimal // summed over the parent's sequences
	RouteHeadID        int64
	RoutingStatus      string
	RoutingVersion     int32
}

// RmUsageFilter selects the parents of one RM product.
type RmUsageFilter struct {
	ProductSysID    int64
	Search          string
	IncludeInactive bool
	Page            int
	PageSize        int
}

// RmUsageReader lists the products that use a product as RM ("where used").
// Kept separate from Repository so existing Repository fakes are unaffected.
type RmUsageReader interface {
	ListRmUsages(ctx context.Context, f RmUsageFilter) ([]RmUsage, int64, error)
}
