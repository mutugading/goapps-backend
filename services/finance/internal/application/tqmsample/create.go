package tqmsample

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/costauditlog"
	tqm "github.com/mutugading/goapps-backend/services/finance/internal/domain/tqmsample"
)

// CreateCommand creates a DRAFT. Type follows the detail that is set.
type CreateCommand struct {
	CustomerCode    string
	CustomerName    string
	ParentID        int64
	SourceRequestID int64
	Color           *tqm.ColorDetail
	Advice          *tqm.AdviceDetail
	Actor           tqm.Actor
}

// CreateHandler creates requests.
type CreateHandler struct {
	repo  tqm.Repository
	v     *Validator
	audit AuditEmitter
}

// NewCreateHandler creates a CreateHandler; audit may be nil.
func NewCreateHandler(repo tqm.Repository, v *Validator, audit AuditEmitter) *CreateHandler {
	return &CreateHandler{repo: repo, v: v, audit: audit}
}

// Handle validates and inserts the DRAFT with a CREATE history row.
func (h *CreateHandler) Handle(ctx context.Context, cmd CreateCommand) (*tqm.Request, error) {
	if !tqm.CanDuplicate(cmd.Actor) { // same right as create: REQUESTER or OFFICER
		return nil, tqm.ErrForbidden
	}
	now := time.Now()
	r := &tqm.Request{Type: tqm.TypeColor, Status: tqm.StatusDraft, CustomerCode: cmd.CustomerCode,
		CustomerName: cmd.CustomerName, ParentID: cmd.ParentID, SourceRequestID: cmd.SourceRequestID,
		RequesterUserID: cmd.Actor.UserID, RequesterName: cmd.Actor.Name, CreatedAt: now, CreatedBy: cmd.Actor.Name,
		Color: cmd.Color, Advice: cmd.Advice}
	if cmd.Advice != nil {
		r.Type = tqm.TypeSample
	}
	if err := h.validate(ctx, r); err != nil {
		return nil, err
	}
	if err := insertWithHistory(ctx, h.repo, r, tqm.ActionCreate, cmd.Actor, ""); err != nil {
		return nil, err
	}
	emitAudit(ctx, h.audit, r.ID, costauditlog.OpInsert, cmd.Actor, nil, r)
	return r, nil
}

// CreateFromColorHandler creates a SAMPLE DRAFT from an OK lab variant of a COLOR request (K1, F2.6).
// It is the only writer of source_variant_id; the normal create/update path rejects it.
type CreateFromColorHandler struct {
	repo  tqm.Repository
	v     *Validator
	audit AuditEmitter
}

// NewCreateFromColorHandler creates a CreateFromColorHandler; audit may be nil.
func NewCreateFromColorHandler(repo tqm.Repository, v *Validator, audit AuditEmitter) *CreateFromColorHandler {
	return &CreateFromColorHandler{repo: repo, v: v, audit: audit}
}

// Handle copies customer and product/shade into a new SAMPLE DRAFT. Two calls make two drafts.
// A missing variant is ErrLabNotFound; every other reject is ErrInvalidInput.
func (h *CreateFromColorHandler) Handle(ctx context.Context, colorRequestID, variantID int64, actor tqm.Actor) (*tqm.Request, error) {
	if !tqm.CanDuplicate(actor) {
		return nil, tqm.ErrForbidden
	}
	variant, ownerID, err := h.repo.VariantByID(ctx, variantID)
	if err != nil {
		return nil, err
	}
	if ownerID != colorRequestID {
		return nil, invalid("variant %d belongs to request %d, not %d", variantID, ownerID, colorRequestID)
	}
	if variant.Result != tqm.ResultOK {
		return nil, invalid("variant %d result is %q, must be OK", variantID, variant.Result)
	}
	src, err := h.source(ctx, colorRequestID, variantID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	r := &tqm.Request{Type: tqm.TypeSample, Status: tqm.StatusDraft, CustomerCode: src.CustomerCode, CustomerName: src.CustomerName,
		SourceRequestID: colorRequestID, SourceVariantID: variantID, RequesterUserID: actor.UserID, RequesterName: actor.Name,
		CreatedAt: now, CreatedBy: actor.Name,
		Advice: &tqm.AdviceDetail{Items: []tqm.AdviceItem{{ProductName: src.Color.Product,
			ShadeCode: variant.ShadeCode, ShadeName: variant.ShadeName}}}}
	// Links is skipped on purpose: it rejects source_variant_id, and the source was checked above.
	if err := h.v.Customer(ctx, r); err != nil {
		return nil, err
	}
	if err := h.v.Detail(ctx, r); err != nil {
		return nil, err
	}
	if err := insertWithHistory(ctx, h.repo, r, tqm.ActionCreate, actor, "from color request "+strconv.FormatInt(colorRequestID, 10)); err != nil {
		return nil, err
	}
	emitAudit(ctx, h.audit, r.ID, costauditlog.OpInsert, actor, nil, r)
	return r, nil
}

// source loads the COLOR request and rejects a non-COLOR, cancelled request or a cancelled trial of the variant.
func (h *CreateFromColorHandler) source(ctx context.Context, colorRequestID, variantID int64) (*tqm.Request, error) {
	src, err := h.repo.GetByID(ctx, colorRequestID)
	if err != nil {
		return nil, err
	}
	if src.Type != tqm.TypeColor || src.Color == nil {
		return nil, invalid("request %d is %s, must be COLOR", src.ID, src.Type)
	}
	if src.Status == tqm.StatusCancelled {
		return nil, invalid("request %d is CANCELLED", src.ID)
	}
	trials, err := h.repo.TrialsByRequest(ctx, colorRequestID)
	if err != nil {
		return nil, err
	}
	for _, t := range trials {
		for i := range t.Variants {
			if t.Variants[i].ID == variantID && t.Status == tqm.TrialCancelled {
				return nil, invalid("variant %d is from a cancelled trial", variantID)
			}
		}
	}
	return src, nil
}

func (h *CreateHandler) validate(ctx context.Context, r *tqm.Request) error {
	if err := h.v.Customer(ctx, r); err != nil {
		return err
	}
	if err := h.v.Links(ctx, r); err != nil {
		return err
	}
	return h.v.Detail(ctx, r)
}

func insertWithHistory(ctx context.Context, repo tqm.Repository, r *tqm.Request, a tqm.Action, actor tqm.Actor, note string) error {
	return repo.InTx(ctx, func(tx tqm.TxRepository) error {
		if err := tx.Save(ctx, r); err != nil {
			return err
		}
		return tx.AddHistory(ctx, tqm.HistoryEntry{RequestID: r.ID, Action: a, ToStatus: r.Status, Revision: r.Revision,
			ActorUserID: actor.UserID, ActorName: actor.Name, Note: note})
	})
}

func jsonOrEmpty(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
