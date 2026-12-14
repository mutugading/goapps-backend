// Integration test for CostProductRmUsageRepository ("where used"). LOCAL PostgreSQL only, via
// internal/testutil/pgcontainer. Skipped unless INTEGRATION_TEST=true.
package postgres_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cpm "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
	"github.com/mutugading/goapps-backend/services/finance/internal/infrastructure/postgres"
	"github.com/mutugading/goapps-backend/services/finance/internal/testutil/pgcontainer"
)

type rmUsageIT struct {
	ctx context.Context
	t   *testing.T
	raw *sql.DB
	typ int32
	n   int
}

func (e *rmUsageIT) product(name string, active bool) int64 {
	var id int64
	require.NoError(e.t, e.raw.QueryRowContext(e.ctx, `
		INSERT INTO cost_product_master (cpm_product_code, cpm_product_type_id, cpm_product_name, cpm_is_active, cpm_created_by, cpm_updated_by)
		VALUES (generate_cost_product_code($1, NOW()), $1, $2, $3, 'it', 'it') RETURNING cpm_product_sys_id`,
		e.typ, name, active).Scan(&id))
	return id
}

func (e *rmUsageIT) head(pid int64, status string, version int, deleted bool) int64 {
	var id int64
	require.NoError(e.t, e.raw.QueryRowContext(e.ctx, `
		INSERT INTO cost_route_head (crh_product_sys_id, crh_routing_status, crh_version, crh_created_by, crh_deleted_at)
		VALUES ($1, $2, $3, 'it', CASE WHEN $4 THEN NOW() END) RETURNING crh_head_id`,
		pid, status, version, deleted).Scan(&id))
	return id
}

// seq adds a sequence of head owned by seqProduct; level auto-increments per call.
func (e *rmUsageIT) seq(head, seqProduct int64, deleted bool) int64 {
	e.n++
	var id int64
	require.NoError(e.t, e.raw.QueryRowContext(e.ctx, `
		INSERT INTO cost_route_seq (crs_head_id, crs_product_sys_id, crs_route_level, crs_route_seq, crs_created_by, crs_deleted_at)
		VALUES ($1, $2, $3, 1, 'it', CASE WHEN $4 THEN NOW() END) RETURNING crs_seq_id`,
		head, seqProduct, e.n, deleted).Scan(&id))
	return id
}

func (e *rmUsageIT) rm(seq, parent, rmProduct int64, ratio string) {
	_, err := e.raw.ExecContext(e.ctx, `
		INSERT INTO cost_route_rm (crm_seq_id, crm_parent_product_sys_id, crm_rm_type, crm_rm_product_sys_id, crm_route_rm_ratio, crm_created_by)
		VALUES ($1, $2, 'PRODUCT', $3, CAST($4 AS numeric), 'it')`, seq, parent, rmProduct, ratio)
	require.NoError(e.t, err)
}

