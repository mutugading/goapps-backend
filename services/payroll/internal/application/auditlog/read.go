// Package auditlog is the read side of pyr_audit_log (D-104 (3), T155): a filtered, keyset-paged list. Read only and it never
// writes an audit row itself (reading the log must not make the log grow from itself). Scope is the caller's: RLS on
// pyr_audit_log (000016/000017) hides rows of divisions outside it. before/after are returned as stored (already masked by
// the audit allowlist when written, T033g1).
package auditlog

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

const (
	defaultLimit = 50
	maxLimit     = 200
	// DefaultRange is the window used when From is empty (7 days back from To).
	DefaultRange = 7 * 24 * time.Hour
	// MaxRange is the widest accepted From..To window (93 days).
	MaxRange = 93 * 24 * time.Hour
)

// Service reads the audit log.
type Service struct {
	DB  run.TxRunner
	Now func() time.Time // test seam; nil = time.Now
}

// NewService creates a Service.
func NewService(db run.TxRunner) *Service { return &Service{DB: db} }

// Filter filters List. CompanyID is required and must be in the caller's scope; empty strings mean no filter. From and To are
// RFC 3339 and inclusive: empty To = now, empty From = To minus 7 days. A window over 93 days or reversed is VALIDATION.
// Newest id first; Cursor is the id of the last row of the previous page.
type Filter struct {
	CompanyID int16
	Division  string
	Entity    string
	EntityKey string
	Action    string
	Actor     string
	From      string
	To        string
	Limit     int
	Cursor    string
}

// Entry is one pyr_audit_log row. Division/Entity/EntityKey/Before/After/IP are empty when NULL.
type Entry struct {
	ID        int64
	At        string // RFC 3339 UTC
	Actor     string
	Action    string
	Entity    string
	EntityKey string
	Division  string
	Before    string
	After     string
	IP        string
}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Window resolves From/To into the inclusive query window (defaults applied) and validates it.
func (s *Service) Window(from, to string) (time.Time, time.Time, error) {
	end := s.now()
	if to != "" {
		t, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return time.Time{}, time.Time{}, validation("to", "to harus RFC 3339")
		}
		end = t
	}
	start := end.Add(-DefaultRange)
	if from != "" {
		t, err := time.Parse(time.RFC3339, from)
		if err != nil {
			return time.Time{}, time.Time{}, validation("from", "from harus RFC 3339")
		}
		start = t
	}
	switch {
	case start.After(end):
		return time.Time{}, time.Time{}, validation("from", "from tidak boleh sesudah to")
	case end.Sub(start) > MaxRange:
		return time.Time{}, time.Time{}, validation("from", "rentang waktu maksimal 93 hari")
	}
	return start.UTC(), end.UTC(), nil
}

func readLimit(limit int) (int, error) {
	if limit < 0 || limit > maxLimit {
		return 0, validation("limit", "limit harus 0..200")
	}
	if limit == 0 {
		return defaultLimit, nil
	}
	return limit, nil
}

// idCursor parses a descending-id cursor (a positive id); empty = none (0).
func idCursor(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(c, 10, 64)
	if err != nil || v <= 0 {
		return 0, validation("cursor", "cursor tidak valid")
	}
	return v, nil
}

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

func (f Filter) validate() error {
	switch {
	case f.CompanyID <= 0:
		return validation("company_id", "company_id wajib diisi")
	case len(f.Division) > 30:
		return validation("division", "division terlalu panjang")
	case len(f.Entity) > 40:
		return validation("entity", "entity terlalu panjang")
	case len(f.EntityKey) > 200:
		return validation("entity_key", "entity_key terlalu panjang")
	case len(f.Action) > 40:
		return validation("action", "action terlalu panjang")
	case len(f.Actor) > 64:
		return validation("actor", "actor terlalu panjang")
	}
	return nil
}

const listSQL = `SELECT pal_id, pal_at, pal_actor, pal_action, COALESCE(pal_entity,''), COALESCE(pal_entity_key,''),
  COALESCE(pal_division::text,''), COALESCE(pal_before::text,''), COALESCE(pal_after::text,''), COALESCE(host(pal_ip),'')
FROM payroll.pyr_audit_log
WHERE pal_company_id = $1 AND ($2 = '' OR pal_division::text = $2) AND ($3 = '' OR pal_entity = $3)
  AND ($4 = '' OR pal_entity_key = $4) AND ($5 = '' OR pal_action = $5) AND ($6 = '' OR pal_actor = $6)
  AND pal_at >= $7 AND pal_at <= $8 AND ($9::bigint = 0 OR pal_id < $9)
ORDER BY pal_id DESC LIMIT $10`

// List returns the rows of one company in the caller's scope, newest id first, with a keyset cursor. next is empty on the
// last page. It writes no audit row.
func (s *Service) List(ctx context.Context, f Filter) (out []Entry, next string, err error) {
	limit, err := readLimit(f.Limit)
	if err != nil {
		return nil, "", err
	}
	if err = f.validate(); err != nil {
		return nil, "", err
	}
	from, to, err := s.Window(f.From, f.To)
	if err != nil {
		return nil, "", err
	}
	after, err := idCursor(f.Cursor)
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
		rows, e := tx.QueryContext(ctx, listSQL, f.CompanyID, f.Division, f.Entity, f.EntityKey, f.Action, f.Actor, from, to, after, limit+1)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cursor, error surfaces via Err()
		for rows.Next() {
			var x Entry
			var at time.Time
			if e = rows.Scan(&x.ID, &at, &x.Actor, &x.Action, &x.Entity, &x.EntityKey, &x.Division, &x.Before, &x.After, &x.IP); e != nil {
				return e
			}
			x.At = at.UTC().Format(time.RFC3339)
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		next = strconv.FormatInt(out[len(out)-1].ID, 10)
	}
	return out, next, nil
}
