package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// GL setup changes (D-98 (1)(3) T132, D-133 (3) T256). payroll_app has no DML on pyr_gl_setup (T243): Create /
// Update / Close only propose a PENDING pyr_gl_setup_change through internal/application/glsetup (the logic of
// `payroll-admin gl-setup`), and another user approves or rejects it through fn_gl_setup_decide (4-eyes, actor =
// app.user_id of the session, never a request field). Approval opens a new version from the effective period (the
// active row is closed the month before), so earlier journals do not change; the effective period must lie after the
// last APPROVED/CLOSED period of the division (glsetup, fn). On top of that the D-98 (3) rules stay: Update/Close and the
// approval are refused (CONFLICT) when the months they change already have a FINAL export of the company/division/
// journal type, and Create refuses a range that overlaps another row of the same key. Proposals are audited by glsetup
// (GL_SETUP_PROPOSE, with the caller IP), decisions by the function (GL_SETUP_APPLY / GL_SETUP_REJECT).

const (
	glUniqueSetup = "uix_pgs_setup"
	glOpenEnd     = 999999 // stand-in for an open-ended valid_to in range comparisons
	glReasonMax   = 500

	pgForeignKeyViolation = "23503"
	pgCheckViolation      = "23514"
)

// GLSetupProposal is the answer of Create/Update/Close: the row as it is now (zero for Create) and the PENDING change
// (nil when Close asked for the current valid_to again, a no-op).
type GLSetupProposal struct {
	Row    GLSetup
	Change *glsetup.Change
}

// GLSetupInput is the content of a new pyr_gl_setup row (CreateGLSetup). CostGroup "" = all, ComponentSysid 0 = none,
// AccountSub "" = none, ValidTo 0 = open-ended.
type GLSetupInput struct {
	CompanyID       int16
	Division        string
	JournalType     string
	GLGroup         string
	CostGroup       string
	ComponentSysid  int64
	LineKind        string
	AccountMain     string
	AccountSub      string
	SubFromEmployee bool
	DrCr            string
	Description     string
	ValidFrom       int
	ValidTo         int // must be 0: a change opens an open-ended version (close it afterwards)
	Reason          string
}

// GLSetupUpdate carries the mutable fields of a setup row (all sent in full). Effective 0 = the row's valid_from.
type GLSetupUpdate struct {
	ID              int64
	AccountMain     string
	AccountSub      string
	SubFromEmployee bool
	DrCr            string
	Description     string
	Effective       int
	Reason          string
}

// GLSetupClose asks to end a row at ValidTo (inclusive).
type GLSetupClose struct {
	ID      int64
	ValidTo int
	Reason  string
}

func glValidYYMM(v int) bool { return v >= 200001 && v <= 209912 && v%100 >= 1 && v%100 <= 12 }

