package grpc

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"

	commonv1 "github.com/mutugading/goapps-backend/gen/common/v1"
	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	appkypdoc "github.com/mutugading/goapps-backend/services/finance/internal/application/kypdocument"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/kyp"
)

// KypHandler implements financev1.KypServiceServer. K004 covers list/get/create and
// get/save of a DRAFT revision; release, create-revision, duplicate and delete-draft
// (K005) stay Unimplemented through the embedded server.
type KypHandler struct {
	financev1.UnimplementedKypServiceServer
	svc      *appkypdoc.Service
	validate *ValidationHelper
}

// NewKypHandler constructs a KypHandler.
func NewKypHandler(svc *appkypdoc.Service) (*KypHandler, error) {
	v, err := NewValidationHelper()
	if err != nil {
		return nil, err
	}
	return &KypHandler{svc: svc, validate: v}, nil
}

// kypDocErrToBase maps KYP document domain errors to BaseResponse codes.
func kypDocErrToBase(err error) *commonv1.BaseResponse {
	switch {
	case errors.Is(err, kyp.ErrKypNotFound), errors.Is(err, kyp.ErrRevisionNotFound):
		return NotFoundResponse(err.Error())
	case errors.Is(err, kyp.ErrKypNameExists), errors.Is(err, kyp.ErrRevisionNotDraft):
		return ConflictResponse(err.Error())
	case errors.Is(err, kyp.ErrInvalidKypName), errors.Is(err, kyp.ErrInvalidContent), errors.Is(err, kyp.ErrDuplicateRefKey),
		errors.Is(err, kyp.ErrDuplicateLabel), errors.Is(err, kyp.ErrDuplicateInput), errors.Is(err, kyp.ErrUnknownReference),
		errors.Is(err, kyp.ErrCycle), errors.Is(err, kyp.ErrNotOneFinalStep), errors.Is(err, kyp.ErrInvalidEnds),
		errors.Is(err, kyp.ErrUnknownMasterCode), errors.Is(err, kyp.ErrEmptyActor), errors.Is(err, kyp.ErrInvalidCode),
		errors.Is(err, kyp.ErrEmptyCode), errors.Is(err, kyp.ErrInvalidSortOrder):
		return BadRequestResponse(err.Error())
	default:
		// The cause stays in the server log; the client only sees a generic message.
		log.Error().Err(err).Msg("kyp document: internal error")
		return InternalErrorResponse("internal error")
	}
}

// ListKyps lists KYPs (PRD F2.5).
func (h *KypHandler) ListKyps(ctx context.Context, req *financev1.ListKypsRequest) (*financev1.ListKypsResponse, error) {
	if b := h.validate.ValidateRequest(req); b != nil {
		return &financev1.ListKypsResponse{Base: b}, nil
	}
	r, err := h.svc.List(ctx, kyp.DocumentFilter{
		Search: req.GetSearch(), ClassificationCode: req.GetClassificationCode(), Status: kypStatusFromProto(req.GetStatus()),
		Customer: req.GetCustomer(), Page: int(req.GetPage()), PageSize: int(req.GetPageSize()),
		SortBy: req.GetSortBy(), SortOrder: req.GetSortOrder(),
	})
	if err != nil {
		return &financev1.ListKypsResponse{Base: kypDocErrToBase(err)}, nil
	}
	data := make([]*financev1.Kyp, len(r.Items))
	for i, d := range r.Items {
		data[i] = kypDocumentProto(d)
	}
	return &financev1.ListKypsResponse{Base: successResponse("KYPs retrieved successfully"), Data: data,
		Pagination: paginationResponse(req.GetPage(), req.GetPageSize(), r.Total)}, nil
}

// GetKyp returns one KYP with its revision history.
func (h *KypHandler) GetKyp(ctx context.Context, req *financev1.GetKypRequest) (*financev1.GetKypResponse, error) {
	if b := h.validate.ValidateRequest(req); b != nil {
		return &financev1.GetKypResponse{Base: b}, nil
	}
	d, revs, err := h.svc.Get(ctx, req.GetKypId())
	if err != nil {
		return &financev1.GetKypResponse{Base: kypDocErrToBase(err)}, nil
	}
	out := make([]*financev1.KypRevisionSummary, len(revs))
	for i, s := range revs {
		out[i] = &financev1.KypRevisionSummary{RevisionId: s.ID, RevNo: s.RevNo, Status: kypStatusProto(s.Status),
			ReleasedAt: kypTime(s.ReleasedAt), ReleasedBy: s.ReleasedBy, Notes: s.Notes, Audit: kypAuditProto(s.Audit)}
	}
	return &financev1.GetKypResponse{Base: successResponse("KYP retrieved successfully"), Data: kypDocumentProto(d), Revisions: out}, nil
}

// CreateKyp creates a KYP with an empty DRAFT revision 0.
func (h *KypHandler) CreateKyp(ctx context.Context, req *financev1.CreateKypRequest) (*financev1.CreateKypResponse, error) {
	if b := h.validate.ValidateRequest(req); b != nil {
		return &financev1.CreateKypResponse{Base: b}, nil
	}
	d, rev, err := h.svc.Create(ctx, req.GetName(), kypHeaderFromProto(req.GetHeader()), getUserFromContext(ctx))
	if err != nil {
		return &financev1.CreateKypResponse{Base: kypDocErrToBase(err)}, nil
	}
	return &financev1.CreateKypResponse{Base: successResponse("KYP created successfully"), Data: kypDocumentProto(d),
		Revision: kypRevisionProto(rev)}, nil
}

// GetRevision returns the full content of one revision.
func (h *KypHandler) GetRevision(ctx context.Context, req *financev1.GetRevisionRequest) (*financev1.GetRevisionResponse, error) {
	if b := h.validate.ValidateRequest(req); b != nil {
		return &financev1.GetRevisionResponse{Base: b}, nil
	}
	rev, err := h.svc.GetRevision(ctx, req.GetKypId(), req.GetRevNo())
	if err != nil {
		return &financev1.GetRevisionResponse{Base: kypDocErrToBase(err)}, nil
	}
	return &financev1.GetRevisionResponse{Base: successResponse("Revision retrieved successfully"), Data: kypRevisionProto(rev)}, nil
}

// SaveRevision replaces the whole content of a DRAFT revision (KD-03).
func (h *KypHandler) SaveRevision(ctx context.Context, req *financev1.SaveRevisionRequest) (*financev1.SaveRevisionResponse, error) {
	if b := h.validate.ValidateRequest(req); b != nil {
		return &financev1.SaveRevisionResponse{Base: b}, nil
	}
	rev, err := h.svc.SaveRevision(ctx, req.GetKypId(), req.GetRevNo(), kypContentFromProto(req), getUserFromContext(ctx))
	if err != nil {
		return &financev1.SaveRevisionResponse{Base: kypDocErrToBase(err)}, nil
	}
	return &financev1.SaveRevisionResponse{Base: successResponse("Revision saved successfully"), Data: kypRevisionProto(rev)}, nil
}

func kypTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(time.RFC3339)
}
