package tqmsample

import (
	"context"
	"strconv"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/costauditlog"
	tqm "github.com/mutugading/goapps-backend/services/finance/internal/domain/tqmsample"
)

// DuplicateHandler copies a request into a new DRAFT (F2.5). Not a transition:
// any source status is fine, the actor needs REQUESTER or OFFICER.
type DuplicateHandler struct {
	repo  tqm.Repository
	audit AuditEmitter
}

// NewDuplicateHandler creates a DuplicateHandler; audit may be nil.
func NewDuplicateHandler(repo tqm.Repository, audit AuditEmitter) *DuplicateHandler {
	return &DuplicateHandler{repo: repo, audit: audit}
}

// Handle creates the copy with a DUPLICATE history row noting the source id.
func (h *DuplicateHandler) Handle(ctx context.Context, id int64, actor tqm.Actor) (*tqm.Request, error) {
	if !tqm.CanDuplicate(actor) {
		return nil, tqm.ErrForbidden
	}
	src, err := h.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// ponytail: the copy keeps the source's master snapshot as-is; it is re-validated on the next Update.
	d := src.Duplicate(actor, timeNow())
	if err := insertWithHistory(ctx, h.repo, d, tqm.ActionDuplicate, actor, "duplicated from request "+strconv.FormatInt(id, 10)); err != nil {
		return nil, err
	}
	emitAudit(ctx, h.audit, d.ID, costauditlog.OpInsert, actor, nil, d)
	return d, nil
}
