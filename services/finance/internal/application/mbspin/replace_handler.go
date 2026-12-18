package mbspin

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbhead"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbspin"
)

const replaceSyncTimeout = 2 * time.Minute

// ReplaceCommand replaces live spin OldSpinID by existing live spin NewSpinID.
type ReplaceCommand struct {
	OldSpinID   uuid.UUID
	NewSpinID   uuid.UUID
	ActorUserID string
}

// ReplaceHandler handles ReplaceMBSpin.
type ReplaceHandler struct {
	repo       mbspin.Replacer
	lookupSync LookupSyncTrigger
}

// NewReplaceHandler creates a ReplaceHandler. sync may be nil (no after-commit recalc).
func NewReplaceHandler(repo mbspin.Replacer, sync LookupSyncTrigger) *ReplaceHandler {
	return &ReplaceHandler{repo: repo, lookupSync: sync}
}

// Handle runs the replace, then (detached, best-effort) queues a lookup sync of the new spin.
func (h *ReplaceHandler) Handle(ctx context.Context, cmd ReplaceCommand) (*mbhead.SupersedeOutcome, error) {
	out, err := h.repo.ReplaceSpin(ctx, cmd.OldSpinID, cmd.NewSpinID, cmd.ActorUserID)
	if err != nil {
		return nil, err
	}
	if h.lookupSync != nil && len(out.AffectedProductIDs) > 0 {
		trigger := h.lookupSync
		bg := context.WithoutCancel(ctx)
		go func() {
			bgCtx, cancel := context.WithTimeout(bg, replaceSyncTimeout)
			defer cancel()
			if err := trigger.TriggerSpinSync(bgCtx, cmd.NewSpinID, cmd.ActorUserID); err != nil {
				log.Warn().Err(err).Str("mbs_id", cmd.NewSpinID.String()).Msg("MB replace: lookup sync for new spin not queued")
			}
		}()
	}
	return out, nil
}

// PreviewReplaceHandler handles PreviewReplaceMBSpin (read-only).
type PreviewReplaceHandler struct{ repo mbspin.Replacer }

// NewPreviewReplaceHandler creates a PreviewReplaceHandler.
func NewPreviewReplaceHandler(repo mbspin.Replacer) *PreviewReplaceHandler {
	return &PreviewReplaceHandler{repo: repo}
}

// Handle returns the dry run.
func (h *PreviewReplaceHandler) Handle(ctx context.Context, oldID, newID uuid.UUID) (*mbspin.ReplacePreview, error) {
	return h.repo.PreviewReplaceSpin(ctx, oldID, newID)
}
