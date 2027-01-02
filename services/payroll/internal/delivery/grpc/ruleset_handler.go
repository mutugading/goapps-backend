package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/ruleset"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Rule set read RPCs (D-103, T148). Both are mapped to payroll.report.data.view (D-103 (2)); no nominal salary data, only
// rule constants, so no salary.amount.view. Scope and RLS decide which rows are visible; a rule set that does not exist
// is NOT_FOUND.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"ListRuleSets", "GetRuleSet"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// RuleSetReader reads rule sets (ruleset.Service).
type RuleSetReader interface {
	ListRuleSets(ctx context.Context, companyID int16) ([]ruleset.RuleSet, error)
	GetRuleSet(ctx context.Context, id int, companyID int16, division string) (ruleset.Detail, error)
}

// WithRuleSets wires the rule set read RPCs (T148); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithRuleSets(r RuleSetReader) *RunHandler {
	h.rules = r
	return h
}

func (h *RunHandler) rulesReady() error {
	if h.rules == nil {
		return apperr.New(apperr.CodeInternal, "rule set read is not configured", nil)
	}
	return nil
}

func companyBad() error {
	return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
}

// ListRuleSets lists every rule set, newest id first: validation → service (scope).
func (h *RunHandler) ListRuleSets(ctx context.Context, r *payrollv1.ListRuleSetsRequest) (*payrollv1.ListRuleSetsResponse, error) {
	if err := h.rulesReady(); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767 {
		return nil, fail(ctx, companyBad())
	}
	out, err := h.rules.ListRuleSets(ctx, i16(r.GetCompanyId()))
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListRuleSetsResponse{Base: ok("OK")}
	for _, rs := range out {
		resp.Data = append(resp.Data, ruleSetPB(rs))
	}
	return resp, nil
}

// GetRuleSet returns one rule set with its constants and components for a company (optionally one division).
func (h *RunHandler) GetRuleSet(ctx context.Context, r *payrollv1.GetRuleSetRequest) (*payrollv1.GetRuleSetResponse, error) {
	if err := h.rulesReady(); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetId() <= 0:
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "id tidak valid", map[string]string{keyField: "id"}))
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, companyBad())
	case len(r.GetDivision()) > 30:
		return nil, fail(ctx, distBad(keyDivision))
	}
	d, err := h.rules.GetRuleSet(ctx, int(r.GetId()), i16(r.GetCompanyId()), r.GetDivision())
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.GetRuleSetResponse{Base: ok("OK"), Data: ruleSetPB(d.RuleSet)}
	for _, c := range d.Constants {
		resp.Constants = append(resp.Constants, &payrollv1.RuleConstant{Key: c.Key, Value: c.Value, Division: c.Division, Effective: c.Effective})
	}
	for _, c := range d.Components {
		resp.Components = append(resp.Components, &payrollv1.RuleComponent{Type: c.Type, Id: int32(c.ID), Name: c.Name, Division: c.Division, //nolint:gosec // component id is small
			Formula: c.Formula, ParamsJson: c.ParamsJSON, RemarkTpl: c.RemarkTpl, Effective: c.Effective})
	}
	return resp, nil
}

func ruleSetPB(r ruleset.RuleSet) *payrollv1.RuleSet {
	return &payrollv1.RuleSet{Id: int32(r.ID), Name: r.Name, EffectiveFrom: int32(r.EffectiveFrom), LegacyCompat: r.LegacyCompat, //nolint:gosec // rule set id and YYYYMM are small
		Status: r.Status, ApprovedBy: r.ApprovedBy, ApprovedAt: r.ApprovedAt}
}
