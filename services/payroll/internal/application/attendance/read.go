// Package attendance is the read side of the attendance snapshots (D-103 (4), T149): the snapshot list, one snapshot with
// its row counts and the rows. Read only: snapshots are never modified here; sync and snapshot creation wait for G1.
package attendance

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// One ATT_SNAPSHOT_VIEW audit row per call: the kind of read and the row count only, never a NIK, a name or a filter value.
// Scope is the caller's: RLS on pyr_att_snapshot (the rows follow their snapshot, 000017) hides what is outside it, so a
// snapshot outside the scope is NOT_FOUND, never FORBIDDEN, and its existence does not leak.

const (
	defaultLimit = 50
	maxLimit     = 200
	auditView    = "ATT_SNAPSHOT_VIEW"
	auditEntity  = "pyr_att_snapshot"

	// SourceLegacy marks a snapshot written by the historic ETL (source_batch_ids = '{}').
	SourceLegacy = "LEGACY"
	// SourceSync marks a snapshot built from staging (any other source_batch_ids).
	SourceSync = "SYNC"
)

// Service reads attendance snapshots.
type Service struct {
	DB    run.TxRunner
	Audit audit.Writer
}

// NewService creates a Service.
func NewService(db run.TxRunner, w audit.Writer) *Service { return &Service{DB: db, Audit: w} }

// SnapshotFilter filters ListSnapshots. CompanyID is required and must be in the caller's scope; Division "" and YYMM 0 mean
// no filter. Newest id first; Cursor is the id of the last snapshot of the previous page.
type SnapshotFilter struct {
	CompanyID int16
	Division  string
	YYMM      int
	Limit     int
	Cursor    string
}

// Snapshot is one pyr_att_snapshot row with its row count per kind (absent kind = 0) and the runs that use it, newest first.
type Snapshot struct {
	ID        int64
	CompanyID int16
	YYMM      int
	Division  string
	Source    string
	RowCounts map[string]int
	Locked    bool
	Checksum  string
	CreatedBy string
	CreatedAt string // RFC 3339
	RunIDs    []int64
}

// RowFilter filters ListRows of one snapshot. Kind "" = all kinds; NIK "" = all (exact match otherwise). Ascending kind, NIK;
// Cursor is the "KIND:NIK" of the last row of the previous page.
type RowFilter struct {
	ID     int64
	Kind   string
	NIK    string
	Limit  int
	Cursor string
}

// Row is one pyr_att_snapshot_row. Data is pasr_data as column -> string (numbers as stored, null = "", an object as
// canonical JSON). PremiFail/BerasFail are nil when not derived.
type Row struct {
	Kind      string
	NIK       string
	Nama      string
	Data      map[string]string
	PremiFail *int
	BerasFail *int
}

var kinds = []string{"", "REKAP", "ADD", "SCH"}

func validation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

func errNotFound() error {
	return apperr.New(apperr.CodeNotFound, "snapshot absensi tidak ditemukan", nil)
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

// rowCursor parses "KIND:NIK"; empty = from the start.
func rowCursor(c string) (kind, nik string, err error) {
	if c == "" {
		return "", "", nil
	}
	kind, nik, found := strings.Cut(c, ":")
	if !found || nik == "" || !inKinds(kind) || kind == "" || len(nik) > 15 {
		return "", "", validation("cursor", "cursor tidak valid")
	}
	return kind, nik, nil
}

func inKinds(k string) bool {
	for _, x := range kinds {
		if k == x {
			return true
		}
	}
	return false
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

func (s *Service) viewAudit(ctx context.Context, tx *sql.Tx, company int16, division string, id int64, kind string, rows int) error {
	key := ""
	if id > 0 {
		key = strconv.FormatInt(id, 10)
	}
	return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: company, Division: division, Action: auditView,
		Entity: auditEntity, EntityKey: key, After: map[string]any{"jenis": kind, "baris": rows}})
}