func glOneOf(v string, set ...string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

func glBadLen(field, v string, lo, hi int) error {
	if len(v) < lo || len(v) > hi {
		return glValidation(field, fmt.Sprintf("%s harus %d..%d karakter", field, lo, hi))
	}
	return nil
}

// validateGLAccount checks the fields shared by Create and Update.
func validateGLAccount(main, sub, drcr, desc string) error {
	if err := glBadLen("account_main", main, 1, 20); err != nil {
		return err
	}
	if err := glBadLen("account_sub", sub, 0, 20); err != nil {
		return err
	}
	if !glOneOf(drcr, "D", "C") {
		return glValidation("drcr", "drcr harus D atau C")
	}
	return glBadLen("description", desc, 0, 200)
}

// Validate repeats the proto rules and adds the ones the proto cannot express (yymm month, valid_to >= valid_from).
func (in GLSetupInput) Validate() error {
	switch {
	case in.CompanyID <= 0:
		return glValidation("company_id", "company_id wajib diisi")
	case !glOneOf(in.JournalType, "GAJI", "THR", "BONUS"):
		return glValidation("journal_type", "journal_type tidak valid")
	case !glOneOf(in.LineKind, glsetup.KindComponent, glsetup.KindPayable):
		return glValidation("line_kind", "line_kind harus COMPONENT atau PAYABLE (pyr_gl_setup_change)")
	case (in.LineKind == glsetup.KindComponent) != (in.ComponentSysid > 0):
		return glValidation("component_sysid", "component_sysid wajib untuk COMPONENT dan dilarang untuk PAYABLE")
	case in.ComponentSysid < 0:
		return glValidation("component_sysid", "component_sysid tidak valid")
	case !glValidYYMM(in.ValidFrom):
		return glValidation("valid_from", "valid_from harus yymm yang valid (mis. 202610)")
	case in.ValidTo != 0:
		return glValidation("valid_to", "valid_to harus 0: pengajuan membuka baris tanpa akhir, tutup lewat CloseGLSetup sesudah disetujui")
	}
	if err := glCheckReason(in.Reason); err != nil {
		return err
	}
	for _, c := range []struct {
		field, v string
		lo, hi   int
	}{{"division", in.Division, 1, 30}, {"gl_group", in.GLGroup, 1, 50}, {"cost_group", in.CostGroup, 0, 15}} {
		if err := glBadLen(c.field, c.v, c.lo, c.hi); err != nil {
			return err
		}
	}
	return validateGLAccount(in.AccountMain, in.AccountSub, in.DrCr, in.Description)
}

// Validate repeats the proto rules of UpdateGLSetupRequest.
func (u GLSetupUpdate) Validate() error {
	switch {
	case u.ID <= 0:
		return glValidation("id", "id wajib diisi")
	case u.Effective != 0 && !glValidYYMM(u.Effective):
		return glValidation("effective_yymm", "effective_yymm harus 0 atau yymm yang valid")
	}
	if err := glCheckReason(u.Reason); err != nil {
		return err
	}
	return validateGLAccount(u.AccountMain, u.AccountSub, u.DrCr, u.Description)
}

// Validate repeats the proto rules of CloseGLSetupRequest.
func (c GLSetupClose) Validate() error {
	switch {
	case c.ID <= 0:
		return glValidation("id", "id wajib diisi")
	case !glValidYYMM(c.ValidTo):
		return glValidation("valid_to", "valid_to harus yymm yang valid (mis. 202610)")
	}
	return glCheckReason(c.Reason)
}

func glCheckReason(r string) error {
	if strings.TrimSpace(r) == "" || utf8.RuneCountInString(r) > glReasonMax {
		return glValidation("reason", fmt.Sprintf("alasan wajib (maks %d karakter)", glReasonMax))
	}
	return nil
}

// glNextYYMM is the month after v.
func glNextYYMM(v int) int {
	if v%100 == 12 {
		return v + 100 - 11
	}
	return v + 1
}

const glSetupOneSQL = `SELECT ` + glSetupCols + ` FROM payroll.pyr_gl_setup WHERE pgs_id = $1`

func scanGLSetup(row interface{ Scan(...any) error }) (g GLSetup, err error) {
	err = row.Scan(&g.ID, &g.CompanyID, &g.Division, &g.JournalType, &g.GLGroup, &g.CostGroup, &g.ComponentSysid, &g.LineKind,
		&g.AccountMain, &g.AccountSub, &g.SubFromEmployee, &g.DrCr, &g.Description, &g.ValidFrom, &g.ValidTo)
	return g, err
}

// glSetupGet reads one row (RLS hides rows outside the caller's scope: NOT_FOUND, nothing leaks). No row lock:
// payroll_app cannot lock pyr_gl_setup; fn_gl_setup_decide checks again under its own lock.
func glSetupGet(ctx context.Context, tx *sql.Tx, id int64) (GLSetup, error) {
	g, err := scanGLSetup(tx.QueryRowContext(ctx, glSetupOneSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return g, apperr.New(apperr.CodeNotFound, "setup GL tidak ditemukan", map[string]string{"id": strconv.FormatInt(id, 10)})
	}
	if err != nil {
		return g, fmt.Errorf("read gl setup: %w", err)
	}
	return g, nil
}

// glRangeEnd turns an open-ended valid_to (0) into the comparison stand-in.
func glRangeEnd(to int) int {
	if to == 0 {
		return glOpenEnd
	}
	return to
}

// glCheckOverlap rejects a validity range that overlaps another row of the same key (same company, division, journal
// type, gl_group, cost group, component and line kind), apart from row exceptID.
func glCheckOverlap(ctx context.Context, tx *sql.Tx, g GLSetup, exceptID int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM payroll.pyr_gl_setup
WHERE pgs_company_id = $1 AND pgs_division = $2 AND pgs_journal_type = $3 AND pgs_gl_group = $4
  AND COALESCE(pgs_cost_group,'*') = $5 AND COALESCE(pgs_component_sysid,0) = $6 AND pgs_line_kind = $7
  AND pgs_id <> $8 AND pgs_valid_from <= $10::int AND COALESCE(pgs_valid_to, $11::int) >= $9::int`,
		g.CompanyID, g.Division, g.JournalType, g.GLGroup, glCostKey(g.CostGroup), g.ComponentSysid, g.LineKind, exceptID,
		g.ValidFrom, glRangeEnd(g.ValidTo), glOpenEnd).Scan(&n); err != nil {
		return fmt.Errorf("check gl setup overlap: %w", err)
	}
	if n > 0 {
		return apperr.New(apperr.CodeConflict, "rentang berlaku tumpang tindih dengan setup GL lain pada kunci yang sama",
			map[string]string{"valid_from": strconv.Itoa(g.ValidFrom)})
	}
	return nil
}

func glCostKey(cost string) string {
	if cost == "" {
		return "*"
	}
	return cost
}

// glCheckNoFinal refuses a change that reaches months (lo..hi, inclusive) in which the company/division/journal type
// already has a FINAL export (VOID and PREVIEW do not count): the journal handed to Orion must stay reproducible.
func glCheckNoFinal(ctx context.Context, tx *sql.Tx, g GLSetup, lo, hi int) error {
	var yymm sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT min(r.pr_yymm) FROM payroll.pyr_gl_export x
JOIN payroll.pyr_run r ON r.pr_id = x.pge_run_id
WHERE r.pr_company_id = $1 AND r.pr_division = $2 AND x.pge_journal_type = $3 AND x.pge_status = 'FINAL'
  AND r.pr_yymm BETWEEN $4::int AND $5::int`, g.CompanyID, g.Division, g.JournalType, lo, hi).Scan(&yymm); err != nil {
		return fmt.Errorf("check gl final export: %w", err)
	}
	if yymm.Valid {
		return apperr.New(apperr.CodeConflict, "setup GL dipakai jurnal FINAL yang sudah diekspor (periode "+strconv.FormatInt(yymm.Int64, 10)+"); tidak boleh diubah",
			map[string]string{"yymm": strconv.FormatInt(yymm.Int64, 10)})
	}
	return nil
}

// glWriteErr maps the database errors a setup write can hit: the unique key, a foreign key (division/component) and a
// CHECK constraint are caller mistakes, not internal errors.
func glWriteErr(err error) error {
	if postgres.IsUniqueViolation(err, glUniqueSetup) {
		return apperr.New(apperr.CodeConflict, "setup GL dengan kunci yang sama sudah ada", nil)
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case pgForeignKeyViolation:
			return glValidation("reference", "division atau komponen tidak dikenal")
		case pgCheckViolation:
			return glValidation("value", "nilai melanggar aturan setup GL")
		}
	}
	return err
}

