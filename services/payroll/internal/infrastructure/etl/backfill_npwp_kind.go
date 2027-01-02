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

// ActionBackfillNPWPKind is the pyr_audit_log action of one pe_npwp_kind backfill run (payroll_etl only inserts ETL_* actions).
const ActionBackfillNPWPKind = "ETL_BACKFILL_NPWP_KIND" //nolint:gosec // audit action name, not a credential

// BackfillNPWPKindOptions configures BackfillNPWPKind. Apply=false is a dry run: it classifies and counts, writes nothing.
// SkipBad (with Apply) writes the valid rows even when some are Unreadable or Mismatch, then still returns
// ErrBackfillNPWPKindPartial so the CLI exits non-zero (T248a (c)); without it one bad row refuses the whole write.
type BackfillNPWPKindOptions struct {
	CompanyID int16
	Apply     bool
	SkipBad   bool
	EncKey    string // PAYROLL_PII_KEY (bind parameter only, D-17)
	HMACKey   string // PAYROLL_PII_HMAC_KEY: the stored hash is checked against HMAC(NPWP) before the kind is trusted
}

// BackfillNPWPKindReport holds counts only (never an NPWP, a hash or a key).
type BackfillNPWPKindReport struct {
	Total      int  // employees with pe_npwp_hash
	ToFill15   int  // kind NULL, NPWP 15 digits: written with Apply
	ToFill16   int  // kind NULL, NPWP 16 digits: written with Apply
	Filled     int  // rows actually written (Apply)
	AlreadySet int  // pe_npwp_kind already equals the digit count (idempotent)
	Unknown    int  // NPWP neither 15 nor 16 digits: kind stays NULL (YTD treats it as 16)
	Unreadable int  // ciphertext missing or not decrypting with the key: refused with Apply
	Mismatch   int  // stored hash differs from HMAC(NPWP), or a stored kind differs from the digit count: refused with Apply
	Changed    int  // row changed between the scan and the write: skipped, a re-run picks it up
	Applied    bool // the write transaction committed
}

// ErrBackfillNPWPKindPartial reports an -apply -skip-bad run that wrote the valid rows but left Unreadable/Mismatch rows NULL.
var ErrBackfillNPWPKindPartial = errors.New("backfill-npwp-kind: sebagian ditulis, baris tidak terbaca/tidak cocok dilewati")

type kindFill struct {
	id   int64
	hash []byte
	kind int16
}

// BackfillNPWPKind fills pe_npwp_kind (D-134 (1), migration 20270101044646) from pe_npwp_enc for one company: decrypt, count
// the digits, check HMAC(NPWP) equals the stored pe_npwp_hash (a wrong key must not label hashes). Needs the payroll_etl
// connection (same keys as backfill-ktp-hash and rotate-pii). Only NULL kinds are written, guarded by `pe_npwp_kind IS NULL
// AND pe_npwp_hash = scanned hash`, in one transaction with one audit row (counts only). pe_version and updated_* stay
// untouched (a derived column, like rotate-pii), so UI ETags do not go stale. Apply refuses before any write on an
// unreadable ciphertext or a mismatch, unless SkipBad: then the valid rows are written and ErrBackfillNPWPKindPartial returned.
func BackfillNPWPKind(ctx context.Context, db *sql.DB, o BackfillNPWPKindOptions) (BackfillNPWPKindReport, error) {
	var rep BackfillNPWPKindReport
	if o.EncKey == "" || o.HMACKey == "" {
		return rep, errors.New("backfill-npwp-kind: kunci PII (PAYROLL_PII_KEY, PAYROLL_PII_HMAC_KEY) wajib")
	}
	fills, err := scanNPWPKind(ctx, db, o, &rep)
	if err != nil {
		return BackfillNPWPKindReport{}, err
	}
	if !o.Apply {
		return rep, nil
	}
	bad := rep.Unreadable > 0 || rep.Mismatch > 0
	if bad && !o.SkipBad {
		return rep, fmt.Errorf("backfill-npwp-kind: dibatalkan, tidak ada yang ditulis (tidak terbaca=%d, tidak cocok=%d); cek PAYROLL_PII_KEY dan PAYROLL_PII_HMAC_KEY",
			rep.Unreadable, rep.Mismatch)
	}
	if err = writeNPWPKind(ctx, db, o, fills, &rep); err != nil {
		return rep, err
	}
	rep.Applied = true
	if bad {
		return rep, fmt.Errorf("%w (tidak terbaca=%d, tidak cocok=%d); cek PAYROLL_PII_KEY/PAYROLL_PII_HMAC_KEY atau perbaiki NPWP baris itu, lalu jalankan ulang",
			ErrBackfillNPWPKindPartial, rep.Unreadable, rep.Mismatch)
	}
	return rep, nil
}

