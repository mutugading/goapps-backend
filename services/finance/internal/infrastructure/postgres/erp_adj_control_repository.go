package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"
)

// ListAdjControl returns the batch's ADJ demand rows left-joined to the
// valued (status OK, std set) std rows of the same batch, grade/shade key.
func (r *ErpStdCostRepository) ListAdjControl(ctx context.Context, batchID int64) (out []erpintegration.AdjControlInput, err error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT btrim(d.ced_txn_code), btrim(d.ced_item_code), COALESCE(d.ced_item_name, c.cesc_item_name, ''),
       btrim(d.ced_grade_code), btrim(d.ced_shade_code), d.ced_item_count, d.ced_posted_items,
       d.ced_qty_kg::text, d.ced_min_rate::text, d.ced_max_rate::text, d.ced_adj_val::text,
       c.cesc_std_cost::text
  FROM cst_erp_adj_demand d
  LEFT JOIN cst_erp_std_cost c
    ON c.cesc_batch_id = d.ced_batch_id AND c.cesc_item_code = btrim(d.ced_item_code)
   AND c.cesc_grade_code = btrim(d.ced_grade_code) AND c.cesc_shade_code = btrim(d.ced_shade_code)
   AND c.cesc_status = 'OK' AND c.cesc_std_cost IS NOT NULL
 WHERE d.ced_batch_id = $1`, batchID)
	if err != nil {
		return nil, fmt.Errorf("erp adj control list: %w", err)
	}
	defer closeRowsInto(rows, &err, "erp adj control list")
	for rows.Next() {
		var (
			x                      erpintegration.AdjControlInput
			qty                    string
			minR, maxR, val, stdRt sql.NullString
		)
		if err := rows.Scan(&x.TxnCode, &x.ItemCode, &x.ItemName, &x.GradeCode, &x.ShadeCode,
			&x.ItemCount, &x.PostedItems, &qty, &minR, &maxR, &val, &stdRt); err != nil {
			return nil, fmt.Errorf("erp adj control scan: %w", err)
		}
		if x.QtyKg, err = decimal.NewFromString(qty); err != nil {
			return nil, fmt.Errorf("erp adj control qty %q: %w", qty, err)
		}
		for _, p := range []struct {
			src sql.NullString
			dst *decimal.NullDecimal
		}{{minR, &x.MinRate}, {maxR, &x.MaxRate}, {val, &x.AdjVal}, {stdRt, &x.StdRate}} {
			if *p.dst, err = parseNullDecimalText(p.src); err != nil {
				return nil, fmt.Errorf("erp adj control decimal: %w", err)
			}
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("erp adj control rows: %w", err)
	}
	return out, nil
}

var _ erpintegration.AdjControlReader = (*ErpStdCostRepository)(nil)
