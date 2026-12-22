// Package glsetup manages the GL journal account master (pyr_gl_setup) inside GoApps (D-133 (3), T243): list, propose
// (UPSERT/DISABLE) and decide (approve/reject) with 4-eyes, every step audited. The master is seeded once from the
// legacy dump (sync gl-seed) and never reloaded from Oracle afterwards.
//
// A change is a new VERSION: the active row is closed (pgs_valid_to = effective-1) and a new row opens at the effective
// period, so a journal of an earlier period is unchanged. The effective period must lie after every APPROVED/CLOSED
// period of the division.
package glsetup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Audit actions and entity name.
const (
	ActionPropose = "GL_SETUP_PROPOSE"
	ActionApply   = "GL_SETUP_APPLY"
	ActionReject  = "GL_SETUP_REJECT"
	entityName    = "gl_setup"
)

// Change actions and statuses.
const (
	ActUpsert  = "UPSERT"
	ActDisable = "DISABLE"

	StatusPending  = "PENDING"
	StatusApplied  = "APPLIED"
	StatusRejected = "REJECTED"

	KindComponent = "COMPONENT"
	KindPayable   = "PAYABLE"
)

// Key identifies one setup line (without version).
type Key struct {
	Division      string
	Journal       string // GAJI | THR | BONUS
	Group         string // gl_group (jabatan/level group)
	CostGroup     string // "" = all, else MGT | MB | CONTRACT
	ComponentCode string // pc_code; empty for PAYABLE
	Kind          string // COMPONENT | PAYABLE
}

// Account is the payload of an UPSERT.
type Account struct {
	Main, Sub, DrCr, Description string
	SubFromEmployee              bool
}

// Proposal is a requested change.
type Proposal struct {
	CompanyID int16
	Action    string // UPSERT | DISABLE
	Key       Key
	Account   Account
	Effective int // yymm
	Reason    string
}

// Line is one setup row as listed.
type Line struct {
	ID        int64
	Key       Key
	Account   Account
	ValidFrom int
	ValidTo   int // 0 = open
	FromDump  bool
}

// Change is one row of pyr_gl_setup_change.
type Change struct {
	ID          int64
	Proposal    Proposal
	Status      string
	RequestedBy string
	DecidedBy   string
	Note        string
}

// Filter narrows List.
type Filter struct {
	CompanyID     int16
	Division      string
	Journal       string
	Group         string
	ComponentCode string
	AtYYMM        int // 0 = every version; else only rows active at that period
}

// Service implements the use cases.
type Service struct {
	db    run.TxRunner
	audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{db: db, audit: w} }

var (
	journals   = map[string]bool{"GAJI": true, "THR": true, "BONUS": true}
	costGroups = map[string]bool{"": true, "MGT": true, "MB": true, "CONTRACT": true}
)

