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
	"fmt"
	"strings"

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

func invalid(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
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