func (s *Service) glSetupSvc() *glsetup.Service { return glsetup.NewService(s.DB, s.Audit) }

// glReadSetup reads one row in its own transaction and checks the scope (outside it = NOT_FOUND through RLS).
func (s *Service) glReadSetup(ctx context.Context, id int64) (g GLSetup, err error) {
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		g, err = glSetupGet(ctx, tx, id)
		return err
	})
	if err != nil {
		return g, err
	}
	return g, run.InScope(ctx, g.CompanyID, g.Division)
}

// glComponentCode turns a component sysid into its code; the component must belong to the company (the key of a change
// is the code, glsetup resolves it back inside the proposal transaction). 0 = none.
func (s *Service) glComponentCode(ctx context.Context, company int16, sysid int64) (code string, err error) {
	if sysid == 0 {
		return "", nil
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		e := tx.QueryRowContext(ctx, `SELECT pc_code FROM payroll.pyr_component WHERE pc_sysid = $1 AND pc_company_id = $2`,
			sysid, company).Scan(&code)
		if errors.Is(e, sql.ErrNoRows) {
			return glValidation("component_sysid", "komponen tidak ada di company ini")
		}
		if e != nil {
			return fmt.Errorf("read gl setup component: %w", e)
		}
		return nil
	})
	return code, err
}