func invalid(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// Validate checks a proposal without touching the DB.
func (p *Proposal) Validate() error {
	p.Key.Journal = strings.ToUpper(strings.TrimSpace(p.Key.Journal))
	p.Key.Kind = strings.ToUpper(strings.TrimSpace(p.Key.Kind))
	p.Key.CostGroup = strings.ToUpper(strings.TrimSpace(p.Key.CostGroup))
	p.Key.Division = strings.ToUpper(strings.TrimSpace(p.Key.Division))
	p.Key.ComponentCode = strings.TrimSpace(p.Key.ComponentCode)
	p.Key.Group = strings.TrimSpace(p.Key.Group)
	p.Account.DrCr = strings.ToUpper(strings.TrimSpace(p.Account.DrCr))
	if p.Action != ActUpsert && p.Action != ActDisable {
		return invalid("action", "aksi harus UPSERT atau DISABLE")
	}
	if err := p.Key.validate(); err != nil {
		return err
	}
	if p.Effective < 200001 || p.Effective > 209912 || p.Effective%100 < 1 || p.Effective%100 > 12 {
		return invalid("effective", "periode efektif tidak valid (yymm)")
	}
	if strings.TrimSpace(p.Reason) == "" {
		return invalid("reason", "alasan wajib")
	}
	if p.Action == ActUpsert && (strings.TrimSpace(p.Account.Main) == "" || (p.Account.DrCr != "D" && p.Account.DrCr != "C")) {
		return invalid("account", "akun main dan D/C wajib")
	}
	return nil
}

func (k Key) validate() error {
	switch {
	case k.Division == "" || strings.TrimSpace(k.Group) == "":
		return invalid("key", "divisi dan group wajib")
	case !journals[k.Journal]:
		return invalid("journal", "jenis jurnal harus GAJI, THR, atau BONUS")
	case !costGroups[k.CostGroup]:
		return invalid("cost_group", "cost group harus kosong, MGT, MB, atau CONTRACT")
	case k.Kind != KindComponent && k.Kind != KindPayable:
		return invalid("kind", "kind harus COMPONENT atau PAYABLE")
	case (k.Kind == KindComponent) != (k.ComponentCode != ""):
		return invalid("component", "kode komponen wajib untuk COMPONENT dan dilarang untuk PAYABLE")
	case k.Kind == KindPayable && k.CostGroup != "":
		return invalid("cost_group", "baris PAYABLE tidak memakai cost group (T033h3)")
	}
	return nil
}

const selectLineSQL = `
SELECT s.pgs_id, s.pgs_valid_from, coalesce(s.pgs_valid_to, 0), s.pgs_account_main, coalesce(s.pgs_account_sub, ''),
       s.pgs_drcr::text, coalesce(s.pgs_description, ''), s.pgs_sub_from_employee, s.pgs_legacy_row IS NOT NULL
FROM payroll.pyr_gl_setup s
LEFT JOIN payroll.pyr_component c ON c.pc_sysid = s.pgs_component_sysid
WHERE s.pgs_company_id = $1 AND s.pgs_division = $2 AND s.pgs_journal_type = $3 AND s.pgs_gl_group = $4
  AND coalesce(s.pgs_cost_group, '') = $5 AND coalesce(c.pc_code, '') = $6 AND s.pgs_line_kind = $7`

// activeLine returns the version active at yymm, and whether a later version exists (read only: app has no row locks on pyr_gl_setup;
// the authoritative check runs again inside fn_gl_setup_decide under a lock).
func activeLine(ctx context.Context, tx *sql.Tx, company int16, k Key, yymm int) (*Line, bool, error) {
	q := selectLineSQL + ` ORDER BY s.pgs_valid_from`
	rows, err := tx.QueryContext(ctx, q, company, k.Division, k.Journal, k.Group, k.CostGroup, k.ComponentCode, k.Kind)
	if err != nil {
		return nil, false, fmt.Errorf("read gl setup: %w", err)
	}
	defer closeRows(rows)
	var active *Line
	later := false
	for rows.Next() {
		l := Line{Key: k}
		if err := rows.Scan(&l.ID, &l.ValidFrom, &l.ValidTo, &l.Account.Main, &l.Account.Sub, &l.Account.DrCr,
			&l.Account.Description, &l.Account.SubFromEmployee, &l.FromDump); err != nil {
			return nil, false, fmt.Errorf("scan gl setup: %w", err)
		}
		switch {
		case l.ValidFrom > yymm:
			later = true
		case l.ValidTo == 0 || l.ValidTo >= yymm:
			c := l
			active = &c
		}
	}
	return active, later, rows.Err()
}

func closeRows(r *sql.Rows) { _ = r.Close() } //nolint:errcheck // read-only cursor

// guardPeriod refuses an effective period that is not after every APPROVED/CLOSED period of the division.
func guardPeriod(ctx context.Context, tx *sql.Tx, company int16, division string, effective int) error {
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT max(pp_yymm) FROM payroll.pyr_period
WHERE pp_company_id = $1 AND pp_division = $2 AND pp_status IN ('APPROVED', 'CLOSED')`, company, division).Scan(&last); err != nil {
		return fmt.Errorf("read period: %w", err)
	}
	if last.Valid && int64(effective) <= last.Int64 {
		return apperr.New(apperr.CodeBusinessRule, fmt.Sprintf("periode efektif %d harus sesudah periode APPROVED/CLOSED terakhir %d", effective, last.Int64),
			map[string]string{"effective": fmt.Sprint(effective), "last_final": fmt.Sprint(last.Int64)})
	}
	return nil
}

func inScope(ctx context.Context, company int16, division string) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, s := range id.Scopes {
		if s.CompanyID() == company && s.Division() == division {
			return nil
		}
	}
	return apperr.DivisionForbidden(company, division)
}

func keyText(k Key) string {
	return fmt.Sprintf("%s/%s/%s/cost=%q/%s/%s", k.Division, k.Journal, k.Group, k.CostGroup, k.Kind, k.ComponentCode)
}

func actor(ctx context.Context) (string, error) {
	id, ok := scope.FromContext(ctx)
	if !ok || strings.TrimSpace(id.UserID) == "" {
		return "", scope.ErrNoIdentity
	}
	return strings.TrimSpace(id.UserID), nil
}

// List returns setup rows (read only, no audit).
func (s *Service) List(ctx context.Context, f Filter) ([]Line, error) {
	if err := inScope(ctx, f.CompanyID, strings.ToUpper(f.Division)); err != nil {
		return nil, err
	}
	var out []Line
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT s.pgs_id, s.pgs_journal_type, s.pgs_gl_group, coalesce(s.pgs_cost_group, ''), coalesce(c.pc_code, ''), s.pgs_line_kind,
       s.pgs_valid_from, coalesce(s.pgs_valid_to, 0), s.pgs_account_main, coalesce(s.pgs_account_sub, ''), s.pgs_drcr::text,
       coalesce(s.pgs_description, ''), s.pgs_sub_from_employee, s.pgs_legacy_row IS NOT NULL
FROM payroll.pyr_gl_setup s LEFT JOIN payroll.pyr_component c ON c.pc_sysid = s.pgs_component_sysid
WHERE s.pgs_company_id = $1 AND s.pgs_division = $2
  AND ($3 = '' OR s.pgs_journal_type = $3) AND ($4 = '' OR s.pgs_gl_group = $4) AND ($5 = '' OR c.pc_code = $5)
  AND ($6 = 0 OR (s.pgs_valid_from <= $6 AND (s.pgs_valid_to IS NULL OR s.pgs_valid_to >= $6)))
ORDER BY s.pgs_journal_type, s.pgs_gl_group, c.pc_code NULLS LAST, s.pgs_cost_group NULLS FIRST, s.pgs_valid_from`,
			f.CompanyID, strings.ToUpper(f.Division), strings.ToUpper(f.Journal), f.Group, f.ComponentCode, f.AtYYMM)
		if err != nil {
			return fmt.Errorf("list gl setup: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			l := Line{Key: Key{Division: strings.ToUpper(f.Division)}}
			if err := rows.Scan(&l.ID, &l.Key.Journal, &l.Key.Group, &l.Key.CostGroup, &l.Key.ComponentCode, &l.Key.Kind,
				&l.ValidFrom, &l.ValidTo, &l.Account.Main, &l.Account.Sub, &l.Account.DrCr, &l.Account.Description,
				&l.Account.SubFromEmployee, &l.FromDump); err != nil {
				return fmt.Errorf("scan gl setup: %w", err)
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

// Pending lists changes by status (PENDING when empty).
func (s *Service) Pending(ctx context.Context, company int16, division, status string) ([]Change, error) {
	division = strings.ToUpper(division)
	if err := inScope(ctx, company, division); err != nil {
		return nil, err
	}
	if status == "" {
		status = StatusPending
	}
	var out []Change
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, changeSelect+` WHERE g.pgc_company_id = $1 AND g.pgc_division = $2 AND g.pgc_status = $3 ORDER BY g.pgc_id`,
			company, division, status)
		if err != nil {
			return fmt.Errorf("list changes: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			c, err := scanChange(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

const changeSelect = `
SELECT g.pgc_id, g.pgc_company_id, g.pgc_division, g.pgc_action, g.pgc_journal_type, g.pgc_gl_group, coalesce(g.pgc_cost_group, ''),
       coalesce(c.pc_code, ''), g.pgc_line_kind, coalesce(g.pgc_account_main, ''), coalesce(g.pgc_account_sub, ''), coalesce(g.pgc_drcr::text, ''),
       coalesce(g.pgc_description, ''), g.pgc_sub_from_employee, g.pgc_effective_yymm, g.pgc_reason, g.pgc_status, g.pgc_requested_by,
       coalesce(g.pgc_decided_by, ''), coalesce(g.pgc_decision_note, '')
FROM payroll.pyr_gl_setup_change g LEFT JOIN payroll.pyr_component c ON c.pc_sysid = g.pgc_component_sysid`

func scanChange(r interface{ Scan(...any) error }) (Change, error) {
	var c Change
	p := &c.Proposal
	if err := r.Scan(&c.ID, &p.CompanyID, &p.Key.Division, &p.Action, &p.Key.Journal, &p.Key.Group, &p.Key.CostGroup, &p.Key.ComponentCode,
		&p.Key.Kind, &p.Account.Main, &p.Account.Sub, &p.Account.DrCr, &p.Account.Description, &p.Account.SubFromEmployee,
		&p.Effective, &p.Reason, &c.Status, &c.RequestedBy, &c.DecidedBy, &c.Note); err != nil {
		return c, fmt.Errorf("scan change: %w", err)
	}
	return c, nil
}

// Propose records a PENDING change after checking it against the current setup. It writes pyr_gl_setup_change and the
// audit row only; pyr_gl_setup is untouched until another user approves.
func (s *Service) Propose(ctx context.Context, p Proposal) (int64, error) {
	if err := p.Validate(); err != nil {
		return 0, err
	}
	who, err := actor(ctx)
	if err != nil {
		return 0, err
	}
	if err := inScope(ctx, p.CompanyID, p.Key.Division); err != nil {
		return 0, err
	}
	var id int64
	err = s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		if err := guardPeriod(ctx, tx, p.CompanyID, p.Key.Division, p.Effective); err != nil {
			return err
		}
		cur, err := checkTarget(ctx, tx, p)
		if err != nil {
			return err
		}
		sysid, err := componentSysid(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
INSERT INTO payroll.pyr_gl_setup_change (pgc_company_id, pgc_division, pgc_action, pgc_journal_type, pgc_gl_group, pgc_cost_group,
  pgc_component_sysid, pgc_line_kind, pgc_account_main, pgc_account_sub, pgc_sub_from_employee, pgc_drcr, pgc_description,
  pgc_effective_yymm, pgc_reason, pgc_requested_by)
VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,NULLIF($9,''),NULLIF($10,''),$11,NULLIF($12,''),NULLIF($13,''),$14,$15,$16) RETURNING pgc_id`,
			p.CompanyID, p.Key.Division, p.Action, p.Key.Journal, p.Key.Group, p.Key.CostGroup, sysid, p.Key.Kind,
			p.Account.Main, p.Account.Sub, p.Account.SubFromEmployee, p.Account.DrCr, p.Account.Description, p.Effective, p.Reason, who).Scan(&id); err != nil {
			return fmt.Errorf("insert change: %w", err)
		}
		return s.audit.Write(ctx, tx, audit.Entry{CompanyID: p.CompanyID, Division: p.Key.Division, Action: ActionPropose,
			Entity: entityName, EntityKey: keyText(p.Key), Before: lineAudit(cur),
			After: map[string]any{"change_id": id, "aksi": p.Action, "efektif": p.Effective, "alasan": p.Reason, "baru": accountAudit(p.Account)}})
	})
	return id, err
}

func componentSysid(ctx context.Context, tx *sql.Tx, p Proposal) (any, error) {
	if p.Key.Kind != KindComponent {
		return nil, nil //nolint:nilnil // PAYABLE lines have no component
	}
	var sysid int64
	err := tx.QueryRowContext(ctx, `SELECT pc_sysid FROM payroll.pyr_component WHERE pc_company_id = $1 AND pc_code = $2`,
		p.CompanyID, p.Key.ComponentCode).Scan(&sysid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalid("component", "komponen "+p.Key.ComponentCode+" tidak ada")
	}
	if err != nil {
		return nil, fmt.Errorf("read component: %w", err)
	}
	return sysid, nil
}

// checkTarget validates the proposal against the versions of its key and returns the active version (nil = none).
func checkTarget(ctx context.Context, tx *sql.Tx, p Proposal) (*Line, error) {
	cur, later, err := activeLine(ctx, tx, p.CompanyID, p.Key, p.Effective)
	if err != nil {
		return nil, err
	}
	switch {
	case later:
		return cur, apperr.New(apperr.CodeConflict, "sudah ada versi baris ini dengan periode efektif lebih baru", nil)
	case p.Action == ActDisable && cur == nil:
		return cur, apperr.New(apperr.CodeNotFound, "tidak ada baris setup aktif untuk dinonaktifkan pada periode itu", nil)
	case p.Action == ActDisable && cur.ValidFrom >= p.Effective:
		return cur, apperr.New(apperr.CodeBusinessRule, "periode efektif harus sesudah awal berlaku versi aktif", nil)
	}
	return cur, nil
}

// accountAudit returns the account fields with flat, allowlisted audit keys (internal/infrastructure/audit/mask.go).
func accountAudit(a Account) map[string]any {
	return map[string]any{"akun_main": a.Main, "akun_sub": a.Sub, "drcr": a.DrCr, "deskripsi": a.Description, "sub_dari_karyawan": a.SubFromEmployee}
}

func lineAudit(l *Line) any {
	if l == nil {
		return nil
	}
	return map[string]any{"id": l.ID, "berlaku_dari": l.ValidFrom, "lama": accountAudit(l.Account)}
}

// Approve applies a PENDING change. The approver must differ from the requester (4-eyes).
func (s *Service) Approve(ctx context.Context, company int16, division string, id int64, note string) error {
	return s.decide(ctx, company, strings.ToUpper(division), id, note, true)
}

// Reject closes a PENDING change without applying it. The requester may withdraw their own proposal.
func (s *Service) Reject(ctx context.Context, company int16, division string, id int64, note string) error {
	if strings.TrimSpace(note) == "" {
		return invalid("note", "catatan penolakan wajib")
	}
	return s.decide(ctx, company, strings.ToUpper(division), id, note, false)
}

func (s *Service) decide(ctx context.Context, company int16, division string, id int64, note string, approve bool) error {
	if _, err := actor(ctx); err != nil {
		return err
	}
	if err := inScope(ctx, company, division); err != nil {
		return err
	}
	// 4-eyes, periode final, penerapan versi, dan audit dikerjakan payroll.fn_gl_setup_decide (SECURITY DEFINER, 000066):
	// app tidak punya DML langsung ke pyr_gl_setup, jadi jalan ini satu-satunya.
	return s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT payroll.fn_gl_setup_decide($1, $2, $3)`, id, approve, note); err != nil {
			return mapDecideErr(err, id)
		}
		return nil
	})
}

// mapDecideErr translates the SQLSTATE of fn_gl_setup_decide.
func mapDecideErr(err error, id int64) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return fmt.Errorf("decide change %d: %w", id, err)
	}
	switch pe.Code {
	case "P0002":
		return apperr.New(apperr.CodeNotFound, fmt.Sprintf("pengajuan %d tidak ada (atau di luar scope)", id), nil)
	case "42501":
		return apperr.New(apperr.CodePermissionDenied, "4-eyes: pengaju tidak boleh menyetujui pengajuannya sendiri", nil)
	case "P0001":
		code := apperr.CodeBusinessRule
		if strings.Contains(pe.Message, "sudah ") && strings.Contains(pe.Message, "pengajuan") {
			code = apperr.CodeConflict
		}
		return apperr.New(code, strings.TrimPrefix(pe.Message, "gl setup: "), nil)
	case "22023":
		return apperr.New(apperr.CodeValidation, strings.TrimPrefix(pe.Message, "gl setup: "), nil)
	}
	return fmt.Errorf("decide change %d: %w", id, err)
}
