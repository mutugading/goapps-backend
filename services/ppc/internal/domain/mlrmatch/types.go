// Package mlrmatch matches legacy MLR entries to plan items (PL005, PLD-03).
// While work orders still live in the MLR app, an MLR entry that runs on a
// machine (status 5) is the link between a plan item and its bobbin actuals.
package mlrmatch

import "time"

// Match status values (mes_match_status).
const (
	StatusMatched   = "MATCHED"
	StatusUnmatched = "UNMATCHED"
	StatusAmbiguous = "AMBIGUOUS"
	StatusPinned    = "PINNED"
)

// Rule values (mes_match_rule), set only when MATCHED.
const (
	RuleSOProduct    = "R1"
	RuleContinuation = "R2"
	RuleMachine      = "R3"
)

// Reason values (mes_match_reason), set only when UNMATCHED.
const (
	ReasonNoProduct    = "NO_PRODUCT"
	ReasonNoDemand     = "NO_DEMAND"
	ReasonDemandNoPlan = "DEMAND_NO_PLAN"
	ReasonNoPlan       = "NO_PLAN"
)

// Areas and MLR status relevant to matching.
const (
	AreaTXT       = "TXT"
	AreaSPG       = "SPG"
	StatusRunning = "5"
)

// Plan item fields the matcher reads. Kept as plain strings so this package
// stays independent of the planitem aggregate.
const (
	planTypeFGDelivery   = "FG_DELIVERY"
	planTypeIntermediate = "INTERMEDIATE"
	planTypeMTS          = "MTS"
	planStatusClosed     = "CLOSED"
)

// Entry is one MLR entry to evaluate. ProductID is the finance product resolved
// from (ItemCode, ShadeCode); MachineID / MachineGroupID come from the PPC
// machine master by (machine no, area) and are nil when the machine is unknown.
type Entry struct {
	SysID          string
	Area           string
	Date           time.Time
	SoNo           string
	ItemCode       string
	ShadeCode      string
	SysIDRef       string
	ProductID      *int64
	MachineID      *int64
	MachineGroupID *int64
}

// Prior is the stored match of an entry outside the evaluated batch, used by R2
// when a continuation refers to it.
type Prior struct {
	SysID      string
	SoNo       string
	ItemCode   string
	ShadeCode  string
	Status     string
	PlanItemID *int64
}

// PlanCandidate is a plan item the matcher may link to.
type PlanCandidate struct {
	ID                 int64
	Type               string
	Status             string
	DemandID           *int64
	ProductID          int64
	PreferredMachineID *int64
	MachineGroupID     *int64
	Month              string // YYYY-MM
	PlannedStart       *time.Time
	DurationDays       int
}

// Demand is the slice of a demand R1 needs.
type Demand struct {
	ID         int64
	ContractNo string
	ProductID  int64
}

// Result is the outcome for one entry. PlanItemID and Rule are set only for
// MATCHED; Reason only for UNMATCHED.
type Result struct {
	SysID      string
	Status     string
	PlanItemID *int64
	Rule       string
	Reason     string
	ProductID  *int64
}
