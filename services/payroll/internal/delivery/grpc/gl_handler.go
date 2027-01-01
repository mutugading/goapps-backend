package grpc

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// GL read RPCs (D-97, T124–T127). Every RPC is mapped to payroll.report.data.view (interceptor) and additionally needs
// payroll.gl.export.execute in the handler; the ones carrying nominals also need payroll.salary.amount.view. There is
// no masked variant: a missing permission is PERMISSION_DENIED.

const keyCompanyID = "company_id"

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"PreviewGLJournal", "ListGLSetups", "ListGLGroupMaps", "ListFxRates", "ListGLExports"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// GLReader reads the GL journal and setup (report.Service).
type GLReader interface {
	PreviewGL(ctx context.Context, q report.Query) (report.GLPreview, error)
	ListGLSetups(ctx context.Context, f report.GLSetupFilter) ([]report.GLSetup, string, error)
	ListGLGroupMaps(ctx context.Context, f report.GLGroupMapFilter) ([]report.GLGroupMap, string, error)
	ListFxRates(ctx context.Context, f report.FxRateFilter) ([]report.FxRate, string, error)
	ListGLExports(ctx context.Context, f report.GLExportFilter) ([]report.GLExport, string, error)
}

// WithGL wires the GL read RPCs (T125–T127); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithGL(r GLReader) *RunHandler {
	h.gl = r
	return h
}

// requireGL checks payroll.gl.export.execute and, with amounts, payroll.salary.amount.view (D-97 (2)).
func requireGL(ctx context.Context, amounts bool) error {
	if amounts && !canSeeAmounts(ctx) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permSalaryAmount, nil)
	}
	if !HasPermission(ctx, permGLExport) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permGLExport, nil)
	}
	return nil
}

// validatePreviewGL repeats the proto rules (ValidationInterceptor) so the handler is safe on its own.
func validatePreviewGL(r *payrollv1.PreviewGLJournalRequest) error {
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
	case r.GetYymm() < 190001 || r.GetYymm() > 999912 || r.GetYymm()%100 < 1 || r.GetYymm()%100 > 12:
		return apperr.New(apperr.CodeValidation, "yymm tidak valid (YYYYMM)", map[string]string{keyField: "yymm"})
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return apperr.New(apperr.CodeValidation, "division wajib diisi (maks 30)", map[string]string{keyField: keyDivision})
	}
	return nil
}

// PreviewGLJournal returns the GAJI journal of an APPROVED/CLOSED period as JSON (D-97 (3)(4)): rows and totals, or the
// problems with their NIK when the journal cannot be built (still OK). Nothing is stored except the audit row; the
// problems are never logged. Order: permissions → validation → scope → service.
func (h *RunHandler) PreviewGLJournal(ctx context.Context, r *payrollv1.PreviewGLJournalRequest) (*payrollv1.PreviewGLJournalResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, true); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validatePreviewGL(r); err != nil {
		return nil, fail(ctx, err)
	}
	company := i16(r.GetCompanyId())
	if err := run.InScope(ctx, company, r.GetDivision()); err != nil {
		return nil, fail(ctx, err)
	}
	q := report.Query{CompanyID: company, YYMM: int(r.GetYymm()), Division: r.GetDivision(), IP: caller(ctx).IP}
	p, err := h.gl.PreviewGL(ctx, q)
	if err != nil {
		return nil, fail(ctx, reportErr(err))
	}
	return previewResponse(p), nil
}

func previewResponse(p report.GLPreview) *payrollv1.PreviewGLJournalResponse {
	resp := &payrollv1.PreviewGLJournalResponse{Base: ok("OK")}
	for _, pr := range p.Problems {
		resp.Problems = append(resp.Problems, &payrollv1.GLProblem{Code: pr.Code, Nik: pr.NIK, Detail: pr.Detail})
	}
	if len(p.Problems) > 0 {
		resp.Base = ok("jurnal GL tidak valid")
		return resp
	}
	j := p.Journal
	resp.Rows = make([]*payrollv1.GLJournalRow, 0, len(j.Rows))
	for _, r := range j.Rows {
		resp.Rows = append(resp.Rows, &payrollv1.GLJournalRow{Dept: r.Dept, Status: r.Group, Group: r.Group, CostGroup: r.MGTMB(),
			Main: r.Main, Sub: r.Sub, Drcr: r.DrCr, Desc: r.Desc, Fc: r.FC.StringFixed(2), Lc: r.LC.StringFixed(2)})
	}
	for _, a := range j.AccountTotals() {
		resp.AccountTotals = append(resp.AccountTotals, &payrollv1.GLAccountTotal{Main: a.Main, Sub: a.Sub, Drcr: a.DrCr,
			Fc: a.FC.StringFixed(2), Rows: int32(a.Rows)}) //nolint:gosec // bounded by journal rows
	}
	resp.Debit, resp.Credit = j.Debit.StringFixed(2), j.Credit.StringFixed(2)
	resp.LcDebit, resp.LcCredit = j.LCDebit.StringFixed(2), j.LCCredit.StringFixed(2)
	resp.NetPay = j.NetPay.StringFixed(2)
	resp.NikCount = int32(j.NIKCount) //nolint:gosec // bounded by employees
	resp.Rate = j.Rate.String()
	return resp
}

