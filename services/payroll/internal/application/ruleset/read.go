// Package ruleset is the read side of the rule set tables (D-103 (3), T148): the list of rule sets and one rule set with
// its constants and component formulas. Read only: clone, edit and activate wait for G1.
package ruleset

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// One RULESET_VIEW audit row per call: the kind of read and the row counts only. Scope is the caller's: a company in which
// the caller holds no scope is refused up front, a division outside the scope too (RLS hides the division rows anyway, the
// explicit check keeps the answer a clear DIVISION_FORBIDDEN instead of a silently partial rule set). A missing rule set
// is NOT_FOUND.

const (
	auditView   = "RULESET_VIEW"
	auditEntity = "pyr_rule_set"
)

// Service reads rule sets.
type Service struct {
	DB    run.TxRunner
	Audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{DB: db, Audit: w} }

// RuleSet is one pyr_rule_set row. EffectiveFrom is YYMM; ApprovedBy/ApprovedAt are empty when not approved.
type RuleSet struct {
	ID            int
	Name          string
	EffectiveFrom int
	LegacyCompat  bool
	Status        string
	ApprovedBy    string
	ApprovedAt    string // RFC 3339
}

// Constant is one pyr_rule_constant row. Value is the stored decimal as text (never a float). Division "" = all divisions.
// Effective: see MarkEffective.
type Constant struct {
	Key       string
	Value     string
	Division  string
	Effective bool
}

// Component is one pyr_rule_component row joined with pyr_component_master. ParamsJSON is the canonical JSON object
// (compact, keys sorted, numbers as stored).
type Component struct {
	Type       string
	ID         int
	Name       string
	Division   string
	Formula    string
	ParamsJSON string
	RemarkTpl  string
	Effective  bool
}

// Detail is a rule set with its constants and components.
type Detail struct {
	RuleSet    RuleSet
	Constants  []Constant
	Components []Component
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// inCompany rejects a company in which the caller holds no scope at all.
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

func (s *Service) viewAudit(ctx context.Context, tx *sql.Tx, company int16, division string, id int, kind string, rows int) error {
	key := ""
	if id > 0 {
		key = strconv.Itoa(id)
	}
	return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: company, Division: division, Action: auditView,
		Entity: auditEntity, EntityKey: key, After: map[string]any{"jenis": kind, "baris": rows}})
}

const listSQL = `SELECT prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status, COALESCE(approved_by,''), approved_at
FROM payroll.pyr_rule_set ORDER BY prs_id DESC`

const getSQL = `SELECT prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status, COALESCE(approved_by,''), approved_at
FROM payroll.pyr_rule_set WHERE prs_id = $1`

func scanRuleSet(r interface{ Scan(dest ...any) error }) (RuleSet, error) {
	var rs RuleSet
	var at sql.NullTime
	if err := r.Scan(&rs.ID, &rs.Name, &rs.EffectiveFrom, &rs.LegacyCompat, &rs.Status, &rs.ApprovedBy, &at); err != nil {
		return RuleSet{}, err
	}
	if at.Valid {
		rs.ApprovedAt = at.Time.UTC().Format(time.RFC3339)
	}
	return rs, nil
}

// ListRuleSets lists every rule set, newest id first. Rule sets are not company-owned; the company only has to be one the
// caller holds a scope in (the constants of a company are read with GetRuleSet).
func (s *Service) ListRuleSets(ctx context.Context, companyID int16) ([]RuleSet, error) {
	if companyID <= 0 {
		return nil, validation("company_id", "company_id wajib diisi")
	}
	if err := inCompany(ctx, companyID); err != nil {
		return nil, err
	}
	var out []RuleSet
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = nil
		rows, e := tx.QueryContext(ctx, listSQL)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			rs, e := scanRuleSet(rows)
			if e != nil {
				return e
			}
			out = append(out, rs)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, companyID, "", 0, "list", len(out))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

const constantsSQL = `SELECT prc_key, prc_value::text, COALESCE(prc_division::text,'') FROM payroll.pyr_rule_constant
WHERE prc_rule_set_id = $1 AND prc_company_id = $2 AND ($3 = '' OR prc_division IS NULL OR prc_division::text = $3)
ORDER BY prc_key, prc_division NULLS FIRST`

