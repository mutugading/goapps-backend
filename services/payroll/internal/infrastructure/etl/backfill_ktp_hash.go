package etl

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/rs/zerolog/log"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// ActionBackfillKTPHash is the pyr_audit_log action of one backfill run (payroll_etl only inserts ETL_* actions).
const ActionBackfillKTPHash = "ETL_BACKFILL_KTP_HASH"

const defaultBackfillBatch = 500

// BackfillKTPOptions configures BackfillKTPHash. Apply=false is a dry run: it classifies and counts, writes nothing.
type BackfillKTPOptions struct {
	CompanyID int16
	Apply     bool
	BatchSize int    // rows per write transaction; 0 = defaultBackfillBatch
	EncKey    string // PAYROLL_PII_KEY (bind parameter only, D-17)
	HMACKey   string // PAYROLL_PII_HMAC_KEY
}

// BackfillKTPReport holds counts only (never a KTP, a hash or a key).
type BackfillKTPReport struct {
	Total      int  // employees with a pe_ktp_enc
	ToFill     int  // valid KTP whose pe_ktp_hash is NULL: written with Apply, counted only in a dry run
	Filled     int  // rows actually written (Apply)
	AlreadySet int  // pe_ktp_hash already equals HMAC(KTP): left alone (idempotent)
	Invalid    int  // KTP not 16 digits / one repeated digit / not a number: no hash (NULL)
	Unreadable int  // ciphertext does not decrypt with the key (wrong PAYROLL_PII_KEY)
	Mismatch   int  // stored hash differs from HMAC(KTP) (wrong HMAC key or drift): never overwritten, Apply refuses
	Changed    int  // row changed between the scan and the write (pe_version/hash moved): skipped, a re-run picks it up
	OrphanHash int  // pe_ktp_hash set while pe_ktp_enc is NULL (rotate-pii aborts on these): reported, not touched
	Applied    bool // at least the audit transaction committed
}

type ktpFill struct {
	id      int64
	version int
	hash    []byte
}

// BackfillKTPHash fills pe_ktp_hash (D-108 (2)(a)) from pe_ktp_enc for one company: decrypt, CleanKTP rules (KTPHash),
// HMAC. Needs the payroll_etl connection. Only NULL hashes are written; an existing equal hash is skipped, a different
// one is a Mismatch and makes Apply refuse BEFORE any write (a wrong HMAC key must never overwrite good hashes), as does
// an unreadable ciphertext. pe_version and updated_* stay untouched (a derived column, like rotate-pii), so UI ETags
// do not go stale. Writes go in batches of BatchSize, each its own transaction guarded by `pe_ktp_hash IS NULL AND
// pe_version = scanned`; the single audit row (counts only) rides in the last batch.
func BackfillKTPHash(ctx context.Context, db *sql.DB, o BackfillKTPOptions) (BackfillKTPReport, error) {
	var rep BackfillKTPReport
	if o.EncKey == "" || o.HMACKey == "" {
		return rep, errors.New("backfill-ktp-hash: kunci PII (PAYROLL_PII_KEY, PAYROLL_PII_HMAC_KEY) wajib")
	}
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBackfillBatch
	}
	fills, err := scanKTPBackfill(ctx, db, o, &rep)
	if err != nil {
		return BackfillKTPReport{}, err
	}
	rep.ToFill = len(fills)
	if !o.Apply {
		return rep, nil
	}
	if rep.Unreadable > 0 || rep.Mismatch > 0 {
		return rep, fmt.Errorf("backfill-ktp-hash: dibatalkan, tidak ada yang ditulis (tidak terbaca=%d, hash tidak cocok=%d); cek PAYROLL_PII_KEY dan PAYROLL_PII_HMAC_KEY",
			rep.Unreadable, rep.Mismatch)
	}
	if err = writeKTPBackfill(ctx, db, o, fills, &rep); err != nil {
		return rep, err
	}
	rep.Applied = true
	return rep, nil
}