// validateGLList repeats the proto rules shared by the GL list requests (company required, limit 0..200).
func validateGLList(company, limit int32) error {
	switch {
	case company <= 0 || company > 32767:
		return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
	case limit < 0 || limit > 200:
		return apperr.New(apperr.CodeValidation, "limit harus 0..200", map[string]string{keyField: "limit"})
	}
	return nil
}

func inSet(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// validateListGLSetups repeats the proto enum/length rules.
func validateListGLSetups(r *payrollv1.ListGLSetupsRequest) error {
	if err := validateGLList(r.GetCompanyId(), r.GetLimit()); err != nil {
		return err
	}
	bad := func(field string) error {
		return apperr.New(apperr.CodeValidation, field+" tidak valid", map[string]string{keyField: field})
	}
	switch {
	case len(r.GetDivision()) > 30:
		return bad(keyDivision)
	case !inSet(r.GetJournalType(), "", "GAJI", "THR", "BONUS"):
		return bad("journal_type")
	case len(r.GetGlGroup()) > 50:
		return bad("gl_group")
	case !inSet(r.GetLineKind(), "", "COMPONENT", "EMPLOYEE_BALANCE", "LOAN_PRINCIPAL", "LOAN_INTEREST", "PAYABLE"):
		return bad("line_kind")
	case r.GetYymm() < 0 || r.GetYymm() > 999912:
		return bad("yymm")
	case len(r.GetCursor()) > 100:
		return bad("cursor")
	}
	return nil
}

// ListGLSetups lists the GL setup rows of a company (D-97 (5)): permissions → validation → service (which checks the
// company/division scope: outside it = DIVISION_FORBIDDEN, gRPC PERMISSION_DENIED). Setup carries no nominals.
func (h *RunHandler) ListGLSetups(ctx context.Context, r *payrollv1.ListGLSetupsRequest) (*payrollv1.ListGLSetupsResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, false); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateListGLSetups(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.gl.ListGLSetups(ctx, report.GLSetupFilter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		JournalType: r.GetJournalType(), GLGroup: r.GetGlGroup(), LineKind: r.GetLineKind(), YYMM: int(r.GetYymm()),
		Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListGLSetupsResponse{Base: ok("OK"), NextCursor: next}
	for _, g := range out {
		resp.Data = append(resp.Data, glSetupPB(g))
	}
	return resp, nil
}

// glSetupPB maps a setup row (without pgs_legacy_row) to its message.
func glSetupPB(g report.GLSetup) *payrollv1.GLSetup {
	return &payrollv1.GLSetup{Id: g.ID, CompanyId: int32(g.CompanyID), Division: g.Division, JournalType: g.JournalType,
		GlGroup: g.GLGroup, CostGroup: g.CostGroup, ComponentSysid: g.ComponentSysid, LineKind: g.LineKind, AccountMain: g.AccountMain,
		AccountSub: g.AccountSub, SubFromEmployee: g.SubFromEmployee, Drcr: g.DrCr, Description: g.Description,
		ValidFrom: int32(g.ValidFrom), ValidTo: int32(g.ValidTo)} //nolint:gosec // YYYYMM
}

// ListGLGroupMaps lists the level→GL group mapping of a company (D-97 (5)); same order of checks as ListGLSetups.
func (h *RunHandler) ListGLGroupMaps(ctx context.Context, r *payrollv1.ListGLGroupMapsRequest) (*payrollv1.ListGLGroupMapsResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, false); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateGLList(r.GetCompanyId(), r.GetLimit()); err != nil {
		return nil, fail(ctx, err)
	}
	if len(r.GetDivision()) > 30 || len(r.GetCursor()) > 100 {
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "division/cursor terlalu panjang", map[string]string{keyField: keyDivision}))
	}
	out, next, err := h.gl.ListGLGroupMaps(ctx, report.GLGroupMapFilter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListGLGroupMapsResponse{Base: ok("OK"), NextCursor: next}
	for _, g := range out {
		resp.Data = append(resp.Data, &payrollv1.GLGroupMap{CompanyId: int32(g.CompanyID), Division: g.Division, Level: g.Level,
			GlGroup: g.GLGroup, DeptCode: g.DeptCode})
	}
	return resp, nil
}