func TestCostProductRmUsageIntegration(t *testing.T) {
	if os.Getenv("INTEGRATION_TEST") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TEST=true to run.")
	}
	ctx := context.Background()
	srv := pgcontainer.Start(ctx, t)
	raw := srv.CreateDatabase(t, "cpm_rm_usage_it", "")
	mig, err := pgcontainer.NewMigrator(ctx, raw, "../../../migrations/postgres")
	require.NoError(t, err)
	require.NoError(t, mig.Up(ctx))

	e := &rmUsageIT{ctx: ctx, t: t, raw: raw}
	require.NoError(t, raw.QueryRowContext(ctx, `
		INSERT INTO cost_product_type (cpt_type_code, cpt_type_name) VALUES ('RUT','RM usage type')
		ON CONFLICT (cpt_type_code) DO UPDATE SET cpt_type_name = EXCLUDED.cpt_type_name RETURNING cpt_type_id`).Scan(&e.typ))

	x := e.product("RM X", true)
	a := e.product("Parent A", true)
	b := e.product("Parent B", true)
	c := e.product("Parent C", true)
	d := e.product("Parent D", true)
	ei := e.product("Parent E inactive", false)
	f := e.product("Parent F", true)

	// A: COMPLETE head, X in two seqs (and one deleted seq that must be ignored).
	ha := e.head(a, "COMPLETE", 1, false)
	e.rm(e.seq(ha, a, false), a, x, "0.3")
	e.rm(e.seq(ha, a, false), a, x, "0.2")
	e.rm(e.seq(ha, a, true), a, x, "0.9")
	// B: only a deleted COMPLETE head and a DRAFT head.
	e.rm(e.seq(e.head(b, "COMPLETE", 1, true), b, false), b, x, "0.5")
	e.rm(e.seq(e.head(b, "DRAFT", 2, false), b, false), b, x, "0.5")
	// C: own head LOCKED.
	hc := e.head(c, "LOCKED", 3, false)
	e.rm(e.seq(hc, c, false), c, x, "0.4")
	// D: head embeds A's sub-tree (seq of A, rm row parent=A) but D itself does not use X.
	hd := e.head(d, "COMPLETE", 1, false)
	e.rm(e.seq(hd, a, false), a, x, "0.3")
	// E inactive.
	e.rm(e.seq(e.head(ei, "COMPLETE", 1, false), ei, false), ei, x, "0.1")
	// F: LOCKED v1 and COMPLETE v2 -> COMPLETE wins; also a LOCKED newer one.
	e.rm(e.seq(e.head(f, "LOCKED", 5, false), f, false), f, x, "0.8")
	e.rm(e.seq(e.head(f, "COMPLETE", 2, false), f, false), f, x, "0.6")

	repo := postgres.NewCostProductRmUsageRepository(postgres.NewDBFromSQL(raw))
	list := func(fl cpm.RmUsageFilter) ([]cpm.RmUsage, int64) {
		fl.ProductSysID = x
		if fl.Page == 0 {
			fl.Page, fl.PageSize = 1, 50
		}
		items, total, err := repo.ListRmUsages(ctx, fl)
		require.NoError(t, err)
		return items, total
	}
	ids := func(items []cpm.RmUsage) []int64 {
		out := []int64{}
		for _, u := range items {
			out = append(out, u.ParentProductSysID)
		}
		return out
	}

	t.Run("active parents only; B excluded, D not listed, A once with summed ratio", func(t *testing.T) {
		items, total := list(cpm.RmUsageFilter{})
		assert.ElementsMatch(t, []int64{a, c, f}, ids(items))
		assert.Equal(t, int64(3), total)
		for _, u := range items {
			switch u.ParentProductSysID {
			case a:
				assert.Equal(t, "0.5", u.Ratio.String())
				assert.Equal(t, ha, u.RouteHeadID)
				assert.Equal(t, "COMPLETE", u.RoutingStatus)
			case c:
				assert.Equal(t, "LOCKED", u.RoutingStatus)
				assert.Equal(t, int32(3), u.RoutingVersion)
			case f:
				assert.Equal(t, "0.6", u.Ratio.String())
				assert.Equal(t, "COMPLETE", u.RoutingStatus)
			}
			assert.Equal(t, "RUT", u.ParentTypeCode)
		}
	})

	t.Run("include inactive", func(t *testing.T) {
		items, total := list(cpm.RmUsageFilter{IncludeInactive: true})
		assert.ElementsMatch(t, []int64{a, c, ei, f}, ids(items))
		assert.Equal(t, int64(4), total)
	})

	t.Run("search by code and wildcard escaping", func(t *testing.T) {
		var code string
		require.NoError(t, raw.QueryRowContext(ctx, `SELECT cpm_product_code FROM cost_product_master WHERE cpm_product_sys_id=$1`, c).Scan(&code))
		items, total := list(cpm.RmUsageFilter{Search: code})
		assert.Equal(t, []int64{c}, ids(items))
		assert.Equal(t, int64(1), total)
		items, total = list(cpm.RmUsageFilter{Search: "%"})
		assert.Empty(t, items)
		assert.Zero(t, total)
	})

	t.Run("pagination total", func(t *testing.T) {
		items, total := list(cpm.RmUsageFilter{Page: 1, PageSize: 1})
		assert.Len(t, items, 1)
		assert.Equal(t, int64(3), total)
		items, total = list(cpm.RmUsageFilter{Page: 3, PageSize: 1})
		assert.Len(t, items, 1)
		assert.Equal(t, int64(3), total)
	})

	t.Run("unknown product yields empty", func(t *testing.T) {
		items, total, err := repo.ListRmUsages(ctx, cpm.RmUsageFilter{ProductSysID: 999999999, Page: 1, PageSize: 10})
		require.NoError(t, err)
		assert.Empty(t, items)
		assert.Zero(t, total)
	})
}