// scanNPWPKind classifies every employee of the company with an NPWP hash in one read transaction (rolled back).
func scanNPWPKind(ctx context.Context, db *sql.DB, o BackfillNPWPKindOptions, rep *BackfillNPWPKindReport) ([]kindFill, error) {
	tx, err := db.BeginTx(ctx, nil) // not read-only: CREATE FUNCTION in pg_temp is refused there
	if err != nil {
		return nil, sanitizeDBError("backfill-npwp-kind begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			log.Warn().Err(rbErr).Msg("etl backfill-npwp-kind: rollback failed")
		}
	}()
	if _, err = tx.ExecContext(ctx, createPIIOKSQL); err != nil {
		return nil, sanitizeDBError("backfill-npwp-kind persiapan", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT pe_id, pe_npwp_hash, pe_npwp_kind,
  CASE WHEN pe_npwp_enc IS NOT NULL AND pg_temp.pii_ok(pe_npwp_enc, $2::text) THEN payroll.pgp_sym_decrypt(pe_npwp_enc, $2::text) END
FROM payroll.pyr_employee WHERE pe_company_id = $1 AND pe_npwp_hash IS NOT NULL ORDER BY pe_id`, o.CompanyID, o.EncKey)
	if err != nil {
		return nil, sanitizeDBError("backfill-npwp-kind baca", err)
	}
	defer closeQuiet(rows)
	var fills []kindFill
	for rows.Next() {
		var (
			id   int64
			hash []byte
			kind sql.NullInt16
			npwp sql.NullString
		)
		if err = rows.Scan(&id, &hash, &kind, &npwp); err != nil {
			return nil, sanitizeDBError("backfill-npwp-kind baca", err)
		}
		rep.Total++
		if f, ok := classifyNPWPKind(o.HMACKey, id, hash, kind, npwp, rep); ok {
			fills = append(fills, f)
		}
	}
	return fills, rows.Err()
}

// classifyNPWPKind counts one row and returns the fill when its kind is NULL and known from the plaintext.
func classifyNPWPKind(hmacKey string, id int64, hash []byte, kind sql.NullInt16, npwp sql.NullString, rep *BackfillNPWPKindReport) (kindFill, bool) {
	if !npwp.Valid {
		rep.Unreadable++
		return kindFill{}, false
	}
	if !bytes.Equal(postgres.NPWPHash([]byte(hmacKey), npwp.String), hash) {
		rep.Mismatch++
		return kindFill{}, false
	}
	want, known := postgres.NPWPKind(npwp.String).(int16) // nil = not 15/16 digits
	switch {
	case !known:
		rep.Unknown++
		return kindFill{}, false
	case kind.Valid && kind.Int16 == want:
		rep.AlreadySet++
		return kindFill{}, false
	case kind.Valid:
		rep.Mismatch++
		return kindFill{}, false
	case want == 15:
		rep.ToFill15++
	default:
		rep.ToFill16++
	}
	return kindFill{id: id, hash: hash, kind: want}, true
}

// writeNPWPKind writes every fill and the audit row in one transaction (one company is ~1000 rows).
func writeNPWPKind(ctx context.Context, db *sql.DB, o BackfillNPWPKindOptions, fills []kindFill, rep *BackfillNPWPKindReport) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return sanitizeDBError("backfill-npwp-kind begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			err = errors.Join(err, rbErr)
		}
	}()
	st, err := tx.PrepareContext(ctx, `UPDATE payroll.pyr_employee SET pe_npwp_kind = $1
WHERE pe_id = $2 AND pe_company_id = $3 AND pe_npwp_kind IS NULL AND pe_npwp_hash = $4`)
	if err != nil {
		return sanitizeDBError("backfill-npwp-kind tulis", err)
	}
	defer closeQuiet(st)
	for _, f := range fills {
		res, xerr := st.ExecContext(ctx, f.kind, f.id, o.CompanyID, f.hash)
		if xerr != nil {
			return sanitizeDBError("backfill-npwp-kind tulis", xerr)
		}
		rep.Filled += affected(res)
	}
	rep.Changed = len(fills) - rep.Filled
	b, err := json.Marshal(map[string]int{
		"total": rep.Total, "filled": rep.Filled, "filled_15": rep.ToFill15, "filled_16": rep.ToFill16,
		"already_set": rep.AlreadySet, "unknown": rep.Unknown, "changed_skipped": rep.Changed,
		"unreadable_skipped": rep.Unreadable, "mismatch_skipped": rep.Mismatch,
	})
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_after, pal_company_id)
VALUES ('etl', $1, 'pyr_employee', 'pe_npwp_kind', $2::jsonb, $3)`, ActionBackfillNPWPKind, string(b), o.CompanyID); err != nil {
		return sanitizeDBError("backfill-npwp-kind audit", err)
	}
	if err = tx.Commit(); err != nil {
		return sanitizeDBError("backfill-npwp-kind commit", err)
	}
	return nil
}
