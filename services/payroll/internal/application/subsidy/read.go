// Package subsidy is the read side of the PPh subsidy tables (D-104 (4), T156): the rules of a company and the overrides of
// a period. Read only: draft, submit and approve (4-eyes) wait for G1. Expressions are returned as text and never evaluated.
// Nominals are returned raw (decimal text as stored); masking without payroll.salary.amount.view is the handler's job.
// One SUBSIDY_VIEW audit row per call: the kind of read and the row count only.
package subsidy

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

const (
	auditView         = "SUBSIDY_VIEW"
	auditEntityRule   = "pyr_subsidy_rule"
	auditEntityOverr  = "pyr_subsidy_override"
	defaultLimit      = 50
	maxLimit          = 200
	cursorSep         = "|"
	statusActiveCheck = "ACTIVE"
)

// Service reads subsidy rules and overrides.
type Service struct {
	DB    run.TxRunner
	Audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{DB: db, Audit: w} }

// RuleFilter filters ListRules. CompanyID is required and must be in the caller's scope. Status and AppliesTo "" = all.
// YYMM 0 = all; otherwise only the rules valid in that period (valid_from <= yymm and valid_to empty or >= yymm).
type RuleFilter struct {
	CompanyID int16
	Status    string
	AppliesTo string
	YYMM      int
}

// Rule is one pyr_subsidy_rule row. Empty strings / 0 / nil slices = NULL. LimitAmount and SubsidyValue are decimal text.
type Rule struct {
	ID                  int64
	CompanyID           int16
	Name                string
	ValidFrom           int32
	ValidTo             int32
	Priority            int32
	Divisions           []string
	Depts               []string
	Levels              []string
	EmploymentStatus    []string
	ConditionExpr       string
	BasisKind           string
	BasisPeriodYYMM     int32
	BasisFallback       string
	BasisTag            string
	LimitAmount         string
	SubsidyKind         string
	SubsidyValue        string
	SubsidyExpr         string
	TargetComponentID   int64
	TargetComponentName string
	Status              string
	ChangeReason        string
	CreatedBy           string
	ApprovedBy          string
	ApprovedAt          string // RFC 3339
	AppliesTo           string
}

// OverrideFilter filters ListOverrides. CompanyID and YYMM are required. Division "" = every division in the caller's scope.
// NIK "" = all. Ascending (division, nik); Cursor is "division|nik" of the last row of the previous page.
type OverrideFilter struct {
	CompanyID int16
	YYMM      int
	Division  string
	NIK       string
	Limit     int
	Cursor    string
}

// Override is one pyr_subsidy_override row joined with the rule name. Amount is set only for action AMOUNT.
type Override struct {
	YYMM       int32
	CompanyID  int16
	Division   string
	NIK        string
	RuleID     int64
	RuleName   string
	Action     string
	Amount     string
	Reason     string
	CreatedBy  string
	ApprovedBy string
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func validYYMM(v int) bool { return v >= 190001 && v <= 999912 && v%100 >= 1 && v%100 <= 12 }

func inCompany(ctx context.Context, companyID int16) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, "")
}

func (s *Service) viewAudit(ctx context.Context, tx *sql.Tx, company int16, division, entity, kind string, rows int) error {
	return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: company, Division: division, Action: auditView, Entity: entity,
		After: map[string]any{"jenis": kind, "baris": rows}})
}

func (f RuleFilter) validate() error {
	switch {
	case f.CompanyID <= 0:
		return validation("company_id", "company_id wajib diisi")
	case f.Status != "" && f.Status != "DRAFT" && f.Status != "PENDING_APPROVAL" && f.Status != statusActiveCheck && f.Status != "RETIRED":
		return validation("status", "status tidak dikenal")
	case f.AppliesTo != "" && f.AppliesTo != "SALARY" && f.AppliesTo != "THR" && f.AppliesTo != "BONUS":
		return validation("applies_to", "applies_to tidak dikenal")
	case f.YYMM != 0 && !validYYMM(f.YYMM):
		return validation("yymm", "yymm tidak valid")
	}
	return nil
}

const rulesSQL = `SELECT r.psr_id, r.psr_company_id, r.psr_name, r.psr_valid_from, COALESCE(r.psr_valid_to,0), r.psr_priority,
  COALESCE(to_json(r.psr_divisions)::text,'null'), COALESCE(to_json(r.psr_depts)::text,'null'),
  COALESCE(to_json(r.psr_levels)::text,'null'), COALESCE(to_json(r.psr_employment_status)::text,'null'),
  COALESCE(r.psr_condition_expr,''), r.psr_basis_kind, COALESCE(r.psr_basis_period_yymm,0), r.psr_basis_fallback, r.psr_basis_tag,
  COALESCE(r.psr_limit_amount::text,''), r.psr_subsidy_kind, COALESCE(r.psr_subsidy_value::text,''), COALESCE(r.psr_subsidy_expr,''),
  r.psr_target_component_sysid, COALESCE(c.pc_name,''), r.psr_status, COALESCE(r.psr_change_reason,''), r.created_by,
  COALESCE(r.approved_by,''), r.approved_at, r.psr_applies_to
FROM payroll.pyr_subsidy_rule r LEFT JOIN payroll.pyr_component c ON c.pc_sysid = r.psr_target_component_sysid
WHERE r.psr_company_id = $1 AND ($2 = '' OR r.psr_status = $2) AND ($3 = '' OR r.psr_applies_to = $3)
  AND ($4::int = 0 OR (r.psr_valid_from <= $4 AND (r.psr_valid_to IS NULL OR r.psr_valid_to >= $4)))
ORDER BY r.psr_priority, r.psr_valid_from, r.psr_id`

