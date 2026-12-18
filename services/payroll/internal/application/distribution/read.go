package distribution

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Read side of the distribution outbox (D-99 (4)(5), T139): batch list, batch detail with the item count per status and
// the item list. Read only: no recount, no write except one DISTRIBUTION_VIEW audit row per call that holds the kind and
// the row count (no NIK, no address). Scope is the caller's (RLS on the batch, the item follows its batch): a batch
// outside it is NOT_FOUND, never FORBIDDEN, so its existence does not leak. Never selected: pdi_smtp_response,
// pdi_message_id, the attachment/content hashes. Addresses are masked and last_error is scrubbed of addresses.

const (
	readDefaultLimit = 50
	readMaxLimit     = 200
	auditView        = "DISTRIBUTION_VIEW"
)

// BatchFilter filters ListBatches. CompanyID is required and must be in the caller's scope; empty strings and YYMM 0 mean
// no filter. Newest id first; Cursor is the id of the last row of the previous page.
type BatchFilter struct {
	CompanyID int16
	Division  string
	DocType   string
	YYMM      int
	Status    string
	Limit     int
	Cursor    string
}

// Batch is one pyr_distribution_batch row (without the template/run ids).
type Batch struct {
	ID                int64
	CompanyID         int16
	Division, DocType string
	YYMM              int // 0 = none
	Status            string
	Total, Sent       int
	Failed, Blocked   int
	IsRevision        bool
	SupersedesID      int64 // 0 = none
	THREventID        int64 // 0 = none
	ScheduledAt       string
	CreatedBy         string
	CreatedAt         string
	FinishedAt        string
}

// BatchDetail is a batch with its item count per item status (absent status = 0).
type BatchDetail struct {
	Batch
	StatusCounts map[string]int
}

// ItemFilter filters ListItems of one batch; Status empty = all. Ascending item id; Cursor is the last id of the page.
type ItemFilter struct {
	BatchID int64
	Status  string
	Limit   int
	Cursor  string
}

// Item is one pyr_distribution_item row as it leaves the service: masked address, scrubbed last_error.
type Item struct {
	ID           int64
	NIK, Nama    string
	EmailMasked  string
	Status       string
	Attempts     int
	SentAt       string
	LastError    string
	ResendReason string
}

var (
	batchStatuses = []string{"", "DRAFT", "RUNNING", "DONE", "CANCELLED", "SUPERSEDED"}
	itemStatuses  = []string{"", "PENDING", "RENDERED", "QUEUED", "SENDING", "SENT", "FAILED", "FAILED_FINAL", "BOUNCED",
		"BLOCKED_NO_EMAIL", "BLOCKED_NO_PASSWORD", "EXCLUDED"}
)

func readValidation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func inList(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

func errBatchNotFound() error {
	return apperr.New(apperr.CodeNotFound, "batch distribusi tidak ditemukan", nil)
}

// readLimit validates and defaults the page size (0 = 50, max 200).
func readLimit(limit int) (int, error) {
	if limit < 0 || limit > readMaxLimit {
		return 0, readValidation("limit", "limit harus 0..200")
	}
	if limit == 0 {
		return readDefaultLimit, nil
	}
	return limit, nil
}

// readCursor parses a keyset cursor (a positive id); empty = none (0).
func readCursor(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(c, 10, 64)
	if err != nil || v <= 0 {
		return 0, readValidation("cursor", "cursor tidak valid")
	}
	return v, nil
}

// inCompany rejects a company in which the caller holds no scope at all (same rule as the GL lists).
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

func rfc3339(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339)
}

// viewAudit writes the DISTRIBUTION_VIEW row: the kind of read and the row count only.
func (s *Service) viewAudit(ctx context.Context, tx *sql.Tx, company int16, division string, batchID int64, kind string, rows int) error {
	key := ""
	if batchID > 0 {
		key = strconv.FormatInt(batchID, 10)
	}
	return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: company, Division: division, Action: auditView,
		Entity: auditEntity, EntityKey: key, After: map[string]any{"jenis": kind, "baris": rows}})
}

const batchCols = `pdb_id, pdb_company_id, pdb_division::text, pdb_doc_type, COALESCE(pdb_yymm,0), pdb_status, COALESCE(pdb_total,0),
  pdb_sent, pdb_failed, pdb_blocked, pdb_is_revision, COALESCE(pdb_supersedes_batch_id,0), COALESCE(pdb_thr_event_id,0),
  pdb_scheduled_at, created_by, created_at, pdb_finished_at`

