package kyp

import "context"

// ListFilter is the shared pagination/search/sort input of the master lists.
type ListFilter struct {
	Search    string
	IsActive  *bool
	Page      int
	PageSize  int
	SortBy    string // "code", "name", "sort_order", "created_at"
	SortOrder string // "asc", "desc"
}

// Normalize applies paging defaults (page >= 1, page size 1..100, default size 10).
func (f *ListFilter) Normalize() {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 {
		f.PageSize = 10
	}
	if f.PageSize > 100 {
		f.PageSize = 100
	}
}

// Offset returns the SQL offset.
func (f ListFilter) Offset() int { return (f.Page - 1) * f.PageSize }

// ProcessTypeRepository persists process types and their parameter template.
type ProcessTypeRepository interface {
	// Create inserts the type and its template in one transaction; ErrAlreadyExists on a duplicate code.
	Create(ctx context.Context, p *ProcessType) error
	GetByID(ctx context.Context, id int64) (*ProcessType, error)
	List(ctx context.Context, f ListFilter) ([]*ProcessType, int64, error)
	// Update persists name, sort order, active flag and, when replaceParams, the whole template (one tx).
	Update(ctx context.Context, p *ProcessType, replaceParams bool) error
}

// ClassificationRepository persists classifications.
type ClassificationRepository interface {
	Create(ctx context.Context, c *Classification) error
	GetByID(ctx context.Context, id int64) (*Classification, error)
	List(ctx context.Context, f ListFilter) ([]*Classification, int64, error)
	Update(ctx context.Context, c *Classification) error
}

// MaterialTypeRepository persists material types.
type MaterialTypeRepository interface {
	Create(ctx context.Context, m *MaterialType) error
	GetByID(ctx context.Context, id int64) (*MaterialType, error)
	List(ctx context.Context, f ListFilter) ([]*MaterialType, int64, error)
	Update(ctx context.Context, m *MaterialType) error
}

// DocumentRepository persists KYP heads and revisions (K004; lifecycle in K005).
type DocumentRepository interface {
	// Create inserts the head and its empty DRAFT revision 0 in one transaction;
	// ErrKypNameExists on a duplicate (case-insensitive) name.
	Create(ctx context.Context, name string, header Header, actor string) (*Document, error)
	// List returns a page of KYPs with their newest revision summary (PRD F2.5).
	List(ctx context.Context, f DocumentFilter) ([]*Document, int64, error)
	// Get returns one KYP and its revision history, newest first; ErrKypNotFound.
	Get(ctx context.Context, kypID int64) (*Document, []RevisionSummary, error)
	// GetRevision returns the full content of one revision; ErrRevisionNotFound.
	// Machines of a step are ordered by machine code.
	GetRevision(ctx context.Context, kypID int64, revNo int32) (*Revision, error)
	// SaveDraft replaces the whole content of a DRAFT revision in one transaction
	// (KD-03) under a row lock on kyp_head and returns the revision read back in that
	// transaction. The content must be normalized (Content.Normalize).
	// ErrKypNotFound, ErrRevisionNotFound, ErrRevisionNotDraft, ErrUnknownMasterCode.
	SaveDraft(ctx context.Context, kypID int64, revNo int32, c Content, actor string) (*Revision, error)
}
