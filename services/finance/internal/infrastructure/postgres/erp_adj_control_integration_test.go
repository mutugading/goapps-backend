// Integration test for ErpStdCostRepository.ListAdjControl (demand x std join).
// LOCAL throwaway PostgreSQL only, via internal/testutil/pgcontainer. Skipped
// unless INTEGRATION_TEST=true.
package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"
	"github.com/mutugading/goapps-backend/services/finance/internal/infrastructure/postgres"
)

func TestErpAdjControlIntegration(t *testing.T) {
	ctx := context.Background()
	f := newErpBatchFixture(ctx, t)
	repo := postgres.NewErpStdCostRepository(f.db)
	id := insertBatch(ctx, t, f.raw, "202612", 1, "DERIVED")
	other := insertBatch(ctx, t, f.raw, "202610", 1, "DERIVED")

	// erpStdRows(2): YRN000000 AX (OK, std set) and YRN000000 B, shade S1.
	_, err := repo.Replace(ctx, id, "202612", erpStdRows(2, ""))
	require.NoError(t, err)
	_, err = f.raw.ExecContext(ctx, `
		INSERT INTO cst_erp_adj_demand (ced_batch_id, ced_period, ced_txn_code, ced_item_kind, ced_item_code,
		       ced_grade_code, ced_shade_code, ced_item_count, ced_rate_variants, ced_qty_kg, ced_min_rate, ced_max_rate,
		       ced_adj_val, ced_approved_items, ced_posted_items)
		VALUES ($1, '202612', 'INV_ADJ', 'YARN', 'YRN000000 ', ' AX', 'S1', 2, 1, 1.5, 1, 2, 3, 0, 1),
		       ($1, '202612', 'INV_ADJ', 'YARN', 'NOSTD', 'AX', 'S1', 1, 1, 4, NULL, NULL, NULL, 0, 0),
		       ($2, '202610', 'INV_ADJ', 'YARN', 'YRN000000', 'AX', 'S1', 1, 1, 100, 1, 1, 1, 0, 0)`, id, other)
	require.NoError(t, err)

	got, err := repo.ListAdjControl(ctx, id)
	require.NoError(t, err)
	require.Len(t, got, 2)
	by := map[string]erpintegration.AdjControlInput{}
	for _, g := range got {
		by[g.ItemCode] = g
	}
	m := by["YRN000000"] // padded codes trimmed and joined
	assert.Equal(t, "AX", m.GradeCode)
	assert.True(t, m.StdRate.Valid)
	assert.Equal(t, 1, m.PostedItems)
	assert.Equal(t, "1.5", m.QtyKg.String())
	assert.Equal(t, "3", m.AdjVal.Decimal.String())
	assert.False(t, by["NOSTD"].StdRate.Valid)
	assert.False(t, by["NOSTD"].AdjVal.Valid)
}