// validateListFxRates checks the cursor length; ccy, rate_type, dates and limit are validated by the service (the same
// rules as the proto), so the handler is safe on its own.
func validateListFxRates(r *payrollv1.ListFxRatesRequest) error {
	if len(r.GetCursor()) > 100 {
		return apperr.New(apperr.CodeValidation, "cursor tidak valid", map[string]string{keyField: "cursor"})
	}
	return nil
}

// ListFxRates lists the global FX rates (D-97 (5)): permissions → validation → service (which validates the filter
// values). FX rates carry no company and no per-employee amount, so no salary.amount.view.
func (h *RunHandler) ListFxRates(ctx context.Context, r *payrollv1.ListFxRatesRequest) (*payrollv1.ListFxRatesResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, false); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateListFxRates(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.gl.ListFxRates(ctx, report.FxRateFilter{FromCCY: r.GetFromCcy(), ToCCY: r.GetToCcy(), RateType: r.GetRateType(),
		DateFrom: r.GetDateFrom(), DateTo: r.GetDateTo(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListFxRatesResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, &payrollv1.FxRate{RateDate: x.RateDate, FromCcy: x.FromCCY, ToCcy: x.ToCCY, RateType: x.RateType,
			Rate: x.Rate, Source: x.Source})
	}
	return resp, nil
}

// validateListGLExports repeats the proto rules.
func validateListGLExports(r *payrollv1.ListGLExportsRequest) error {
	bad := func(field string) error {
		return apperr.New(apperr.CodeValidation, field+" tidak valid", map[string]string{keyField: field})
	}
	switch {
	case r.GetCompanyId() < 0 || r.GetCompanyId() > 32767:
		return bad(keyCompanyID)
	case len(r.GetDivision()) > 30:
		return bad(keyDivision)
	case r.GetYymm() < 0 || r.GetYymm() > 999912:
		return bad("yymm")
	case !inSet(r.GetStatus(), "", "PREVIEW", "FINAL", "VOID"):
		return bad("status")
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return bad("limit")
	case len(r.GetCursor()) > 100:
		return bad("cursor")
	}
	return nil
}

// ListGLExports lists the GL export history (D-97 (2)(5)): it carries nominals, so salary.amount.view and
// payroll.gl.export.execute are both required (no masked variant). Company 0 = every company in scope; a company or
// division outside the scope is refused by the service.
func (h *RunHandler) ListGLExports(ctx context.Context, r *payrollv1.ListGLExportsRequest) (*payrollv1.ListGLExportsResponse, error) {
	if h.gl == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl read is not configured", nil))
	}
	if err := requireGL(ctx, true); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validateListGLExports(r); err != nil {
		return nil, fail(ctx, err)
	}
	out, next, err := h.gl.ListGLExports(ctx, report.GLExportFilter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		YYMM: int(r.GetYymm()), Status: r.GetStatus(), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListGLExportsResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		resp.Data = append(resp.Data, &payrollv1.GLExport{Id: x.ID, RunId: x.RunID, CompanyId: int32(x.CompanyID), Yymm: int32(x.YYMM), //nolint:gosec // YYYYMM
			Division: x.Division, JournalType: x.JournalType, Status: x.Status, RowCount: int32(x.RowCount), //nolint:gosec // bounded by journal rows
			TotalDebit: x.TotalDebit, TotalCredit: x.TotalCredit, FileSha256: x.FileSHA256, GeneratedBy: x.GeneratedBy, GeneratedAt: x.GeneratedAt})
	}
	return resp, nil
}

