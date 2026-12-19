package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/subsidy"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// PPh subsidy read RPCs (D-104 (2)(4), T156). Both are mapped to payroll.report.data.view. Nominals (limit_amount,
// subsidy_value, override amount) are "***" without payroll.salary.amount.view (empty = not set stays empty). Expressions
// are plain text. Scope and RLS decide which rows are visible.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"ListSubsidyRules", "ListSubsidyOverrides"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// SubsidyReader reads subsidy rules and overrides (subsidy.Service).
type SubsidyReader interface {
	ListRules(ctx context.Context, f subsidy.RuleFilter) ([]subsidy.Rule, error)
	ListOverrides(ctx context.Context, f subsidy.OverrideFilter) ([]subsidy.Override, string, error)
}

// WithSubsidy wires the subsidy read RPCs (T156); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithSubsidy(s SubsidyReader) *RunHandler {
	h.subsidy = s
	return h
}

func (h *RunHandler) subsidyReady() error {
	if h.subsidy == nil {
		return apperr.New(apperr.CodeInternal, "subsidy read is not configured", nil)
	}
	return nil
}

// maskNominal masks a non-empty nominal; empty (not set) stays empty.
func maskNominal(see bool, v string) string {
	if v == "" {
		return ""
	}
	return mask(see, v)
}

// ListSubsidyRules lists the rules of a company by priority: validation → service (scope).
func (h *RunHandler) ListSubsidyRules(ctx context.Context, r *payrollv1.ListSubsidyRulesRequest) (*payrollv1.ListSubsidyRulesResponse, error) {
	if err := h.subsidyReady(); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767 {
		return nil, fail(ctx, companyBad())
	}
	if r.GetYymm() < 0 || r.GetYymm() > 999912 {
		return nil, fail(ctx, distBad("yymm"))
	}
	out, err := h.subsidy.ListRules(ctx, subsidy.RuleFilter{CompanyID: i16(r.GetCompanyId()), Status: r.GetStatus(),
		AppliesTo: r.GetAppliesTo(), YYMM: int(r.GetYymm())})
	if err != nil {
		return nil, fail(ctx, err)
	}
	see := canSeeAmounts(ctx)
	resp := &payrollv1.ListSubsidyRulesResponse{Base: ok("OK")}
	for _, x := range out {
		resp.Data = append(resp.Data, subsidyRulePB(x, see))
	}
	return resp, nil
}

func subsidyRulePB(x subsidy.Rule, see bool) *payrollv1.SubsidyRule {
	return &payrollv1.SubsidyRule{Id: x.ID, CompanyId: int32(x.CompanyID), Name: x.Name, ValidFrom: x.ValidFrom, ValidTo: x.ValidTo,
		Priority: x.Priority, Divisions: x.Divisions, Depts: x.Depts, Levels: x.Levels, EmploymentStatus: x.EmploymentStatus,
		ConditionExpr: x.ConditionExpr, BasisKind: x.BasisKind, BasisPeriodYymm: x.BasisPeriodYYMM, BasisFallback: x.BasisFallback,
		BasisTag: x.BasisTag, LimitAmount: maskNominal(see, x.LimitAmount), SubsidyKind: x.SubsidyKind,
		SubsidyValue: maskNominal(see, x.SubsidyValue), SubsidyExpr: x.SubsidyExpr, TargetComponentSysid: x.TargetComponentID,
		TargetComponentName: x.TargetComponentName, Status: x.Status, ChangeReason: x.ChangeReason, CreatedBy: x.CreatedBy,
		ApprovedBy: x.ApprovedBy, ApprovedAt: x.ApprovedAt, AppliesTo: x.AppliesTo}
}

// ListSubsidyOverrides lists the overrides of a period and company (ascending division, NIK, keyset cursor).
func (h *RunHandler) ListSubsidyOverrides(ctx context.Context, r *payrollv1.ListSubsidyOverridesRequest) (*payrollv1.ListSubsidyOverridesResponse, error) {
	if err := h.subsidyReady(); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateListSubsidyOverrides(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.subsidy.ListOverrides(ctx, subsidy.OverrideFilter{CompanyID: i16(r.GetCompanyId()), YYMM: int(r.GetYymm()),
		Division: r.GetDivision(), NIK: r.GetNik(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	see := canSeeAmounts(ctx)
	resp := &payrollv1.ListSubsidyOverridesResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, &payrollv1.SubsidyOverride{Yymm: x.YYMM, CompanyId: int32(x.CompanyID), Division: x.Division,
			Nik: x.NIK, RuleId: x.RuleID, RuleName: x.RuleName, Action: x.Action, Amount: maskNominal(see, x.Amount), Reason: x.Reason,
			CreatedBy: x.CreatedBy, ApprovedBy: x.ApprovedBy})
	}
	return resp, nil
}

// validateListSubsidyOverrides repeats the proto rules.
func validateListSubsidyOverrides(r *payrollv1.ListSubsidyOverridesRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return companyBad()
	case r.GetYymm() < 190001 || r.GetYymm() > 999912:
		return distBad("yymm")
	case len(r.GetDivision()) > 30:
		return distBad(keyDivision)
	case len(r.GetNik()) > 15:
		return distBad("nik")
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return distBad("limit")
	case len(r.GetCursor()) > 100:
		return distBad("cursor")
	}
	return nil
}