const snapshotCols = `s.pas_snapshot_id, s.pas_company_id, s.pas_yymm, s.pas_division::text, s.pas_source_batch_ids = '{}', s.pas_locked,
  s.pas_checksum, COALESCE(s.created_by,''), s.created_at,
  (SELECT COALESCE(jsonb_object_agg(c.k, c.n), '{}') FROM (SELECT r.pasr_kind k, count(*) n FROM payroll.pyr_att_snapshot_row r
     WHERE r.pasr_snapshot_id = s.pas_snapshot_id GROUP BY r.pasr_kind) c)::text,
  (SELECT COALESCE(jsonb_agg(p.pr_id ORDER BY p.pr_id DESC), '[]') FROM payroll.pyr_run p WHERE p.pr_snapshot_id = s.pas_snapshot_id)::text`

const listSQL = `SELECT ` + snapshotCols + `
FROM payroll.pyr_att_snapshot s
WHERE s.pas_company_id = $1 AND ($2 = '' OR s.pas_division::text = $2) AND ($3 = 0 OR s.pas_yymm = $3) AND ($4 = 0 OR s.pas_snapshot_id < $4)
ORDER BY s.pas_snapshot_id DESC LIMIT $5`

const getSQL = `SELECT ` + snapshotCols + ` FROM payroll.pyr_att_snapshot s WHERE s.pas_snapshot_id = $1`

func scanSnapshot(r interface{ Scan(dest ...any) error }) (Snapshot, error) {
	var sn Snapshot
	var legacy bool
	var at time.Time
	var counts, runs string
	if err := r.Scan(&sn.ID, &sn.CompanyID, &sn.YYMM, &sn.Division, &legacy, &sn.Locked, &sn.Checksum, &sn.CreatedBy, &at, &counts, &runs); err != nil {
		return Snapshot{}, err
	}
	sn.Source = SourceSync
	if legacy {
		sn.Source = SourceLegacy
	}
	sn.CreatedAt = at.UTC().Format(time.RFC3339)
	if err := json.Unmarshal([]byte(counts), &sn.RowCounts); err != nil {
		return Snapshot{}, err
	}
	if err := json.Unmarshal([]byte(runs), &sn.RunIDs); err != nil {
		return Snapshot{}, err
	}
	return sn, nil
}

// ListSnapshots lists the snapshots of a company in the caller's scope, newest id first, with a keyset cursor. next is empty
// on the last page.
func (s *Service) ListSnapshots(ctx context.Context, f SnapshotFilter) (out []Snapshot, next string, err error) {
	limit, err := readLimit(f.Limit)
	if err != nil {
		return nil, "", err
	}
	switch {
	case f.CompanyID <= 0:
		return nil, "", validation("company_id", "company_id wajib diisi")
	case f.YYMM < 0 || f.YYMM > 999912:
		return nil, "", validation("yymm", "yymm tidak valid")
	case len(f.Division) > 30:
		return nil, "", validation("division", "division terlalu panjang")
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
		rows, e := tx.QueryContext(ctx, listSQL, f.CompanyID, f.Division, f.YYMM, after, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			sn, e := scanSnapshot(rows)
			if e != nil {
				return e
			}
			out = append(out, sn)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, f.CompanyID, f.Division, 0, "list", min(len(out), limit))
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

// loadSnapshot reads one snapshot inside tx; RLS hides one outside the caller's scope, which is NOT_FOUND.
func loadSnapshot(ctx context.Context, tx *sql.Tx, id int64) (Snapshot, error) {
	sn, err := scanSnapshot(tx.QueryRowContext(ctx, getSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, errNotFound()
	}
	return sn, err
}

// GetSnapshot returns one snapshot with its row count per kind and the runs that use it.
func (s *Service) GetSnapshot(ctx context.Context, id int64) (Snapshot, error) {
	if id <= 0 {
		return Snapshot{}, validation("id", "id wajib diisi")
	}
	var sn Snapshot
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		var e error
		if sn, e = loadSnapshot(ctx, tx, id); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, sn.CompanyID, sn.Division, id, "detail", 1)
	})
	if err != nil {
		return Snapshot{}, err
	}
	return sn, nil
}