// scanKTPBackfill classifies every employee of the company in one read transaction (rolled back).
func scanKTPBackfill(ctx context.Context, db *sql.DB, o BackfillKTPOptions, rep *BackfillKTPReport) ([]ktpFill, error) {
	tx, err := db.BeginTx(ctx, nil) // not read-only: CREATE FUNCTION in pg_temp is refused there
	if err != nil {
		return nil, sanitizeDBError("backfill-ktp-hash begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			log.Warn().Err(rbErr).Msg("etl backfill-ktp-hash: rollback failed")
		}
	}()
	if _, err = tx.ExecContext(ctx, createPIIOKSQL); err != nil {
		return nil, sanitizeDBError("backfill-ktp-hash persiapan", err)
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_company_id = $1 AND pe_ktp_enc IS NULL AND pe_ktp_hash IS NOT NULL`,
		o.CompanyID).Scan(&rep.OrphanHash); err != nil {
		return nil, sanitizeDBError("backfill-ktp-hash baca", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT pe_id, pe_version, pe_ktp_hash,
  CASE WHEN pg_temp.pii_ok(pe_ktp_enc, $2::text) THEN payroll.pgp_sym_decrypt(pe_ktp_enc, $2::text) END
FROM payroll.pyr_employee WHERE pe_company_id = $1 AND pe_ktp_enc IS NOT NULL ORDER BY pe_id`, o.CompanyID, o.EncKey)
	if err != nil {
		return nil, sanitizeDBError("backfill-ktp-hash baca", err)
	}
	defer closeQuiet(rows)
	var fills []ktpFill
	for rows.Next() {
		var (
			id      int64
			version int
			hash    []byte
			ktp     sql.NullString
		)
		if err = rows.Scan(&id, &version, &hash, &ktp); err != nil {
			return nil, sanitizeDBError("backfill-ktp-hash baca", err)
		}
		rep.Total++
		want := postgres.KTPHash([]byte(o.HMACKey), ktp.String)
		switch {
		case !ktp.Valid:
			rep.Unreadable++
		case want == nil && hash != nil:
			rep.Mismatch++ // a hash without a valid KTP behind it
		case want == nil:
			rep.Invalid++
		case hash == nil:
			fills = append(fills, ktpFill{id: id, version: version, hash: want})
		case bytes.Equal(hash, want):
			rep.AlreadySet++
		default:
			rep.Mismatch++
		}
	}
	return fills, rows.Err()
}

func writeKTPBackfill(ctx context.Context, db *sql.DB, o BackfillKTPOptions, fills []ktpFill, rep *BackfillKTPReport) error {
	for start := 0; ; start += o.BatchSize {
		end := min(start+o.BatchSize, len(fills))
		last := end >= len(fills)
		n, err := writeKTPBatch(ctx, db, o, fills[start:end], last, rep)
		if err != nil {
			return err
		}
		rep.Filled += n
		rep.Changed += (end - start) - n
		if last {
			return nil
		}
	}
}

// writeKTPBatch updates one batch in its own transaction; the last one also appends the audit row (counts so far).
func writeKTPBatch(ctx context.Context, db *sql.DB, o BackfillKTPOptions, batch []ktpFill, last bool, rep *BackfillKTPReport) (written int, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, sanitizeDBError("backfill-ktp-hash begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			err = errors.Join(err, rbErr)
		}
	}()
	st, err := tx.PrepareContext(ctx, `UPDATE payroll.pyr_employee SET pe_ktp_hash = $1
WHERE pe_id = $2 AND pe_company_id = $3 AND pe_ktp_hash IS NULL AND pe_version = $4`)
	if err != nil {
		return 0, sanitizeDBError("backfill-ktp-hash tulis", err)
	}
	defer closeQuiet(st)
	for _, f := range batch {
		res, xerr := st.ExecContext(ctx, f.hash, f.id, o.CompanyID, f.version)
		if xerr != nil {
			return 0, sanitizeDBError("backfill-ktp-hash tulis", xerr)
		}
		written += affected(res)
	}
	if last {
		after := *rep
		after.Filled += written
		after.Changed += len(batch) - written
		if err = auditKTPBackfill(ctx, tx, o.CompanyID, after); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, sanitizeDBError("backfill-ktp-hash commit", err)
	}
	return written, nil
}

// auditKTPBackfill appends one pyr_audit_log row per run: counts only, no KTP, hash or key.
func auditKTPBackfill(ctx context.Context, tx *sql.Tx, company int16, r BackfillKTPReport) error {
	b, err := json.Marshal(map[string]int{
		"total": r.Total, "filled": r.Filled, "already_set": r.AlreadySet, "invalid": r.Invalid,
		"changed_skipped": r.Changed, "orphan_hash": r.OrphanHash,
	})
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_after, pal_company_id)
VALUES ('etl', $1, 'pyr_employee', 'pe_ktp_hash', $2::jsonb, $3)`, ActionBackfillKTPHash, string(b), company); err != nil {
		return sanitizeDBError("backfill-ktp-hash audit", err)
	}
	return nil
}
