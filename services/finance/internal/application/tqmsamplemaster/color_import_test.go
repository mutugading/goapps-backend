// Color import integration test (Q010, Review Focus 5). LOCAL PostgreSQL only.
// Skipped unless INTEGRATION_TEST=true.
package tqmsamplemaster_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apptqm "github.com/mutugading/goapps-backend/services/finance/internal/application/tqmsamplemaster"
	tqm "github.com/mutugading/goapps-backend/services/finance/internal/domain/tqmsamplemaster"
	"github.com/mutugading/goapps-backend/services/finance/internal/infrastructure/postgres"
	"github.com/mutugading/goapps-backend/services/finance/internal/testutil/pgcontainer"
	"github.com/mutugading/goapps-backend/services/shared/excel"
)

func TestTqmSampleColorImport_Bulk(t *testing.T) {
	if os.Getenv("INTEGRATION_TEST") != "true" {
		t.Skip("Skipping integration test. Set INTEGRATION_TEST=true to run.")
	}
	ctx := context.Background()
	srv := pgcontainer.Start(ctx, t)
	raw := srv.CreateDatabase(t, "tqm_color_import", "")
	mig, err := pgcontainer.NewMigrator(ctx, raw, "../../../migrations/postgres")
	require.NoError(t, err)
	require.NoError(t, mig.UpTo(ctx, 614))
	db := postgres.NewDBFromSQL(raw)
	baseRepo := postgres.NewTqmSampleBaseColorRepository(db)
	colorRepo := postgres.NewTqmSampleColorRepository(db)
	svc := apptqm.NewColorService(colorRepo, baseRepo)

	const bases, total = 10, 4346
	for i := 1; i <= bases; i++ {
		require.NoError(t, baseRepo.Create(ctx, &tqm.BaseColor{Code: fmt.Sprintf("B%d", i), Name: "base", IsActive: true}))
	}
	require.NoError(t, baseRepo.Create(ctx, &tqm.BaseColor{Code: "OFF", Name: "inactive", IsActive: false}))

	rows := make([]excel.ExportRow, 0, total+3)
	for i := 0; i < total; i++ {
		rows = append(rows, excel.ExportRow{fmt.Sprintf("B%d", i%bases+1), "", fmt.Sprintf("color %d", i), "Yes"})
	}
	rows = append(rows,
		excel.ExportRow{"B1", "B1001", "dup of first generated", "Yes"}, // existing code: duplicate
		excel.ExportRow{"B1", "B1001", "dup again", "Yes"},              // existing code: duplicate
		excel.ExportRow{"OFF", "", "on inactive base", "Yes"},
	)
	file, err := excel.Export("Colors", []excel.Column{{Header: "Base"}, {Header: "Code"}, {Header: "Name"}, {Header: "Active"}}, rows)
	require.NoError(t, err)
	count := func() (n int) {
		require.NoError(t, raw.QueryRow(`SELECT count(*) FROM tqm_sample_color`).Scan(&n))
		return n
	}

	// duplicate_action=error: any row error rolls the whole file back.
	start := time.Now()
	res, err := svc.Import(ctx, apptqm.ImportCommand{FileContent: file, FileName: "c.xlsx", DuplicateAction: apptqm.DupError, Actor: "t"})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 30*time.Second)
	assert.Equal(t, 0, count(), "nothing persisted when duplicate_action=error and a row failed")
	assert.EqualValues(t, 3, res.FailedCount)
	assert.Zero(t, res.SuccessCount)

	// duplicate_action=skip: the 4,346 valid rows load, the 3 bad rows are reported.
	start = time.Now()
	res, err = svc.Import(ctx, apptqm.ImportCommand{FileContent: file, FileName: "c.xlsx", DuplicateAction: apptqm.DupSkip, Actor: "t"})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 30*time.Second, "import must fit the 30s request timeout")
	assert.EqualValues(t, total, res.SuccessCount)
	assert.EqualValues(t, 2, res.SkippedCount, "the two duplicate-code rows are skipped")
	assert.EqualValues(t, 1, res.FailedCount, "the inactive-base row is a row error")
	assert.Equal(t, total, count())
	var seq int
	require.NoError(t, raw.QueryRow(`SELECT last_seq FROM tqm_sample_base_color WHERE code='B1'`).Scan(&seq))
	assert.Equal(t, total/bases+1, seq)
}
