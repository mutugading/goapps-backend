package mbspin

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbhead"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbspin"
)

type fakeReplacer struct {
	out *mbhead.SupersedeOutcome
	err error
}

func (f fakeReplacer) ReplaceSpin(context.Context, uuid.UUID, uuid.UUID, string) (*mbhead.SupersedeOutcome, error) {
	return f.out, f.err
}

func (f fakeReplacer) PreviewReplaceSpin(context.Context, uuid.UUID, uuid.UUID) (*mbspin.ReplacePreview, error) {
	return &mbspin.ReplacePreview{TotalParamRows: 3}, f.err
}

type fakeSync struct {
	wg    sync.WaitGroup
	mu    sync.Mutex
	spins []uuid.UUID
}

func (f *fakeSync) TriggerSpinSync(_ context.Context, id uuid.UUID, _ string) error {
	defer f.wg.Done()
	f.mu.Lock()
	f.spins = append(f.spins, id)
	f.mu.Unlock()
	return nil
}

func TestReplaceHandler(t *testing.T) {
	oldID, newID := uuid.New(), uuid.New()
	cmd := ReplaceCommand{OldSpinID: oldID, NewSpinID: newID, ActorUserID: "u"}

	s := &fakeSync{}
	s.wg.Add(1)
	out, err := NewReplaceHandler(fakeReplacer{out: &mbhead.SupersedeOutcome{AffectedProductIDs: []int64{1}}}, s).Handle(context.Background(), cmd)
	require.NoError(t, err)
	require.NotNil(t, out)
	s.wg.Wait()
	require.Equal(t, []uuid.UUID{newID}, s.spins, "post-commit sync targets the new spin")

	// nil sync is safe; error propagates and triggers no sync.
	_, err = NewReplaceHandler(fakeReplacer{out: &mbhead.SupersedeOutcome{AffectedProductIDs: []int64{1}}}, nil).Handle(context.Background(), cmd)
	require.NoError(t, err)
	s2 := &fakeSync{}
	_, err = NewReplaceHandler(fakeReplacer{err: mbspin.ErrReplaceSameHead}, s2).Handle(context.Background(), cmd)
	require.True(t, errors.Is(err, mbspin.ErrReplaceSameHead))
	require.Empty(t, s2.spins)

	p, err := NewPreviewReplaceHandler(fakeReplacer{}).Handle(context.Background(), oldID, newID)
	require.NoError(t, err)
	require.Equal(t, 3, p.TotalParamRows)
}