// strList decodes a to_json text array ('null' = NULL = all).
func strList(raw string) ([]string, error) {
	var v []string
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, err
	}
	return v, nil
}

func scanRule(rows *sql.Rows) (Rule, error) {
	var x Rule
	var raw [4]string
	var at sql.NullTime
	if err := rows.Scan(&x.ID, &x.CompanyID, &x.Name, &x.ValidFrom, &x.ValidTo, &x.Priority, &raw[0], &raw[1], &raw[2], &raw[3],
		&x.ConditionExpr, &x.BasisKind, &x.BasisPeriodYYMM, &x.BasisFallback, &x.BasisTag, &x.LimitAmount, &x.SubsidyKind,
		&x.SubsidyValue, &x.SubsidyExpr, &x.TargetComponentID, &x.TargetComponentName, &x.Status, &x.ChangeReason,
		&x.CreatedBy, &x.ApprovedBy, &at, &x.AppliesTo); err != nil {
		return Rule{}, err
	}
	for i, dst := range []*[]string{&x.Divisions, &x.Depts, &x.Levels, &x.EmploymentStatus} {
		var err error
		if *dst, err = strList(raw[i]); err != nil {
			return Rule{}, err
		}
	}
	if at.Valid {
		x.ApprovedAt = at.Time.UTC().Format(time.RFC3339)
	}
	return x, nil
}

// ListRules lists every rule of a company (all statuses) by priority, valid_from, id. Company outside the caller's scope is
// DIVISION_FORBIDDEN.
func (s *Service) ListRules(ctx context.Context, f RuleFilter) ([]Rule, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	if err := inCompany(ctx, f.CompanyID); err != nil {
		return nil, err
	}
	var out []Rule
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, rulesSQL, f.CompanyID, f.Status, f.AppliesTo, f.YYMM)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
		for rows.Next() {
			x, e := scanRule(rows)
			if e != nil {
				return e
			}
			out = append(out, x)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, f.CompanyID, "", auditEntityRule, "rules", len(out))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f OverrideFilter) validate() error {
	switch {
	case f.CompanyID <= 0:
		return validation("company_id", "company_id wajib diisi")
	case !validYYMM(f.YYMM):
		return validation("yymm", "yymm tidak valid")
	case len(f.Division) > 30:
		return validation("division", "division terlalu panjang")
	case len(f.NIK) > 15:
		return validation("nik", "nik terlalu panjang")
	case f.Limit < 0 || f.Limit > maxLimit:
		return validation("limit", "limit harus 0..200")
	case len(f.Cursor) > 100:
		return validation("cursor", "cursor tidak valid")
	}
	return nil
}

// splitCursor parses "division|nik"; empty = no cursor.
func splitCursor(c string) (div, nik string, err error) {
	if c == "" {
		return "", "", nil
	}
	div, nik, ok := strings.Cut(c, cursorSep)
	if !ok || div == "" || nik == "" {
		return "", "", validation("cursor", "cursor tidak valid")
	}
	return div, nik, nil
}

const overridesSQL = `SELECT o.pso_yymm, o.pso_company_id, o.pso_division::text, o.pso_nik, COALESCE(o.pso_rule_id,0), COALESCE(r.psr_name,''),
  o.pso_action, COALESCE(o.pso_amount::text,''), o.pso_reason, o.created_by, COALESCE(o.approved_by,'')
FROM payroll.pyr_subsidy_override o LEFT JOIN payroll.pyr_subsidy_rule r ON r.psr_id = o.pso_rule_id
WHERE o.pso_yymm = $1 AND o.pso_company_id = $2 AND ($3 = '' OR o.pso_division::text = $3) AND ($4 = '' OR o.pso_nik = $4)
  AND ($5 = '' OR (o.pso_division::text, o.pso_nik) > ($5, $6))
ORDER BY o.pso_division, o.pso_nik LIMIT $7`

// ListOverrides lists the overrides of one period and company, ascending (division, nik), with a keyset cursor. next is empty
// on the last page. A division outside the caller's scope is DIVISION_FORBIDDEN; with no division, RLS keeps the rows of the
// caller's divisions only.
func (s *Service) ListOverrides(ctx context.Context, f OverrideFilter) (out []Override, next string, err error) {
	if err = f.validate(); err != nil {
		return nil, "", err
	}
	limit := f.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	cDiv, cNik, err := splitCursor(f.Cursor)
	if err != nil {
		return nil, "", err
	}
	if f.Division != "" {
		err = run.InScope(ctx, f.CompanyID, f.Division)
	} else {
		err = inCompany(ctx, f.CompanyID)
	}
	if err != nil {
		return nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, overridesSQL, f.YYMM, f.CompanyID, f.Division, f.NIK, cDiv, cNik, limit+1)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
		for rows.Next() {
			var x Override
			if e = rows.Scan(&x.YYMM, &x.CompanyID, &x.Division, &x.NIK, &x.RuleID, &x.RuleName, &x.Action, &x.Amount, &x.Reason,
				&x.CreatedBy, &x.ApprovedBy); e != nil {
				return e
			}
			if x.Action != "AMOUNT" {
				x.Amount = ""
			}
			out = append(out, x)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, f.CompanyID, f.Division, auditEntityOverr, "overrides", min(len(out), limit))
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = last.Division + cursorSep + last.NIK
	}
	return out, next, nil
}
