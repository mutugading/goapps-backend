package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// GL export layout RPCs (D-116 (5), T209): GetGLExportLayout needs payroll.report.data.view, UpdateGLExportLayout needs
// payroll.gl.setup.update (both mapped for the interceptor and checked again here). The layout holds field keys and header
// texts only, no nominals. Order: permission → validation → service (SECURITY DEFINER function, one audit row).

func init() {
	const svc = "/payroll.v1.PayrollService/"
	rpcPermissions[svc+"GetGLExportLayout"] = permReportView
	rpcPermissions[svc+"UpdateGLExportLayout"] = permGLSetup
}

// GLLayoutService reads and edits the GL export layout (report.Service).
type GLLayoutService interface {
	GetGLExportLayout(ctx context.Context, journalType string) (report.GLLayout, error)
	UpdateGLExportLayout(ctx context.Context, journalType string, cols report.GLLayout, ip string) (report.GLLayout, error)
}

// WithGLLayout wires the GL export layout RPCs; without it they answer INTERNAL "not configured".
func (h *RunHandler) WithGLLayout(s GLLayoutService) *RunHandler {
	h.glLayout = s
	return h
}

func (h *RunHandler) requireGLLayout(ctx context.Context, perm string) error {
	if h.glLayout == nil {
		return apperr.New(apperr.CodeInternal, "gl export layout is not configured", nil)
	}
	if !HasPermission(ctx, perm) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+perm, nil)
	}
	return nil
}

func glLayoutPB(l report.GLLayout) []*payrollv1.GLExportLayoutColumn {
	out := make([]*payrollv1.GLExportLayoutColumn, len(l))
	for i, c := range l {
		out[i] = &payrollv1.GLExportLayoutColumn{Position: int32(i + 1), FieldKey: c.Key, Header: c.Header} //nolint:gosec // 1..13
	}
	return out
}

// GetGLExportLayout returns the 13 columns of the layout in position order.
func (h *RunHandler) GetGLExportLayout(ctx context.Context, r *payrollv1.GetGLExportLayoutRequest) (*payrollv1.GetGLExportLayoutResponse, error) {
	if err := h.requireGLLayout(ctx, permReportView); err != nil {
		return nil, fail(ctx, err)
	}
	l, err := h.glLayout.GetGLExportLayout(ctx, r.GetJournalType())
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.GetGLExportLayoutResponse{Base: ok("OK"), Data: glLayoutPB(l)}, nil
}

// UpdateGLExportLayout replaces the layout: exactly the 13 keys once each (else VALIDATION), header 1..60 characters.
func (h *RunHandler) UpdateGLExportLayout(ctx context.Context, r *payrollv1.UpdateGLExportLayoutRequest) (*payrollv1.UpdateGLExportLayoutResponse, error) {
	if err := h.requireGLLayout(ctx, permGLSetup); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	cols := make(report.GLLayout, len(r.GetColumns()))
	for i, c := range r.GetColumns() {
		cols[i] = report.GLLayoutCol{Key: c.GetFieldKey(), Header: c.GetHeader()}
	}
	if err := cols.ValidateEdit(r.GetJournalType()); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	l, err := h.glLayout.UpdateGLExportLayout(ctx, r.GetJournalType(), cols, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.UpdateGLExportLayoutResponse{Base: ok("layout ekspor GL disimpan"), Data: glLayoutPB(l)}, nil
}
