// Package deptcostgroup manages the list of departments that belong to cost group MB (pyr_dept_cost_group) inside GoApps
// (D-133 (2), T245): list, propose (ADD/REMOVE) and decide (approve/reject) with 4-eyes, every step audited.
//
// The list is read by the employee sync (HRIS) to derive pe_cost_group; a change here does NOT move existing employees
// until the next employee sync runs.
package deptcostgroup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Audit actions and entity name (APPLY and REJECT are written by payroll.fn_dept_cost_group_decide).
const (
	ActionPropose = "DEPT_COST_GROUP_PROPOSE"
	entityName    = "dept_cost_group"
)

// Change actions and statuses.
const (
	ActAdd    = "ADD"
	ActRemove = "REMOVE"

	StatusPending  = "PENDING"
	StatusApplied  = "APPLIED"
	StatusRejected = "REJECTED"
)

// maxTextLen is the varchar(500) limit of pdc_reason and pdc_decision_note (characters, not bytes).
const maxTextLen = 500

// Proposal is a requested change of the list.
type Proposal struct {
	CompanyID int16
	Division  string
	DeptCode  string
	Action    string // ADD | REMOVE
	Reason    string
}

// Entry is one department on the MB list.
type Entry struct {
	Division, DeptCode, CostGroup, CreatedBy string
}

// Change is one row of pyr_dept_cost_group_change.
type Change struct {
	ID          int64
	Proposal    Proposal
	Status      string
	RequestedBy string
	DecidedBy   string
	Note        string
}

// Service implements the use cases.
type Service struct {
	db    run.TxRunner
	audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{db: db, audit: w} }

