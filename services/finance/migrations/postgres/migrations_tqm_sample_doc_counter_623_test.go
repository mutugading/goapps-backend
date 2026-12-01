// Migration round-trip test for 000623 (tqm_sample_doc_counter). Local PostgreSQL
// only, via internal/testutil/pgcontainer. Skipped unless INTEGRATION_TEST=true.
package postgres_test

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mutugading/goapps-backend/services/finance/internal/testutil/pgcontainer"
)

const (
	preTqmSampleDocCounter623 uint64 = 622
	tqmSampleDocCounter623Ver uint64 = 623
)

func TestTqmSampleDocCounter623Migration(t *testing.T) {
	if os.Getenv("INTEGRATION_TEST") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TEST=true to run.")
	}
	ctx := context.Background()
	srv := pgcontainer.Start(ctx, t)
	db := srv.CreateDatabase(t, "tqm_sample_doc_counter_623_roundtrip", "")
	m, err := pgcontainer.NewMigrator(ctx, db, migDir)
	require.NoError(t, err)
	require.GreaterOrEqual(t, m.Latest(), tqmSampleDocCounter623Ver)
	require.NoError(t, m.UpTo(ctx, preTqmSampleDocCounter623))

	const tableQ = `SELECT count(*) FROM information_schema.tables WHERE table_name = 'tqm_sample_doc_counter'`
	assert.Equal(t, 0, count(ctx, t, db, tableQ))

	require.NoError(t, m.UpTo(ctx, tqmSampleDocCounter623Ver))
	assert.Equal(t, 1, count(ctx, t, db, tableQ))

	_, err = db.ExecContext(ctx, `INSERT INTO tqm_sample_doc_counter (doc_kind, period_key) VALUES ('XXX', 2026)`)
	assert.Error(t, err, "doc_kind CHECK must reject unknown kind")
	_, err = db.ExecContext(ctx, `INSERT INTO tqm_sample_doc_counter (doc_kind, period_key, last_no) VALUES ('SMA', 2026, -1)`)
	assert.Error(t, err, "last_no CHECK must reject negatives")
	_, err = db.ExecContext(ctx, `INSERT INTO tqm_sample_doc_counter (doc_kind, period_key) VALUES ('SMA', 2026)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tqm_sample_doc_counter (doc_kind, period_key) VALUES ('SMA', 2026)`)
	assert.Error(t, err, "primary key must reject duplicate (doc_kind, period_key)")

	require.NoError(t, m.DownTo(ctx, preTqmSampleDocCounter623))
	assert.Equal(t, 0, count(ctx, t, db, tableQ))

	require.NoError(t, m.UpTo(ctx, tqmSampleDocCounter623Ver))
	assert.Equal(t, 1, count(ctx, t, db, tableQ))
}