// glKeyOf is the glsetup key of a row.
func glKeyOf(g GLSetup, componentCode string) glsetup.Key {
	return glsetup.Key{Division: g.Division, Journal: g.JournalType, Group: g.GLGroup, CostGroup: g.CostGroup,
		ComponentCode: componentCode, Kind: g.LineKind}
}

// glPropose records the proposal and reads the change back.
func (s *Service) glPropose(ctx context.Context, p glsetup.Proposal, ip string, check glsetup.CheckFunc) (*glsetup.Change, error) {
	svc := s.glSetupSvc()
	id, err := svc.ProposeChecked(ctx, p, ip, check)
	if err != nil {
		return nil, err
	}
	c, err := svc.GetChange(ctx, id)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// glSameRow refuses a proposal when the version active at the effective period is not the row the caller edits (it
// changed in between).
func glSameRow(cur *glsetup.Line, id int64) error {
	if cur == nil || cur.ID != id {
		return apperr.New(apperr.CodeConflict, "setup GL berubah sejak dibaca; muat ulang", map[string]string{"id": strconv.FormatInt(id, 10)})
	}
	return nil
}

// CreateGLSetup proposes a new row (UPSERT effective valid_from). The company/division must be in the caller's scope;
// the open range from valid_from must not overlap another row of the same key (CONFLICT): changing an existing row is
// UpdateGLSetup.
func (s *Service) CreateGLSetup(ctx context.Context, in GLSetupInput, ip string) (out GLSetupProposal, err error) {
	if err = in.Validate(); err != nil {
		return out, err
	}
	if err = run.InScope(ctx, in.CompanyID, in.Division); err != nil {
		return out, err
	}
	code, err := s.glComponentCode(ctx, in.CompanyID, in.ComponentSysid)
	if err != nil {
		return out, err
	}
	// Same normalization as glsetup.Proposal.Validate, so the checks below see the key that is stored.
	want := GLSetup{CompanyID: in.CompanyID, Division: strings.ToUpper(strings.TrimSpace(in.Division)), JournalType: in.JournalType,
		GLGroup: strings.TrimSpace(in.GLGroup), CostGroup: strings.ToUpper(strings.TrimSpace(in.CostGroup)),
		ComponentSysid: in.ComponentSysid, LineKind: in.LineKind, ValidFrom: in.ValidFrom}
	p := glsetup.Proposal{CompanyID: in.CompanyID, Action: glsetup.ActUpsert, Key: glKeyOf(want, code),
		Account:   glsetup.Account{Main: in.AccountMain, Sub: in.AccountSub, DrCr: in.DrCr, Description: in.Description, SubFromEmployee: in.SubFromEmployee},
		Effective: in.ValidFrom, Reason: strings.TrimSpace(in.Reason)}
	out.Change, err = s.glPropose(ctx, p, ip, func(ctx context.Context, tx *sql.Tx, _ *glsetup.Line) error {
		// A PENDING change of any period on this key would, once approved, turn this "new row" into a silent in-place
		// overwrite or a new version: refuse it (CONFLICT) like an overlap with an applied row.
		if e := glCheckPending(ctx, tx, want, 0); e != nil {
			return e
		}
		if e := glCheckOverlap(ctx, tx, want, 0); e != nil {
			return e
		}
		return glCheckNoFinal(ctx, tx, want, want.ValidFrom, glOpenEnd)
	})
	return out, err
}

// glCheckPending refuses a proposal while another PENDING change exists for the same key (and, when effective != 0, the
// same effective period): the later approval would silently overwrite the earlier one. An advisory lock per key makes
// two concurrent proposals see each other.
func glCheckPending(ctx context.Context, tx *sql.Tx, g GLSetup, effective int) error {
	key := fmt.Sprintf("%d|%s|%s|%s|%s|%d|%s", g.CompanyID, g.Division, g.JournalType, g.GLGroup, g.CostGroup, g.ComponentSysid, g.LineKind)
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.gl_setup_change'), hashtext($1))`, key); err != nil {
		return fmt.Errorf("lock gl setup change: %w", err)
	}
	var id sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT min(pgc_id) FROM payroll.pyr_gl_setup_change
WHERE pgc_company_id = $1 AND pgc_division = $2 AND pgc_journal_type = $3 AND pgc_gl_group = $4
  AND coalesce(pgc_cost_group, '') = $5 AND coalesce(pgc_component_sysid, 0) = $6 AND pgc_line_kind = $7
  AND pgc_status = 'PENDING' AND ($8::int = 0 OR pgc_effective_yymm = $8::int)`,
		g.CompanyID, g.Division, g.JournalType, g.GLGroup, g.CostGroup, g.ComponentSysid, g.LineKind, effective).Scan(&id); err != nil {
		return fmt.Errorf("check pending gl setup change: %w", err)
	}
	if id.Valid {
		return apperr.New(apperr.CodeConflict, fmt.Sprintf("sudah ada pengajuan PENDING %d untuk baris setup ini; setujui atau tolak dulu", id.Int64),
			map[string]string{"change_id": strconv.FormatInt(id.Int64, 10)})
	}
	return nil
}

// UpdateGLSetup proposes new account fields for a row (UPSERT). Effective = the row's valid_from changes it in place; a
// later period (open-ended rows only) opens a new version. A row outside the caller's scope is NOT_FOUND (RLS); the
// proposal is refused (CONFLICT) when a FINAL export exists in the months that would change.
func (s *Service) UpdateGLSetup(ctx context.Context, u GLSetupUpdate, ip string) (out GLSetupProposal, err error) {
	if err = u.Validate(); err != nil {
		return out, err
	}
	row, err := s.glReadSetup(ctx, u.ID)
	if err != nil {
		return out, err
	}
	out.Row = row
	eff := u.Effective
	if eff == 0 {
		eff = row.ValidFrom
	}
	switch {
	case eff < row.ValidFrom || (row.ValidTo != 0 && eff > row.ValidTo):
		return out, glValidation("effective_yymm", "effective_yymm harus di dalam rentang berlaku baris")
	case eff != row.ValidFrom && row.ValidTo != 0:
		return out, apperr.New(apperr.CodeBusinessRule, "versi baru hanya untuk baris tanpa valid_to; ubah di tempat (effective_yymm = valid_from)", nil)
	}
	code, err := s.glComponentCode(ctx, row.CompanyID, row.ComponentSysid)
	if err != nil {
		return out, err
	}
	p := glsetup.Proposal{CompanyID: row.CompanyID, Action: glsetup.ActUpsert, Key: glKeyOf(row, code),
		Account:   glsetup.Account{Main: u.AccountMain, Sub: u.AccountSub, DrCr: u.DrCr, Description: u.Description, SubFromEmployee: u.SubFromEmployee},
		Effective: eff, Reason: strings.TrimSpace(u.Reason)}
	out.Change, err = s.glPropose(ctx, p, ip, func(ctx context.Context, tx *sql.Tx, cur *glsetup.Line) error {
		if e := glSameRow(cur, row.ID); e != nil {
			return e
		}
		if e := glCheckPending(ctx, tx, row, eff); e != nil {
			return e
		}
		return glCheckNoFinal(ctx, tx, row, eff, glRangeEnd(row.ValidTo))
	})
	return out, err
}

// CloseGLSetup proposes to end a row at valid_to (DISABLE effective valid_to + 1 month). valid_to must be >= valid_from;
// the same valid_to again is a no-op (no change, no audit); moving valid_to later is refused (create a new row instead).
// The months that lose the row must not have a FINAL export (CONFLICT). There is no physical delete.
func (s *Service) CloseGLSetup(ctx context.Context, c GLSetupClose, ip string) (out GLSetupProposal, err error) {
	if err = c.Validate(); err != nil {
		return out, err
	}
	row, err := s.glReadSetup(ctx, c.ID)
	if err != nil {
		return out, err
	}
	out.Row = row
	switch {
	case c.ValidTo < row.ValidFrom:
		return out, glValidation("valid_to", "valid_to harus >= valid_from")
	case c.ValidTo == row.ValidTo:
		return out, nil
	case row.ValidTo != 0 && c.ValidTo > row.ValidTo:
		return out, apperr.New(apperr.CodeBusinessRule, "valid_to tidak bisa dimundurkan; ajukan baris baru lewat CreateGLSetup", nil)
	}
	code, err := s.glComponentCode(ctx, row.CompanyID, row.ComponentSysid)
	if err != nil {
		return out, err
	}
	eff := glNextYYMM(c.ValidTo)
	p := glsetup.Proposal{CompanyID: row.CompanyID, Action: glsetup.ActDisable, Key: glKeyOf(row, code), Effective: eff,
		Reason: strings.TrimSpace(c.Reason)}
	out.Change, err = s.glPropose(ctx, p, ip, func(ctx context.Context, tx *sql.Tx, cur *glsetup.Line) error {
		if e := glSameRow(cur, row.ID); e != nil {
			return e
		}
		if e := glCheckPending(ctx, tx, row, eff); e != nil {
			return e
		}
		return glCheckNoFinal(ctx, tx, row, eff, glRangeEnd(row.ValidTo))
	})
	return out, err
}

// ListGLSetupChanges lists the changes of a company/division by status (PENDING when empty).
func (s *Service) ListGLSetupChanges(ctx context.Context, company int16, division, status string) ([]glsetup.Change, error) {
	if !glOneOf(status, "", glsetup.StatusPending, glsetup.StatusApplied, glsetup.StatusRejected) {
		return nil, glValidation("status", "status harus PENDING, APPLIED, atau REJECTED")
	}
	return s.glSetupSvc().Pending(ctx, company, division, status)
}

// ApproveGLSetupChange applies a PENDING change (4-eyes in fn_gl_setup_decide). Before that, in the same transaction,
// the D-98 (3) FINAL guard runs again on the months the change alters (a FINAL export made after the proposal).
func (s *Service) ApproveGLSetupChange(ctx context.Context, id int64, note string) (glsetup.Change, error) {
	return s.glSetupSvc().DecideByID(ctx, id, true, note, glApproveGuard)
}

// RejectGLSetupChange closes a PENDING change without applying it (note required; the requester may withdraw it).
func (s *Service) RejectGLSetupChange(ctx context.Context, id int64, note string) (glsetup.Change, error) {
	return s.glSetupSvc().DecideByID(ctx, id, false, note, nil)
}

// glApproveGuard computes the months a change alters: from the effective period up to the end of the active row for a
// DISABLE or an in-place UPSERT, open-ended for a new version; and refuses when any of them has a FINAL export.
func glApproveGuard(ctx context.Context, tx *sql.Tx, c glsetup.Change) error {
	p := c.Proposal
	var from, to sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT s.pgs_valid_from, coalesce(s.pgs_valid_to, $9::int)
FROM payroll.pyr_gl_setup s LEFT JOIN payroll.pyr_component pc ON pc.pc_sysid = s.pgs_component_sysid
WHERE s.pgs_company_id = $1 AND s.pgs_division = $2 AND s.pgs_journal_type = $3 AND s.pgs_gl_group = $4
  AND coalesce(s.pgs_cost_group, '') = $5 AND coalesce(pc.pc_code, '') = $6 AND s.pgs_line_kind = $7
  AND s.pgs_valid_from <= $8 AND (s.pgs_valid_to IS NULL OR s.pgs_valid_to >= $8)
ORDER BY s.pgs_valid_from DESC LIMIT 1`, p.CompanyID, p.Key.Division, p.Key.Journal, p.Key.Group, p.Key.CostGroup,
		p.Key.ComponentCode, p.Key.Kind, p.Effective, glOpenEnd).Scan(&from, &to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read gl setup for approval: %w", err)
	}
	hi := glOpenEnd
	if from.Valid && (p.Action == glsetup.ActDisable || int(from.Int64) == p.Effective) {
		hi = int(to.Int64)
	}
	return glCheckNoFinal(ctx, tx, GLSetup{CompanyID: p.CompanyID, Division: p.Key.Division, JournalType: p.Key.Journal}, p.Effective, hi)
}
