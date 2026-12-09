package costproductmaster_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	app "github.com/mutugading/goapps-backend/services/finance/internal/application/costproductmaster"
	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductmaster"
)

type fakeRmUsageReader struct {
	got   domain.RmUsageFilter
	items []domain.RmUsage
	total int64
	err   error
}

func (f *fakeRmUsageReader) ListRmUsages(_ context.Context, fl domain.RmUsageFilter) ([]domain.RmUsage, int64, error) {
	f.got = fl
	return f.items, f.total, f.err
}

func TestListRmUsagesHandler(t *testing.T) {
	ctx := context.Background()

	t.Run("passthrough", func(t *testing.T) {
		r := &fakeRmUsageReader{items: []domain.RmUsage{{ParentProductSysID: 7}}, total: 9}
		res, err := app.NewListRmUsagesHandler(r).Handle(ctx, app.ListRmUsagesQuery{ProductSysID: 1, Search: "x", IncludeInactive: true, Page: 2, PageSize: 5})
		require.NoError(t, err)
		assert.Equal(t, int64(9), res.Total)
		assert.Len(t, res.Items, 1)
		assert.Equal(t, domain.RmUsageFilter{ProductSysID: 1, Search: "x", IncludeInactive: true, Page: 2, PageSize: 5}, r.got)
	})

	for name, c := range map[string]struct{ inPage, inSize, wantPage, wantSize int }{
		"defaults":  {0, 0, 1, 20},
		"negative":  {-3, -1, 1, 20},
		"max clamp": {1, 5000, 1, 200},
	} {
		t.Run(name, func(t *testing.T) {
			r := &fakeRmUsageReader{}
			_, err := app.NewListRmUsagesHandler(r).Handle(ctx, app.ListRmUsagesQuery{Page: c.inPage, PageSize: c.inSize})
			require.NoError(t, err)
			assert.Equal(t, c.wantPage, r.got.Page)
			assert.Equal(t, c.wantSize, r.got.PageSize)
		})
	}

	t.Run("error wrapped", func(t *testing.T) {
		boom := errors.New("boom")
		_, err := app.NewListRmUsagesHandler(&fakeRmUsageReader{err: boom}).Handle(ctx, app.ListRmUsagesQuery{})
		require.ErrorIs(t, err, boom)
	})
}
