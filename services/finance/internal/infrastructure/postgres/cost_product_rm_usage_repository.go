package postgres

import (
	"context"
	"fmt"

	"github.com/shopspring/decimal"

	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
)

// CostProductRmUsageRepository implements domain.RmUsageReader (read-only "where used").
type CostProductRmUsageRepository struct{ db *DB }

// NewCostProductRmUsageRepository constructs the repository.
func NewCostProductRmUsageRepository(db *DB) *CostProductRmUsageRepository {
	return &CostProductRmUsageRepository{db: db}
}

var _ domain.RmUsageReader = (*CostProductRmUsageRepository)(nil)

// rmUsageSQL: per parent, take its own head (COMPLETE preferred, else LOCKED; newest version) and
// sum the ratios of rows whose parent is that same product, so sub-trees embedded in other heads
// are never double counted.
const rmUsageSQL = `
WITH head AS (
  SELECT DISTINCT ON (h.crh_product_sys_id) h.crh_product_sys_id AS pid, h.crh_head_id, h.crh_routing_status, h.crh_version
  FROM cost_route_head h
  WHERE h.crh_deleted_at IS NULL AND h.crh_routing_status IN ('COMPLETE','LOCKED')
    AND h.crh_product_sys_id IN (SELECT crm_parent_product_sys_id FROM cost_route_rm WHERE crm_rm_product_sys_id = $1)
  ORDER BY h.crh_product_sys_id, CASE WHEN h.crh_routing_status = 'COMPLETE' THEN 0 ELSE 1 END, h.crh_version DESC, h.crh_head_id DESC
), u AS (
  SELECT head.pid, SUM(crm.crm_route_rm_ratio) AS ratio, head.crh_head_id, head.crh_routing_status, head.crh_version
  FROM cost_route_rm crm
  JOIN cost_route_seq crs ON crs.crs_seq_id = crm.crm_seq_id AND crs.crs_deleted_at IS NULL
  JOIN head ON head.crh_head_id = crs.crs_head_id AND head.pid = crm.crm_parent_product_sys_id
  WHERE crm.crm_rm_product_sys_id = $1
  GROUP BY head.pid, head.crh_head_id, head.crh_routing_status, head.crh_version
)
SELECT pm.cpm_product_sys_id, pm.cpm_product_code, pm.cpm_product_name, COALESCE(pt.cpt_type_code,''), COALESCE(pt.cpt_type_name,''),
       COALESCE(pm.cpm_shade_code,''), COALESCE(pm.cpm_erp_item_code,''), pm.cpm_is_active,
       u.ratio, u.crh_head_id, u.crh_routing_status, u.crh_version, COUNT(*) OVER() AS total
FROM u JOIN cost_product_master pm ON pm.cpm_product_sys_id = u.pid
LEFT JOIN cost_product_type pt ON pt.cpt_type_id = pm.cpm_product_type_id
WHERE ($2 OR pm.cpm_is_active)
  AND ($3 = '' OR pm.cpm_product_code ILIKE $3 OR pm.cpm_product_name ILIKE $3 OR pm.cpm_erp_item_code ILIKE $3)
ORDER BY pm.cpm_product_code, pm.cpm_product_sys_id
LIMIT $4 OFFSET $5`

// ListRmUsages returns the parents using f.ProductSysID as RM plus the total match count.
// Total is 0 when the requested page is past the end (window count has no rows to ride on).
func (r *CostProductRmUsageRepository) ListRmUsages(ctx context.Context, f domain.RmUsageFilter) ([]domain.RmUsage, int64, error) {
	page := max(f.Page, 1)
	size := min(max(f.PageSize, 1), 200)
	pattern := ""
	if f.Search != "" {
		pattern = "%" + escapeLikePattern(f.Search) + "%"
	}
	rows, err := r.db.QueryContext(ctx, rmUsageSQL, f.ProductSysID, f.IncludeInactive, pattern, size, (page-1)*size)
	if err != nil {
		return nil, 0, fmt.Errorf("list rm usages: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			_ = cerr
		}
	}()

	out := []domain.RmUsage{}
	var total int64
	for rows.Next() {
		var u domain.RmUsage
		var ratio decimal.Decimal
		if err := rows.Scan(&u.ParentProductSysID, &u.ParentProductCode, &u.ParentProductName, &u.ParentTypeCode, &u.ParentTypeName,
			&u.ParentShadeCode, &u.ParentErpItemCode, &u.ParentIsActive, &ratio, &u.RouteHeadID, &u.RoutingStatus, &u.RoutingVersion, &total); err != nil {
			return nil, 0, fmt.Errorf("scan rm usage: %w", err)
		}
		u.Ratio = ratio
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate rm usages: %w", err)
	}
	return out, total, nil
}
