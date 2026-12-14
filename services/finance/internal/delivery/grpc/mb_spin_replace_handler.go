package grpc

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	commonv1 "github.com/mutugading/goapps-backend/gen/common/v1"
	financev1 "github.com/mutugading/goapps-backend/gen/finance/v1"
	appmbspin "github.com/mutugading/goapps-backend/services/finance/internal/application/mbspin"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbspin"
	"github.com/mutugading/goapps-backend/services/finance/pkg/safeconv"
)

// WithReplacer enables PreviewReplaceMBSpin / ReplaceMBSpin. sync may be nil (no after-commit recalc).
func (h *MBSpinHandler) WithReplacer(repo mbspin.Replacer, sync appmbspin.LookupSyncTrigger) *MBSpinHandler {
	h.replaceHandler = appmbspin.NewReplaceHandler(repo, sync)
	h.previewReplaceHandler = appmbspin.NewPreviewReplaceHandler(repo)
	return h
}

// parseReplaceIDs validates both ids; the returned base is non-nil on failure.
func parseReplaceIDs(oldStr, newStr string) (oldID, newID uuid.UUID, base *commonv1.BaseResponse) {
	var err error
	if oldID, err = uuid.Parse(oldStr); err != nil {
		return oldID, newID, invalidIDResponse("mbs_id")
	}
	if newID, err = uuid.Parse(newStr); err != nil {
		return oldID, newID, invalidIDResponse("new_mbs_id")
	}
	return oldID, newID, nil
}

// PreviewReplaceMBSpin is the read-only dry run of ReplaceMBSpin.
func (h *MBSpinHandler) PreviewReplaceMBSpin(ctx context.Context, req *financev1.PreviewReplaceMBSpinRequest) (*financev1.PreviewReplaceMBSpinResponse, error) {
	if baseResp := h.validation.ValidateRequest(req); baseResp != nil {
		return &financev1.PreviewReplaceMBSpinResponse{Base: baseResp}, nil
	}
	if h.previewReplaceHandler == nil {
		return nil, status.Error(codes.Unimplemented, "PreviewReplaceMBSpin is not enabled on this server build")
	}
	oldID, newID, bad := parseReplaceIDs(req.GetMbsId(), req.GetNewMbsId())
	if bad != nil {
		return &financev1.PreviewReplaceMBSpinResponse{Base: bad}, nil
	}
	p, err := h.previewReplaceHandler.Handle(ctx, oldID, newID)
	if err != nil {
		return &financev1.PreviewReplaceMBSpinResponse{Base: mbSpinErrorToBaseResponse(err)}, nil //nolint:nilerr // BaseResponse pattern: error returned in response body
	}
	return &financev1.PreviewReplaceMBSpinResponse{Base: successResponse("Replace preview"), Data: replacePreviewToProto(p)}, nil
}

// ReplaceMBSpin supersedes spin mbs_id by the existing live spin new_mbs_id.
func (h *MBSpinHandler) ReplaceMBSpin(ctx context.Context, req *financev1.ReplaceMBSpinRequest) (*financev1.ReplaceMBSpinResponse, error) {
	if baseResp := h.validation.ValidateRequest(req); baseResp != nil {
		RecordMBSpinOperation("replace", false)
		return &financev1.ReplaceMBSpinResponse{Base: baseResp}, nil
	}
	if h.replaceHandler == nil {
		RecordMBSpinOperation("replace", false)
		return nil, status.Error(codes.Unimplemented, "ReplaceMBSpin is not enabled on this server build")
	}
	oldID, newID, bad := parseReplaceIDs(req.GetMbsId(), req.GetNewMbsId())
	if bad != nil {
		RecordMBSpinOperation("replace", false)
		return &financev1.ReplaceMBSpinResponse{Base: bad}, nil
	}
	out, err := h.replaceHandler.Handle(ctx, appmbspin.ReplaceCommand{OldSpinID: oldID, NewSpinID: newID, ActorUserID: getUserFromContext(ctx)})
	if err != nil {
		RecordMBSpinOperation("replace", false)
		return &financev1.ReplaceMBSpinResponse{Base: mbSpinErrorToBaseResponse(err)}, nil //nolint:nilerr // BaseResponse pattern: error returned in response body
	}
	RecordMBSpinOperation("replace", true)
	res := &financev1.MBReplaceResult{
		BatchId:               out.BatchID.String(),
		RepointedRows:         safeconv.IntToInt32(out.RepointedRows),
		AffectedProductIds:    out.AffectedProductIDs,
		DeactivatedProductIds: out.DeactivatedProductIDs,
		Warnings:              out.Warnings,
	}
	for _, id := range out.DeactivatedHeadIDs {
		res.DeactivatedHeadIds = append(res.DeactivatedHeadIds, id.String())
	}
	return &financev1.ReplaceMBSpinResponse{Base: successResponse("MB spin replaced"), Data: res}, nil
}

func replaceSpinInfoToProto(s mbspin.ReplaceSpinInfo) *financev1.MBReplaceSpinInfo {
	return &financev1.MBReplaceSpinInfo{
		SpinId: s.SpinID.String(), SpinCode: s.SpinCode, ShadeCode: s.ShadeCode,
		HeadId: s.HeadID.String(), HeadCode: s.HeadCode,
	}
}

func replacePreviewToProto(p *mbspin.ReplacePreview) *financev1.MBReplacePreview {
	out := &financev1.MBReplacePreview{
		OldSpin: replaceSpinInfoToProto(p.OldSpin), NewSpin: replaceSpinInfoToProto(p.NewSpin),
		TotalParamRows:        safeconv.IntToInt32(p.TotalParamRows),
		WillDeactivateHead:    p.WillDeactivateHead,
		WillDeactivateProduct: p.WillDeactivateProduct,
		Warnings:              p.Warnings,
	}
	for _, a := range p.AffectedProducts {
		out.AffectedProducts = append(out.AffectedProducts, &financev1.MBReplaceAffectedProduct{
			ProductSysId: a.ProductSysID, ProductCode: a.ProductCode, ProductName: a.ProductName,
			ParamRows: safeconv.IntToInt32(a.ParamRows), Locked: a.Locked,
		})
	}
	return out
}