// GL write RPCs (D-98 (1)(2), T132/T133): CreateGLSetup, UpdateGLSetup, CloseGLSetup, PutGLGroupMap, DeleteGLGroupMap and
// UpsertFxRate (D-100: group-map rows are addressed by dept_code too; the FX rate is global, so only the permission and an
// identity apply), plus Approve/RejectGLSetupChange (T256). Mapped to payroll.gl.setup.update
// (interceptor) and checked again in the handler; no nominals, so no salary.amount.view. Order: permission →
// validation → scope (Create; Update/Close find the row through RLS: outside the scope = NOT_FOUND) → service.
// Since T256 (D-133 (3)) the three setup RPCs only propose a PENDING change; another user approves it (4-eyes, the actor
// is the authenticated caller in the session, never a request field). ListGLSetupChanges follows the GL read RPCs.

const permGLSetup = "payroll.gl.setup.update" // D-98 (2): seeded by IAM 000102

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"CreateGLSetup", "UpdateGLSetup", "CloseGLSetup", "PutGLGroupMap", "DeleteGLGroupMap", "UpsertFxRate",
		"ApproveGLSetupChange", "RejectGLSetupChange"} {
		rpcPermissions[svc+m] = permGLSetup
	}
	rpcPermissions[svc+"ListGLSetupChanges"] = permReportView
}

// GLWriter writes the GL setup (report.Service).
type GLWriter interface {
	CreateGLSetup(ctx context.Context, in report.GLSetupInput, ip string) (report.GLSetupProposal, error)
	UpdateGLSetup(ctx context.Context, u report.GLSetupUpdate, ip string) (report.GLSetupProposal, error)
	CloseGLSetup(ctx context.Context, c report.GLSetupClose, ip string) (report.GLSetupProposal, error)
	ListGLSetupChanges(ctx context.Context, company int16, division, status string) ([]glsetup.Change, error)
	ApproveGLSetupChange(ctx context.Context, id int64, note string) (glsetup.Change, error)
	RejectGLSetupChange(ctx context.Context, id int64, note string) (glsetup.Change, error)
	PutGLGroupMap(ctx context.Context, in report.GLGroupMapInput, ip string) (report.GLGroupMap, error)
	DeleteGLGroupMap(ctx context.Context, k report.GLGroupMapKey, ip string) (report.GLGroupMap, error)
	UpsertFxRate(ctx context.Context, in report.FxRate, ip string) (report.FxRate, error)
}

// WithGLWriter wires the GL write RPCs (T132, T133); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithGLWriter(w GLWriter) *RunHandler {
	h.glw = w
	return h
}

// requireGLSetup checks the handler side of the write permission and that the writer is wired.
func (h *RunHandler) requireGLSetup(ctx context.Context) error {
	if h.glw == nil {
		return apperr.New(apperr.CodeInternal, "gl write is not configured", nil)
	}
	if !HasPermission(ctx, permGLSetup) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+permGLSetup, nil)
	}
	return nil
}

// CreateGLSetup proposes a new setup row (D-98 (3), T256): overlap of the open range on the same key = CONFLICT.
func (h *RunHandler) CreateGLSetup(ctx context.Context, r *payrollv1.CreateGLSetupRequest) (*payrollv1.CreateGLSetupResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	in := report.GLSetupInput{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(), JournalType: r.GetJournalType(),
		GLGroup: r.GetGlGroup(), CostGroup: r.GetCostGroup(), ComponentSysid: r.GetComponentSysid(), LineKind: r.GetLineKind(),
		AccountMain: r.GetAccountMain(), AccountSub: r.GetAccountSub(), SubFromEmployee: r.GetSubFromEmployee(), DrCr: r.GetDrcr(),
		Description: r.GetDescription(), ValidFrom: int(r.GetValidFrom()), ValidTo: int(r.GetValidTo()), Reason: r.GetReason()}
	if r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767 {
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID}))
	}
	if err := in.Validate(); err != nil {
		return nil, fail(ctx, err)
	}
	if err := run.InScope(ctx, in.CompanyID, in.Division); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	p, err := h.glw.CreateGLSetup(ctx, in, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.CreateGLSetupResponse{Base: ok(glProposedMsg), Change: glChangePB(p.Change)}, nil
}

const glProposedMsg = "pengajuan setup GL dicatat, menunggu persetujuan user lain"

