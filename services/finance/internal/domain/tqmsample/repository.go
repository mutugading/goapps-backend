package tqmsample

import "context"

// ListFilter is the request list input. Zero values mean "no filter".
type ListFilter struct {
	Page         int
	PageSize     int
	Search       string
	Type         Type
	Status       Status
	CustomerCode string
	DateFrom     string // YYYY-MM-DD inclusive
	DateTo       string // YYYY-MM-DD inclusive
	SortBy       string
	SortOrder    string
}

// Normalize clamps page to >= 1 and page size to 1..100 (default 20).
func (f *ListFilter) Normalize() { normalizePage(&f.Page, &f.PageSize) }

func normalizePage(page, size *int) {
	if *page < 1 {
		*page = 1
	}
	switch {
	case *size < 1:
		*size = 20
	case *size > 100:
		*size = 100
	}
}

// LabFilter is the lab trial list input. Zero values mean "no filter".
type LabFilter struct {
	Page       int
	PageSize   int
	Status     TrialStatus
	SupplierID int64
	Search     string
	// InternalOnly limits the list to internal-supplier trials (LAB-only users, Decision 1).
	InternalOnly bool
}

// Normalize clamps page to >= 1 and page size to 1..100 (default 20).
func (f *LabFilter) Normalize() { normalizePage(&f.Page, &f.PageSize) }

// Repository persists requests. Reads outside InTx never lock.
type Repository interface {
	// InTx runs fn in one transaction; an fn error rolls everything back.
	InTx(ctx context.Context, fn func(tx TxRepository) error) error
	// GetByID returns the request with its detail, or ErrNotFound.
	GetByID(ctx context.Context, id int64) (*Request, error)
	// List returns a page of request headers (detail not loaded) and the total.
	List(ctx context.Context, f ListFilter) ([]*Request, int64, error)
	// ListHistory returns the history of a request, oldest first.
	ListHistory(ctx context.Context, requestID int64) ([]HistoryEntry, error)
	// ShadeExists reports whether cost_erp_shade has this id.
	ShadeExists(ctx context.Context, id int64) (bool, error)
	// ListTrials returns a page of trial headers (variants not loaded) and the total, newest first.
	ListTrials(ctx context.Context, f LabFilter) ([]*LabTrial, int64, error)
	// TrialsByRequest returns every trial of a request with its variants, oldest first.
	TrialsByRequest(ctx context.Context, requestID int64) ([]*LabTrial, error)
	// VariantByID returns a variant and the request id of its trial, or ErrLabNotFound.
	VariantByID(ctx context.Context, id int64) (*LabVariant, int64, error)
}

// TxRepository is the repository bound to one transaction.
type TxRepository interface {
	// GetForUpdate loads the request with its detail and locks its row (SELECT ... FOR UPDATE).
	GetForUpdate(ctx context.Context, id int64) (*Request, error)
	// NextNo bumps and returns the counter for (kind, year) (TQ-03, rolls back with the tx).
	NextNo(ctx context.Context, kind string, year int) (int, error)
	// Save inserts (ID == 0, ID is set) or updates the request and replaces its detail.
	Save(ctx context.Context, r *Request) error
	// AddHistory appends a history row.
	AddHistory(ctx context.Context, h HistoryEntry) error
	// GetTrialForUpdate loads the trial with its variants, or ErrLabNotFound. It
	// locks the owning request row first, then the trial row: the same order as
	// GetForUpdate followed by OpenTrial, so the two paths cannot deadlock.
	GetTrialForUpdate(ctx context.Context, trialID int64) (*LabTrial, error)
	// OpenTrial locks and returns the request's SENT/ACCEPTED trial, or nil when none.
	OpenTrial(ctx context.Context, requestID int64) (*LabTrial, error)
	// SaveTrial inserts (ID == 0, ID is set) or updates the trial and replaces
	// its variants: id > 0 is kept, id 0 is added, the rest is deleted.
	SaveTrial(ctx context.Context, t *LabTrial) error
}