const listBatchesSQL = `SELECT ` + batchCols + ` FROM payroll.pyr_distribution_batch
WHERE pdb_company_id = $1 AND ($2::bigint = 0 OR pdb_id < $2)
  AND ($3 = '' OR pdb_division::text = $3)
  AND ($4 = '' OR pdb_doc_type = $4)
  AND ($5::int = 0 OR pdb_yymm = $5::int)
  AND ($6 = '' OR pdb_status = $6)
ORDER BY pdb_id DESC LIMIT $7`

const getBatchSQL = `SELECT ` + batchCols + ` FROM payroll.pyr_distribution_batch WHERE pdb_id = $1`

type rowScanner interface{ Scan(dest ...any) error }

func scanBatch(r rowScanner) (Batch, error) {
	var b Batch
	var sched, fin sql.NullTime
	var created time.Time
	if err := r.Scan(&b.ID, &b.CompanyID, &b.Division, &b.DocType, &b.YYMM, &b.Status, &b.Total, &b.Sent, &b.Failed, &b.Blocked,
		&b.IsRevision, &b.SupersedesID, &b.THREventID, &sched, &b.CreatedBy, &created, &fin); err != nil {
		return Batch{}, err
	}
	b.ScheduledAt, b.FinishedAt = rfc3339(sched), rfc3339(fin)
	b.CreatedAt = created.UTC().Format(time.RFC3339)
	return b, nil
}

// validateBatchFilter validates a BatchFilter in the original order (limit, shape, cursor) and returns the page size and
// the keyset cursor.
func validateBatchFilter(f BatchFilter) (limit int, after int64, err error) {
	limit, err = readLimit(f.Limit)
	if err != nil {
		return 0, 0, err
	}
	switch {
	case f.CompanyID <= 0:
		return 0, 0, readValidation("company_id", "company_id wajib diisi")
	case !inList(f.Status, batchStatuses):
		return 0, 0, readValidation("status", "status tidak valid")
	case f.YYMM < 0 || f.YYMM > 999912:
		return 0, 0, readValidation("yymm", "yymm tidak valid")
	case len(f.Division) > 30 || len(f.DocType) > 15:
		return 0, 0, readValidation("division", "division/doc_type terlalu panjang")
	}
	after, err = readCursor(f.Cursor)
	if err != nil {
		return 0, 0, err
	}
	return limit, after, nil
}

// checkBatchScope requires the division scope when a division filter is given, else any scope in the company.
func checkBatchScope(ctx context.Context, f BatchFilter) error {
	if f.Division != "" {
		return inDivision(ctx, f.CompanyID, f.Division)
	}
	return inCompany(ctx, f.CompanyID)
}

// scanBatches reads all rows of a batch query.
func scanBatches(rows *sql.Rows) ([]Batch, error) {
	var out []Batch
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// pageNext trims the limit+1 probe row off a page and returns the cursor (last kept id) when more rows exist.
func pageNext[T any](out []T, limit int, id func(T) int64) ([]T, string) {
	if len(out) <= limit {
		return out, ""
	}
	out = out[:limit]
	return out, strconv.FormatInt(id(out[len(out)-1]), 10)
}

// ListBatches lists the batches of a company in the caller's scope, newest first, with a keyset cursor. next is empty on
// the last page.
func (s *Service) ListBatches(ctx context.Context, f BatchFilter) (out []Batch, next string, err error) {
	limit, after, err := validateBatchFilter(f)
	if err != nil {
		return nil, "", err
	}
	if err = checkBatchScope(ctx, f); err != nil {
		return nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, snapshot(), func(tx *sql.Tx) error {
		rows, e := tx.QueryContext(ctx, listBatchesSQL, f.CompanyID, after, f.Division, f.DocType, f.YYMM, f.Status, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		if out, e = scanBatches(rows); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, f.CompanyID, f.Division, 0, "batches", min(len(out), limit))
	})
	if err != nil {
		return nil, "", err
	}
	out, next = pageNext(out, limit, func(b Batch) int64 { return b.ID })
	return out, next, nil
}

// inDivision checks company:division against the caller's scope.
func inDivision(ctx context.Context, companyID int16, division string) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID && sc.Division() == division {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, division)
}