func invalid(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// Validate normalises (division and department code upper-case, trimmed; the employee sync compares case-insensitively)
// and checks a proposal without touching the DB.
func (p *Proposal) Validate() error {
	p.Division = strings.ToUpper(strings.TrimSpace(p.Division))
	p.DeptCode = strings.ToUpper(strings.TrimSpace(p.DeptCode))
	p.Action = strings.ToUpper(strings.TrimSpace(p.Action))
	switch {
	case p.Action != ActAdd && p.Action != ActRemove:
		return invalid("action", "aksi harus ADD atau REMOVE")
	case p.Division == "":
		return invalid("division", "divisi wajib")
	case p.DeptCode == "" || len(p.DeptCode) > 50:
		return invalid("dept", "kode departemen wajib (maks 50 karakter)")
	case strings.TrimSpace(p.Reason) == "":
		return invalid("reason", "alasan wajib")
	case utf8.RuneCountInString(strings.TrimSpace(p.Reason)) > maxTextLen:
		return invalid("reason", "alasan maksimal 500 karakter")
	}
	return nil
}

func closeRows(r *sql.Rows) { _ = r.Close() } //nolint:errcheck // read-only cursor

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

func actor(ctx context.Context) (string, error) {
	id, ok := scope.FromContext(ctx)
	if !ok || strings.TrimSpace(id.UserID) == "" {
		return "", scope.ErrNoIdentity
	}
	return strings.TrimSpace(id.UserID), nil
}

func keyText(division, dept string) string { return division + "/" + dept }

// List returns the MB department list of a division (read only, no audit).
func (s *Service) List(ctx context.Context, company int16, division string) ([]Entry, error) {
	division = strings.ToUpper(strings.TrimSpace(division))
	if err := inScope(ctx, company, division); err != nil {
		return nil, err
	}
	var out []Entry
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT pdcg_division, pdcg_dept_code, pdcg_cost_group, created_by FROM payroll.pyr_dept_cost_group
WHERE pdcg_company_id = $1 AND pdcg_division = $2 ORDER BY pdcg_dept_code`, company, division)
		if err != nil {
			return fmt.Errorf("list dept cost group: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			var e Entry
			if err := rows.Scan(&e.Division, &e.DeptCode, &e.CostGroup, &e.CreatedBy); err != nil {
				return fmt.Errorf("scan dept cost group: %w", err)
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// Pending lists changes by status (PENDING when empty).
func (s *Service) Pending(ctx context.Context, company int16, division, status string) ([]Change, error) {
	division = strings.ToUpper(strings.TrimSpace(division))
	if err := inScope(ctx, company, division); err != nil {
		return nil, err
	}
	if status == "" {
		status = StatusPending
	}
	var out []Change
	err := s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT pdc_id, pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_status, pdc_requested_by,
       coalesce(pdc_decided_by, ''), coalesce(pdc_decision_note, '')
FROM payroll.pyr_dept_cost_group_change WHERE pdc_company_id = $1 AND pdc_division = $2 AND pdc_status = $3 ORDER BY pdc_id`,
			company, division, status)
		if err != nil {
			return fmt.Errorf("list changes: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			var c Change
			p := &c.Proposal
			if err := rows.Scan(&c.ID, &p.CompanyID, &p.Division, &p.DeptCode, &p.Action, &p.Reason, &c.Status, &c.RequestedBy, &c.DecidedBy, &c.Note); err != nil {
				return fmt.Errorf("scan change: %w", err)
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// Propose records a PENDING change after checking it against the current list. It writes pyr_dept_cost_group_change and
// the audit row only; the list is untouched until another user approves.
func (s *Service) Propose(ctx context.Context, p Proposal) (int64, error) {
	if err := p.Validate(); err != nil {
		return 0, err
	}
	who, err := actor(ctx)
	if err != nil {
		return 0, err
	}
	if err := inScope(ctx, p.CompanyID, p.Division); err != nil {
		return 0, err
	}
	var id int64
	err = s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		var onList, pending bool
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM payroll.pyr_dept_cost_group WHERE pdcg_company_id = $1 AND pdcg_division = $2 AND upper(btrim(pdcg_dept_code)) = $3),
       EXISTS (SELECT 1 FROM payroll.pyr_dept_cost_group_change WHERE pdc_company_id = $1 AND pdc_division = $2
               AND upper(btrim(pdc_dept_code)) = $3 AND pdc_status = 'PENDING')`,
			p.CompanyID, p.Division, p.DeptCode).Scan(&onList, &pending); err != nil {
			return fmt.Errorf("read dept cost group: %w", err)
		}
		switch {
		case p.Action == ActAdd && onList:
			return apperr.New(apperr.CodeConflict, "departemen "+p.DeptCode+" sudah ada di daftar MB", nil)
		case p.Action == ActRemove && !onList:
			return apperr.New(apperr.CodeNotFound, "departemen "+p.DeptCode+" tidak ada di daftar MB", nil)
		case pending:
			return apperr.New(apperr.CodeConflict, "sudah ada pengajuan PENDING untuk departemen "+p.DeptCode+"; putuskan dulu", nil)
		}
		if err := tx.QueryRowContext(ctx, `
INSERT INTO payroll.pyr_dept_cost_group_change (pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_requested_by)
VALUES ($1,$2,$3,$4,$5,$6) RETURNING pdc_id`, p.CompanyID, p.Division, p.DeptCode, p.Action, strings.TrimSpace(p.Reason), who).Scan(&id); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" { // ux_pdc_one_pending (20261217100300): Propose lain menyelip sesudah cek di atas
				return apperr.New(apperr.CodeConflict, "sudah ada pengajuan PENDING untuk departemen "+p.DeptCode+"; putuskan dulu", nil)
			}
			return fmt.Errorf("insert change: %w", err)
		}
		return s.audit.Write(ctx, tx, audit.Entry{CompanyID: p.CompanyID, Division: p.Division, Action: ActionPropose,
			Entity: entityName, EntityKey: keyText(p.Division, p.DeptCode),
			After: map[string]any{"change_id": id, "aksi": p.Action, "alasan": strings.TrimSpace(p.Reason)}})
	})
	return id, err
}

// Approve applies a PENDING change. The approver must differ from the requester (4-eyes).
func (s *Service) Approve(ctx context.Context, company int16, division string, id int64, note string) error {
	return s.decide(ctx, company, strings.ToUpper(strings.TrimSpace(division)), id, note, true)
}

// Reject closes a PENDING change without applying it. The requester may withdraw their own proposal.
func (s *Service) Reject(ctx context.Context, company int16, division string, id int64, note string) error {
	if strings.TrimSpace(note) == "" {
		return invalid("note", "catatan penolakan wajib")
	}
	return s.decide(ctx, company, strings.ToUpper(strings.TrimSpace(division)), id, note, false)
}

func (s *Service) decide(ctx context.Context, company int16, division string, id int64, note string, approve bool) error {
	if _, err := actor(ctx); err != nil {
		return err
	}
	if utf8.RuneCountInString(strings.TrimSpace(note)) > maxTextLen {
		return invalid("note", "catatan maksimal 500 karakter")
	}
	if err := inScope(ctx, company, division); err != nil {
		return err
	}
	// 4-eyes, penerapan, dan audit dikerjakan payroll.fn_dept_cost_group_decide (SECURITY DEFINER, 20261217100200): app tidak punya
	// DML langsung ke pyr_dept_cost_group, jadi jalan ini satu-satunya.
	return s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT payroll.fn_dept_cost_group_decide($1, $2, $3)`, id, approve, note); err != nil {
			return mapDecideErr(err, id)
		}
		return nil
	})
}

// mapDecideErr translates the SQLSTATE of fn_dept_cost_group_decide.
func mapDecideErr(err error, id int64) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return fmt.Errorf("decide change %d: %w", id, err)
	}
	msg := strings.TrimPrefix(pe.Message, "dept cost group: ")
	switch pe.Code {
	case "P0002":
		return apperr.New(apperr.CodeNotFound, fmt.Sprintf("pengajuan %d tidak ada (atau di luar scope)", id), nil)
	case "42501":
		return apperr.New(apperr.CodePermissionDenied, "4-eyes: pengaju tidak boleh menyetujui pengajuannya sendiri", nil)
	case "P0001":
		code := apperr.CodeBusinessRule
		if strings.Contains(msg, "sudah ") {
			code = apperr.CodeConflict
		}
		return apperr.New(code, msg, nil)
	case "22023":
		return apperr.New(apperr.CodeValidation, msg, nil)
	}
	return fmt.Errorf("decide change %d: %w", id, err)
}
