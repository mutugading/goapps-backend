package costproductmaster

import (
	"context"
	"fmt"

	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
)

// ListRmUsagesQuery is the input of ListRmUsagesHandler.
type ListRmUsagesQuery struct {
	ProductSysID    int64
	Search          string
	IncludeInactive bool
	Page            int
	PageSize        int
}

// ListRmUsagesResult is a page of RM usages.
type ListRmUsagesResult struct {
	Items    []domain.RmUsage
	Total    int64
	Page     int // effective (clamped) page
	PageSize int // effective (clamped) page size
}

// ListRmUsagesHandler lists the products that use a product as RM.
type ListRmUsagesHandler struct{ reader domain.RmUsageReader }

// NewListRmUsagesHandler constructs a ListRmUsagesHandler.
func NewListRmUsagesHandler(r domain.RmUsageReader) *ListRmUsagesHandler {
	return &ListRmUsagesHandler{reader: r}
}

// Handle clamps paging (default 20, max 200) and queries the reader.
// Unknown product ids simply yield an empty page.
func (h *ListRmUsagesHandler) Handle(ctx context.Context, q ListRmUsagesQuery) (ListRmUsagesResult, error) {
	page := max(q.Page, 1)
	size := q.PageSize
	if size < 1 {
		size = 20
	}
	size = min(size, 200)
	items, total, err := h.reader.ListRmUsages(ctx, domain.RmUsageFilter{
		ProductSysID: q.ProductSysID, Search: q.Search, IncludeInactive: q.IncludeInactive,
		Page: page, PageSize: size,
	})
	if err != nil {
		return ListRmUsagesResult{}, fmt.Errorf("list rm usages: %w", err)
	}
	return ListRmUsagesResult{Items: items, Total: total, Page: page, PageSize: size}, nil
}