// loadBatch reads one batch inside tx; RLS hides a batch outside the caller's scope, which is NOT_FOUND.
func loadBatch(ctx context.Context, tx *sql.Tx, id int64) (Batch, error) {
	b, err := scanBatch(tx.QueryRowContext(ctx, getBatchSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Batch{}, errBatchNotFound()
	}
	return b, err
}

// GetBatch returns one batch and its item count per status (GROUP BY, nothing is recounted or written back).
func (s *Service) GetBatch(ctx context.Context, id int64) (BatchDetail, error) {
	var d BatchDetail
	if id <= 0 {
		return d, readValidation("id", "id wajib diisi")
	}
	err := s.DB.ScopedTxOpts(ctx, snapshot(), func(tx *sql.Tx) error {
		b, e := loadBatch(ctx, tx, id)
		if e != nil {
			return e
		}
		d = BatchDetail{Batch: b, StatusCounts: map[string]int{}}
		rows, e := tx.QueryContext(ctx, `SELECT pdi_status, count(*) FROM payroll.pyr_distribution_item WHERE pdi_batch_id = $1 GROUP BY pdi_status`, id)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			var st string
			var n int
			if e = rows.Scan(&st, &n); e != nil {
				return e
			}
			d.StatusCounts[st] = n
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, b.CompanyID, b.Division, id, "batch", 1)
	})
	if err != nil {
		return BatchDetail{}, err
	}
	return d, nil
}

const listItemsSQL = `SELECT i.pdi_id, i.pdi_nik, COALESCE(e.pe_nama,''), COALESCE(i.pdi_email_to,''), i.pdi_status, i.pdi_attempts,
  i.pdi_sent_at, COALESCE(i.pdi_last_error,''), COALESCE(i.pdi_resend_reason,'')
FROM payroll.pyr_distribution_item i LEFT JOIN payroll.pyr_employee e ON e.pe_id = i.pdi_employee_id
WHERE i.pdi_batch_id = $1 AND i.pdi_id > $2 AND ($3 = '' OR i.pdi_status = $3)
ORDER BY i.pdi_id LIMIT $4`

// validateItemFilter validates an ItemFilter in the original order (limit, shape, cursor).
func validateItemFilter(f ItemFilter) (limit int, after int64, err error) {
	limit, err = readLimit(f.Limit)
	if err != nil {
		return 0, 0, err
	}
	switch {
	case f.BatchID <= 0:
		return 0, 0, readValidation("id", "id wajib diisi")
	case !inList(f.Status, itemStatuses):
		return 0, 0, readValidation("status", "status tidak valid")
	}
	after, err = readCursor(f.Cursor)
	if err != nil {
		return 0, 0, err
	}
	return limit, after, nil
}

// scanItem reads one item row, masking the address and scrubbing last_error.
func scanItem(rows *sql.Rows) (Item, error) {
	var it Item
	var email string
	var sent sql.NullTime
	if err := rows.Scan(&it.ID, &it.NIK, &it.Nama, &email, &it.Status, &it.Attempts, &sent, &it.LastError, &it.ResendReason); err != nil {
		return Item{}, err
	}
	if email != "" {
		it.EmailMasked = MaskEmail(email)
	}
	it.SentAt = rfc3339(sent)
	it.LastError = scrub(it.LastError)
	return it, nil
}

// scanItems reads all rows of an item query.
func scanItems(rows *sql.Rows) ([]Item, error) {
	var out []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListItems lists the items of one batch (ascending id, keyset cursor). next is empty on the last page.
func (s *Service) ListItems(ctx context.Context, f ItemFilter) (out []Item, next string, err error) {
	limit, after, err := validateItemFilter(f)
	if err != nil {
		return nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, snapshot(), func(tx *sql.Tx) error {
		b, e := loadBatch(ctx, tx, f.BatchID)
		if e != nil {
			return e
		}
		rows, e := tx.QueryContext(ctx, listItemsSQL, f.BatchID, after, f.Status, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		if out, e = scanItems(rows); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, b.CompanyID, b.Division, f.BatchID, "items", min(len(out), limit))
	})
	if err != nil {
		return nil, "", err
	}
	out, next = pageNext(out, limit, func(it Item) int64 { return it.ID })
	return out, next, nil
}