// UpdateGLSetup proposes new account fields of a setup row; refused (CONFLICT) when a FINAL journal would change.
func (h *RunHandler) UpdateGLSetup(ctx context.Context, r *payrollv1.UpdateGLSetupRequest) (*payrollv1.UpdateGLSetupResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	u := report.GLSetupUpdate{ID: r.GetId(), AccountMain: r.GetAccountMain(), AccountSub: r.GetAccountSub(),
		SubFromEmployee: r.GetSubFromEmployee(), DrCr: r.GetDrcr(), Description: r.GetDescription(),
		Effective: int(r.GetEffectiveYymm()), Reason: r.GetReason()}
	if err := u.Validate(); err != nil {
		return nil, fail(ctx, err)
	}
	p, err := h.glw.UpdateGLSetup(ctx, u, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.UpdateGLSetupResponse{Base: ok(glProposedMsg), Data: glSetupPB(p.Row), Change: glChangePB(p.Change)}, nil
}

// CloseGLSetup proposes to end a row at valid_to; there is no physical delete. The same valid_to again is a no-op.
func (h *RunHandler) CloseGLSetup(ctx context.Context, r *payrollv1.CloseGLSetupRequest) (*payrollv1.CloseGLSetupResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	c := report.GLSetupClose{ID: r.GetId(), ValidTo: int(r.GetValidTo()), Reason: r.GetReason()}
	if err := c.Validate(); err != nil {
		return nil, fail(ctx, err)
	}
	p, err := h.glw.CloseGLSetup(ctx, c, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	msg := glProposedMsg
	if p.Change == nil {
		msg = "valid_to sudah sama, tidak ada pengajuan"
	}
	return &payrollv1.CloseGLSetupResponse{Base: ok(msg), Data: glSetupPB(p.Row), Change: glChangePB(p.Change)}, nil
}

// ListGLSetupChanges lists the changes of one company/division (GL read permissions, scope checked by the service).
func (h *RunHandler) ListGLSetupChanges(ctx context.Context, r *payrollv1.ListGLSetupChangesRequest) (*payrollv1.ListGLSetupChangesResponse, error) {
	if h.glw == nil {
		return nil, fail(ctx, apperr.New(apperr.CodeInternal, "gl write is not configured", nil))
	}
	if err := requireGL(ctx, false); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID}))
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "division wajib diisi", map[string]string{keyField: "division"}))
	}
	out, err := h.glw.ListGLSetupChanges(ctx, i16(r.GetCompanyId()), r.GetDivision(), r.GetStatus())
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	resp := &payrollv1.ListGLSetupChangesResponse{Base: ok("OK")}
	for i := range out {
		resp.Data = append(resp.Data, glChangePB(&out[i]))
	}
	return resp, nil
}

// ApproveGLSetupChange applies a PENDING change; approving one's own change = PERMISSION_DENIED (4-eyes).
func (h *RunHandler) ApproveGLSetupChange(ctx context.Context, r *payrollv1.ApproveGLSetupChangeRequest) (*payrollv1.ApproveGLSetupChangeResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	if err := glDecideValid(r.GetId(), r.GetNote(), false); err != nil {
		return nil, fail(ctx, err)
	}
	c, err := h.glw.ApproveGLSetupChange(ctx, r.GetId(), r.GetNote())
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.ApproveGLSetupChangeResponse{Base: ok("pengajuan setup GL disetujui dan diterapkan"), Data: glChangePB(&c)}, nil
}

// RejectGLSetupChange closes a PENDING change without applying it (note required; the requester may withdraw).
func (h *RunHandler) RejectGLSetupChange(ctx context.Context, r *payrollv1.RejectGLSetupChangeRequest) (*payrollv1.RejectGLSetupChangeResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, fail(ctx, err)
	}
	if err := glDecideValid(r.GetId(), r.GetNote(), true); err != nil {
		return nil, fail(ctx, err)
	}
	c, err := h.glw.RejectGLSetupChange(ctx, r.GetId(), r.GetNote())
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.RejectGLSetupChangeResponse{Base: ok("pengajuan setup GL ditolak"), Data: glChangePB(&c)}, nil
}

func glDecideValid(id int64, note string, noteRequired bool) error {
	switch {
	case id <= 0:
		return apperr.New(apperr.CodeValidation, "id wajib diisi", map[string]string{keyField: "id"})
	case utf8.RuneCountInString(note) > 500:
		return apperr.New(apperr.CodeValidation, "catatan maks 500 karakter", map[string]string{keyField: "note"})
	case noteRequired && strings.TrimSpace(note) == "":
		return apperr.New(apperr.CodeValidation, "catatan penolakan wajib", map[string]string{keyField: "note"})
	}
	return nil
}