// The name comes from the employee master of the snapshot's own company and division (PK company, NIK, division); a NIK
// no longer in the master has an empty name. RLS applies to both tables.
const rowsSQL = `SELECT r.pasr_kind, r.pasr_nik, COALESCE(e.pe_nama,''), r.pasr_data::text, r.pasr_premi_fail, r.pasr_beras_fail
FROM payroll.pyr_att_snapshot_row r
LEFT JOIN payroll.pyr_employee e ON e.pe_company_id = $6 AND e.pe_division::text = $7 AND e.pe_nik = r.pasr_nik
WHERE r.pasr_snapshot_id = $1 AND ($2 = '' OR r.pasr_kind = $2) AND ($3 = '' OR r.pasr_nik = $3)
  AND ($4::text = '' OR (r.pasr_kind, r.pasr_nik) > ($4::text, $5::text))
ORDER BY r.pasr_kind, r.pasr_nik LIMIT $8`

// ListRows lists the rows of one snapshot (ascending kind, NIK; keyset cursor). next is empty on the last page.
func (s *Service) ListRows(ctx context.Context, f RowFilter) (out []Row, next string, err error) {
	limit, err := readLimit(f.Limit)
	if err != nil {
		return nil, "", err
	}
	switch {
	case f.ID <= 0:
		return nil, "", validation("id", "id wajib diisi")
	case !inKinds(f.Kind):
		return nil, "", validation("kind", "kind tidak valid")
	case len(f.NIK) > 15:
		return nil, "", validation("nik", "nik terlalu panjang")
	}
	ck, cn, err := rowCursor(f.Cursor)
	if err != nil {
		return nil, "", err
	}
	err = s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = nil
		sn, e := loadSnapshot(ctx, tx, f.ID)
		if e != nil {
			return e
		}
		rows, e := tx.QueryContext(ctx, rowsSQL, f.ID, f.Kind, f.NIK, ck, cn, sn.CompanyID, sn.Division, limit+1)
		if e != nil {
			return e
		}
		defer closeRows(rows)
		for rows.Next() {
			r, e := scanRow(rows)
			if e != nil {
				return e
			}
			out = append(out, r)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, sn.CompanyID, sn.Division, f.ID, "rows", min(len(out), limit))
	})
	if err != nil {
		return nil, "", err
	}
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = last.Kind + ":" + last.NIK
	}
	return out, next, nil
}

func scanRow(rows *sql.Rows) (Row, error) {
	var r Row
	var data string
	var premi, beras sql.NullInt64
	if err := rows.Scan(&r.Kind, &r.NIK, &r.Nama, &data, &premi, &beras); err != nil {
		return Row{}, err
	}
	var err error
	if r.Data, err = DataMap(data); err != nil {
		return Row{}, err
	}
	if premi.Valid {
		v := int(premi.Int64)
		r.PremiFail = &v
	}
	if beras.Valid {
		v := int(beras.Int64)
		r.BerasFail = &v
	}
	return r, nil
}

// DataMap turns the pasr_data JSON object into column -> string. Numbers keep their literal text (json.Number, never a
// float), null becomes "", a nested value (SCHEDULES) becomes compact JSON with sorted keys.
func DataMap(in string) (map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(in)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			out[k] = ""
		case string:
			out[k] = x
		case json.Number:
			out[k] = x.String()
		case bool:
			out[k] = strconv.FormatBool(x)
		default:
			b, err := json.Marshal(x)
			if err != nil {
				return nil, err
			}
			out[k] = string(b)
		}
	}
	return out, nil
}

func closeRows(r *sql.Rows) { _ = r.Close() } //nolint:errcheck // read-only cursor, error surfaces via Err()
