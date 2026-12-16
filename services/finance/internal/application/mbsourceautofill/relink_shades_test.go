package mbsourceautofill_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mutugading/goapps-backend/services/finance/internal/application/mbsourceautofill"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/costproductparameter"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbsource"
)

type fakeShadeStore struct {
	targets   []mbsourceautofill.Target
	gotShades []string
	result    map[int64]error // nil entry = changed; errUnchanged = unchanged
	tags      []string
}

var errUnchanged = errors.New("unchanged")

func (f *fakeShadeStore) ListTargetsByShades(_ context.Context, shades []string) ([]mbsourceautofill.Target, error) {
	f.gotShades = shades
	return f.targets, nil
}
func (f *fakeShadeStore) HeadSpinShades(context.Context, uuid.UUID) ([]string, error) {
	return nil, nil
}
func (f *fakeShadeStore) ApplyForceTagged(_ context.Context, _ mbsourceautofill.ParamSet, p mbsourceautofill.Plan, tag, _ string) (bool, error) {
	f.tags = append(f.tags, tag)
	err := f.result[p.ProductSysID]
	if errors.Is(err, errUnchanged) {
		return false, nil
	}
	return err == nil, err
}

type spySync struct{ ids []uuid.UUID }

func (s *spySync) TriggerSpinSync(_ context.Context, id uuid.UUID, _ string) error {
	s.ids = append(s.ids, id)
	return nil
}

func TestRelinkShades_CountsAndSync(t *testing.T) {
	spin := uuid.New()
	ts := []mbsourceautofill.Target{{ProductSysID: 1, Shade: "a"}, {ProductSysID: 2, Shade: "a"},
		{ProductSysID: 3, Shade: "a"}, {ProductSysID: 4, Shade: "a"}, {ProductSysID: 5, Shade: "a"}}
	res := mbsource.Resolution{SPCode: "X", Source: mbsource.SourceMBSpinFg, SpinID: &spin}
	r := &targetResolver{byProduct: map[int64]mbsource.Resolution{1: res, 2: res, 3: res, 4: res}} // 5 = NONE
	st := &fakeShadeStore{targets: ts, result: map[int64]error{
		2: errUnchanged, 3: costproductparameter.ErrProductLocked, 4: assert.AnError,
	}}
	sync := &spySync{}
	ls := mbsourceautofill.NewLinkService(nil, r, nil, nil, mbsourceautofill.New(&fakeStore{}, fakeResolver{}, okParams{})).
		WithShadeRelink(st, sync)

	out, err := ls.RelinkShades(context.Background(), []string{" a ", "A", ""}, "u")
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, st.gotShades)
	assert.Equal(t, mbsourceautofill.RelinkOutcome{Considered: 5, Relinked: 1, Unchanged: 1, None: 1, Skipped: 1, Failed: 1}, out)
	assert.Equal(t, []uuid.UUID{spin}, sync.ids)
	for _, tag := range st.tags {
		assert.Equal(t, mbsource.FilledByAutoRelink, tag)
	}
}

func TestRelinkShades_NotConfiguredAndEmpty(t *testing.T) {
	ls := mbsourceautofill.NewLinkService(nil, &targetResolver{}, nil, nil, nil)
	_, err := ls.RelinkShades(context.Background(), []string{"A"}, "u")
	require.ErrorIs(t, err, mbsourceautofill.ErrLinkNotConfigured)

	ls = ls.WithShadeRelink(&fakeShadeStore{}, nil)
	_, err = ls.RelinkShades(context.Background(), []string{"A"}, "u")
	require.ErrorIs(t, err, mbsourceautofill.ErrLinkNotConfigured) // svc nil

	var nilSvc *mbsourceautofill.LinkService
	nilSvc.RelinkShadesAsync(context.Background(), []string{"A"}, "u") // nil-safe
}