func glChangePB(c *glsetup.Change) *payrollv1.GLSetupChange {
	if c == nil {
		return nil
	}
	p := c.Proposal
	return &payrollv1.GLSetupChange{Id: c.ID, CompanyId: int32(p.CompanyID), Division: p.Key.Division, Action: p.Action,
		JournalType: p.Key.Journal, GlGroup: p.Key.Group, CostGroup: p.Key.CostGroup, ComponentCode: p.Key.ComponentCode,
		LineKind: p.Key.Kind, AccountMain: p.Account.Main, AccountSub: p.Account.Sub, SubFromEmployee: p.Account.SubFromEmployee,
		Drcr: p.Account.DrCr, Description: p.Account.Description, EffectiveYymm: int32(p.Effective), //nolint:gosec // yymm
		Reason: p.Reason, Status: c.Status, RequestedBy: c.RequestedBy, DecidedBy: c.DecidedBy, DecisionNote: c.Note}
}

// glWriteFail maps a missing identity/actor (no authenticated caller) to UNAUTHENTICATED, then fails as usual.
func glWriteFail(ctx context.Context, err error) error {
	if errors.Is(err, report.ErrNoActor) || errors.Is(err, scope.ErrNoIdentity) {
		return fail(ctx, apperr.New(apperr.CodeUnauthenticated, err.Error(), nil))
	}
	return fail(ctx, err)
}

func glMapPB(g report.GLGroupMap) *payrollv1.GLGroupMap {
	return &payrollv1.GLGroupMap{CompanyId: int32(g.CompanyID), Division: g.Division, Level: g.Level, GlGroup: g.GLGroup, DeptCode: g.DeptCode}
}

func fxPB(r report.FxRate) *payrollv1.FxRate {
	return &payrollv1.FxRate{RateDate: r.RateDate, FromCcy: r.FromCCY, ToCcy: r.ToCCY, RateType: r.RateType, Rate: r.Rate, Source: r.Source}
}

// PutGLGroupMap upserts the group-map row of (company, division, level, dept_code); empty dept_code = all departments.
func (h *RunHandler) PutGLGroupMap(ctx context.Context, r *payrollv1.PutGLGroupMapRequest) (*payrollv1.PutGLGroupMapResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	in := report.GLGroupMapInput{GLGroupMapKey: report.GLGroupMapKey{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		Level: r.GetLevel(), DeptCode: r.GetDeptCode()}, GLGroup: r.GetGlGroup()}
	if r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767 {
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID}))
	}
	if err := in.Validate(); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	if err := run.InScope(ctx, in.CompanyID, in.Division); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	g, err := h.glw.PutGLGroupMap(ctx, in, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.PutGLGroupMapResponse{Base: ok("group map disimpan"), Data: glMapPB(g)}, nil
}

// DeleteGLGroupMap deletes exactly the row of (company, division, level, dept_code) (D-100); other departments stay.
func (h *RunHandler) DeleteGLGroupMap(ctx context.Context, r *payrollv1.DeleteGLGroupMapRequest) (*payrollv1.DeleteGLGroupMapResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	k := report.GLGroupMapKey{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(), Level: r.GetLevel(), DeptCode: r.GetDeptCode()}
	if r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767 {
		return nil, fail(ctx, apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID}))
	}
	if err := k.Validate(); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	if err := run.InScope(ctx, k.CompanyID, k.Division); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	g, err := h.glw.DeleteGLGroupMap(ctx, k, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.DeleteGLGroupMapResponse{Base: ok("group map dihapus"), Data: glMapPB(g)}, nil
}

// UpsertFxRate inserts or replaces one global FX rate (D-98 (5)); the rate stays a string end to end.
func (h *RunHandler) UpsertFxRate(ctx context.Context, r *payrollv1.UpsertFxRateRequest) (*payrollv1.UpsertFxRateResponse, error) {
	if err := h.requireGLSetup(ctx); err != nil {
		return nil, glWriteFail(ctx, err)
	}
	in := report.FxRate{RateDate: r.GetRateDate(), FromCCY: r.GetFromCcy(), ToCCY: r.GetToCcy(), RateType: r.GetRateType(),
		Rate: r.GetRate(), Source: r.GetSource()}
	out, err := h.glw.UpsertFxRate(ctx, in, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.UpsertFxRateResponse{Base: ok("kurs disimpan"), Data: fxPB(out)}, nil
}