const componentsSQL = `SELECT c.prcp_type::text, c.prcp_id, COALESCE(m.pcm_name,''), COALESCE(c.prcp_division::text,''), c.prcp_formula,
  c.prcp_params::text, COALESCE(c.prcp_remark_tpl,'')
FROM payroll.pyr_rule_component c LEFT JOIN payroll.pyr_component_master m ON m.pcm_type = c.prcp_type AND m.pcm_id = c.prcp_id
WHERE c.prcp_rule_set_id = $1 AND c.prcp_company_id = $2 AND ($3 = '' OR c.prcp_division IS NULL OR c.prcp_division::text = $3)
ORDER BY c.prcp_type, c.prcp_id, c.prcp_division NULLS FIRST`

// GetRuleSet returns one rule set with its constants and components for a company. division "" = the rows of every
// division (all marked effective); a division = that division's rows and the all-divisions rows, marked by what the run
// loader picks (the division row wins over the all-divisions row of the same key). An unknown id is NOT_FOUND.
func (s *Service) GetRuleSet(ctx context.Context, id int, companyID int16, division string) (Detail, error) {
	switch {
	case id <= 0:
		return Detail{}, validation("id", "id wajib diisi")
	case companyID <= 0:
		return Detail{}, validation("company_id", "company_id wajib diisi")
	case len(division) > 30:
		return Detail{}, validation("division", "division terlalu panjang")
	}
	var err error
	if division != "" {
		err = run.InScope(ctx, companyID, division)
	} else {
		err = inCompany(ctx, companyID)
	}
	if err != nil {
		return Detail{}, err
	}
	var d Detail
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		d = Detail{}
		rs, e := scanRuleSet(tx.QueryRowContext(ctx, getSQL, id))
		if errors.Is(e, sql.ErrNoRows) {
			return apperr.New(apperr.CodeNotFound, "rule set tidak ditemukan", nil)
		}
		if e != nil {
			return e
		}
		d.RuleSet = rs
		if d.Constants, e = loadConstants(ctx, tx, id, companyID, division); e != nil {
			return e
		}
		if d.Components, e = loadComponents(ctx, tx, id, companyID, division); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, companyID, division, id, "detail", len(d.Constants)+len(d.Components))
	})
	if err != nil {
		return Detail{}, err
	}
	MarkEffective(d.Constants, d.Components, division)
	return d, nil
}

func loadConstants(ctx context.Context, tx *sql.Tx, id int, companyID int16, division string) ([]Constant, error) {
	rows, err := tx.QueryContext(ctx, constantsSQL, id, companyID, division)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var out []Constant
	for rows.Next() {
		var c Constant
		if err = rows.Scan(&c.Key, &c.Value, &c.Division); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func loadComponents(ctx context.Context, tx *sql.Tx, id int, companyID int16, division string) ([]Component, error) {
	rows, err := tx.QueryContext(ctx, componentsSQL, id, companyID, division)
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	var out []Component
	for rows.Next() {
		var c Component
		var params string
		if err = rows.Scan(&c.Type, &c.ID, &c.Name, &c.Division, &c.Formula, &params, &c.RemarkTpl); err != nil {
			return nil, err
		}
		if c.ParamsJSON, err = CanonicalJSON(params); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkEffective sets Effective on every row. Without a division all rows are effective. With a division, a row of that
// division is effective and an all-divisions row is effective unless the same key (constant key / component type+id)
// also has a row for that division: the loader's "division row wins" rule (ruleset_loader.go), no second source.
func MarkEffective(cs []Constant, ps []Component, division string) {
	if division == "" {
		for i := range cs {
			cs[i].Effective = true
		}
		for i := range ps {
			ps[i].Effective = true
		}
		return
	}
	overridden := map[string]bool{}
	for _, c := range cs {
		if c.Division == division {
			overridden[c.Key] = true
		}
	}
	for i := range cs {
		cs[i].Effective = cs[i].Division == division || (cs[i].Division == "" && !overridden[cs[i].Key])
	}
	overriddenP := map[string]bool{}
	pkey := func(c Component) string { return c.Type + "/" + strconv.Itoa(c.ID) }
	for _, c := range ps {
		if c.Division == division {
			overriddenP[pkey(c)] = true
		}
	}
	for i := range ps {
		ps[i].Effective = ps[i].Division == division || (ps[i].Division == "" && !overriddenP[pkey(ps[i])])
	}
}

// CanonicalJSON re-encodes a JSON value compactly with sorted object keys. Numbers keep their literal text (json.Number),
// so nothing passes through a float.
func CanonicalJSON(in string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(in)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	if dec.More() {
		return "", errors.New("trailing data after JSON value")
	}
	out, err := json.Marshal(v) // map keys are sorted by encoding/json
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func closeRows(r *sql.Rows) { _ = r.Close() } //nolint:errcheck // read-only cursor, error surfaces via Err()
