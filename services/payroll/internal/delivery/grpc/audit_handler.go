package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/auditlog"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Audit log read RPC (D-104 (2)(3), T155). Mapped to payroll.audit.log.view (IAM seed 000102). Scope and RLS decide which
// rows are visible; reading the log writes no audit row. before/after can carry NIK and names (as masked by the allowlist
// when written): nothing of them is logged here.

const permAuditLogView = "payroll.audit.log.view"

func init() {
	rpcPermissions["/payroll.v1.PayrollService/ListAuditLogs"] = permAuditLogView
}

// AuditLogReader reads the audit log (auditlog.Service).
type AuditLogReader interface {
	List(ctx context.Context, f auditlog.Filter) ([]auditlog.Entry, string, error)
}

// WithAuditLog wires the audit log read RPC (T155); without it ListAuditLogs answers INTERNAL "not configured".
func (h *RunHandler) WithAuditLog(a AuditLogReader) *RunHandler {
	h.auditlog = a
	return h
}

// ListAuditLogs lists audit rows of a company (newest id first, keyset cursor): validation → service (scope).
func (h *RunHandler) ListAuditLogs(ctx context.Context, r *payrollv1.ListAuditLogsRequest) (*payrollv1.ListAuditLogsResponse, error) {
	if h.auditlog == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "audit log read is not configured", nil))
	}
	if !HasPermission(ctx, permAuditLogView) && !IsSuperAdmin(ctx) {
		return nil, fail(ctx, apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permAuditLogView, nil))
	}
	if err := validateListAuditLogs(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.auditlog.List(ctx, auditlog.Filter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		Entity: r.GetEntity(), EntityKey: r.GetEntityKey(), Action: r.GetAction(), Actor: r.GetActor(),
		From: r.GetFrom(), To: r.GetTo(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListAuditLogsResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, &payrollv1.AuditLog{Id: x.ID, At: x.At, Actor: x.Actor, Action: x.Action, Entity: x.Entity,
			EntityKey: x.EntityKey, Division: x.Division, BeforeJson: x.Before, AfterJson: x.After, Ip: x.IP})
	}
	return resp, nil
}

// validateListAuditLogs repeats the proto rules.
func validateListAuditLogs(r *payrollv1.ListAuditLogsRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return companyBad()
	case len(r.GetDivision()) > 30:
		return distBad(keyDivision)
	case len(r.GetEntity()) > 40:
		return distBad("entity")
	case len(r.GetEntityKey()) > 200:
		return distBad("entity_key")
	case len(r.GetAction()) > 40:
		return distBad("action")
	case len(r.GetActor()) > 64:
		return distBad("actor")
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return distBad("limit")
	case len(r.GetCursor()) > 100:
		return distBad("cursor")
	}
	return nil
}
