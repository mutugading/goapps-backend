package etl

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

const (
	tblEmployee = "pyr_employee"
	tblCompany  = "pyr_company"
	tblSlipPDF  = "pyr_slip_pdf"
)

// piiColumn is one ciphertext column that RotatePII re-encrypts (D-75 (3)): pgp_sym_encrypt (text) or, with Bytea,
// pgp_sym_encrypt_bytea (binary payload, e.g. the retained slip PDF of T211).
type piiColumn struct {
	Table, Column string
	Bytea         bool
}

// decryptFn, encryptFn and okFn are the pgcrypto functions of the column's payload type.
func (c piiColumn) decryptFn() string {
	if c.Bytea {
		return "payroll.pgp_sym_decrypt_bytea"
	}
	return "payroll.pgp_sym_decrypt"
}

func (c piiColumn) encryptFn() string {
	if c.Bytea {
		return "payroll.pgp_sym_encrypt_bytea"
	}
	return "payroll.pgp_sym_encrypt"
}

func (c piiColumn) okFn() string {
	if c.Bytea {
		return "pg_temp.pii_ok_bytea"
	}
	return "pg_temp.pii_ok"
}

// piiColumns is the inventory of ciphertext columns. pyr_idempotency_key.pik_response is NOT here: it is deleted (D-75 (4b)).
var piiColumns = []piiColumn{
	{Table: tblEmployee, Column: "pe_npwp_enc"},
	{Table: tblEmployee, Column: "pe_ktp_enc"},
	{Table: tblEmployee, Column: "pe_bank_acnt_enc"},
	{Table: tblCompany, Column: "pco_npwp_enc"},
	// retained slip PDFs (retain_pdf, D-116 (6)); psf_sha256 is the hash of the PDF itself, so it does not change.
	{Table: tblSlipPDF, Column: "psf_pdf", Bytea: true},
}

// strictEnv applies the non-development PII key rules (min length, no sample value) when Options.Env is empty.
const strictEnv = "production"

// maxRotateActor is the width of pyr_audit_log.pal_actor (varchar(64)).
const maxRotateActor = 64

// defaultRotateActor is the audit actor when RotatePIIOptions.Actor is empty.
const defaultRotateActor = "rotate-pii"

// RotatePIIOptions configures RotatePII. The keys are bind parameters only: they never reach SQL text, logs, errors or audit.
// Apply=false is a dry run (everything runs and is verified, then rolls back).
type RotatePIIOptions struct {
	OldKey, NewKey   string // PAYROLL_PII_KEY before / after
	OldHMAC, NewHMAC string // PAYROLL_PII_HMAC_KEY before / after; both empty = leave pe_npwp_hash alone
	Env              string // APP_ENV for the key rules of config.ValidatePIIKey; empty = strict (as production), "development" = relaxed
	Apply            bool
	Actor            string // audit actor; empty = "rotate-pii"
}

// PIIColumnStat counts one ciphertext column: non-NULL rows, rows readable with the given key, rows that are not.
type PIIColumnStat struct {
	Column   string
	Total    int
	Readable int
	Failed   int
	// Skipped is true when the connection may not read the table (non-owner VerifyPII; payroll_etl has no right on
	// pyr_slip_pdf): the counts are 0 because nothing was looked at, not because the table is empty.
	Skipped bool
}

// RotatePIIReport is what RotatePII found and did; counts only, never values.
type RotatePIIReport struct {
	Applied            bool
	Columns            []PIIColumnStat // state under the NEW key after the update (Total = rows rotated)
	OldKeyReadable     int             // rows that the OLD key can still read after the update (must be 0)
	HMACRotated        bool
	HashRows           int // employees whose pe_npwp_hash was recomputed
	KTPHashRows        int // employees whose pe_ktp_hash was recomputed (D-108 (2)(a)); a not-yet-backfilled hash is filled too
	IdempotencyDeleted int
}

// VerifyPIIReport is the read-only check of VerifyPII.
type VerifyPIIReport struct {
	// Partial is true when the connection is not the table owner: RLS then hides rows, so the counts prove nothing.
	Partial      bool
	Columns      []PIIColumnStat
	HashChecked  bool
	HashMismatch int
	// KTPHashMismatch counts employees whose stored pe_ktp_hash differs from HMAC(KTP). A NULL hash on a valid KTP (not
	// backfilled yet, T193) is not a mismatch here: it is no corruption.
	KTPHashMismatch int
}

// OK is true when the whole table was visible (owner connection), every non-NULL ciphertext is readable and (if checked)
// every NPWP hash matches. A partial view (RLS) is never OK.
func (r VerifyPIIReport) OK() bool {
	if r.Partial {
		return false
	}
	for _, c := range r.Columns {
		if c.Failed > 0 {
			return false
		}
	}
	return r.HashMismatch == 0 && r.KTPHashMismatch == 0
}

// piiQuerier is the part of *sql.Tx used by the helpers.
type piiQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const createPIIOKSQL = `CREATE OR REPLACE FUNCTION pg_temp.pii_ok(b bytea, k text) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN PERFORM payroll.pgp_sym_decrypt(b, k); RETURN true; EXCEPTION WHEN OTHERS THEN RETURN false; END $$;
CREATE OR REPLACE FUNCTION pg_temp.pii_ok_bytea(b bytea, k text) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN PERFORM payroll.pgp_sym_decrypt_bytea(b, k); RETURN true; EXCEPTION WHEN OTHERS THEN RETURN false; END $$`

// validateRotatePII rejects unusable key combinations before any connection is used. Messages name the option, never a key.
func validateRotatePII(o RotatePIIOptions) error {
	env := o.Env
	if env == "" {
		env = strictEnv // an unset Env must not silently relax the key rules
	}
	if len(o.Actor) > maxRotateActor {
		return fmt.Errorf("rotate-pii: actor maksimal %d karakter", maxRotateActor)
	}
	// Old keys only have to exist (they are what the data is encrypted with today); strength is demanded of the new keys.
	if o.OldKey == "" {
		return errors.New("rotate-pii: old-key wajib")
	}
	if err := config.ValidatePIIKey(env, "new-key", o.NewKey); err != nil {
		return err
	}
	if o.OldKey == o.NewKey {
		return errors.New("rotate-pii: old-key dan new-key harus berbeda")
	}
	if (o.OldHMAC == "") != (o.NewHMAC == "") {
		return errors.New("rotate-pii: old-hmac-key dan new-hmac-key harus diisi berpasangan (keduanya atau tidak sama sekali)")
	}
	if o.OldHMAC == "" {
		return nil
	}
	if err := config.ValidatePIIKey(env, "new-hmac-key", o.NewHMAC); err != nil {
		return err
	}
	if env != config.DefaultEnv && o.NewKey == o.NewHMAC {
		return fmt.Errorf("rotate-pii: kunci enkripsi dan kunci HMAC harus berbeda di %q", env)
	}
	return nil
}

// sanitizeDBError keeps the server message and SQLSTATE only (no SQL text, no parameters).
func sanitizeDBError(what string, err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %s (SQLSTATE %s)", what, pe.Message, pe.Code)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// RotatePII re-encrypts every PII ciphertext from OldKey to NewKey in ONE transaction (D-75 (3)(4)). It needs the
// table-owner connection (payroll_etl cannot UPDATE pyr_company nor touch pyr_idempotency_key; the owner bypasses RLS, so
// it works across companies). Steps: lock tables, check every ciphertext reads with OldKey, check the old NPWP hash when
// HMAC is rotated, UPDATE all columns (pe_version and other columns untouched), recompute pe_npwp_hash in Go, empty
// pyr_idempotency_key, verify with NewKey (and that OldKey reads nothing), then write one audit row per company and
// commit. Without Apply it rolls back after the verification and writes no audit. Services (server, sync, report, mailer)
// must be stopped first; a write with the old key after commit would leave mixed data.
func RotatePII(ctx context.Context, ownerDB *sql.DB, o RotatePIIOptions) (RotatePIIReport, error) {
	var rep RotatePIIReport
	if err := validateRotatePII(o); err != nil {
		return rep, err
	}
	tx, err := ownerDB.BeginTx(ctx, nil)
	if err != nil {
		return rep, sanitizeDBError("rotate-pii begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			log.Warn().Err(rbErr).Msg("etl rotate-pii: rollback failed")
		}
	}()
	if err = rotatePIITx(ctx, tx, o, &rep); err != nil {
		return RotatePIIReport{}, err
	}
	if !o.Apply {
		return rep, nil // deferred rollback: dry run changes nothing
	}
	if err = tx.Commit(); err != nil {
		return RotatePIIReport{}, sanitizeDBError("rotate-pii commit", err)
	}
	rep.Applied = true
	return rep, nil
}

func rotatePIITx(ctx context.Context, tx *sql.Tx, o RotatePIIOptions, rep *RotatePIIReport) error {
	for _, q := range []string{
		`SET LOCAL lock_timeout = '30s'`,
		`LOCK TABLE payroll.pyr_employee, payroll.pyr_company, payroll.pyr_idempotency_key, payroll.pyr_slip_pdf IN SHARE ROW EXCLUSIVE MODE`,
		createPIIOKSQL,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return sanitizeDBError("rotate-pii persiapan", err)
		}
	}
	// (1) every ciphertext must read with the old key.
	before, err := piiStats(ctx, tx, o.OldKey)
	if err != nil {
		return err
	}
	if err = failedStatsError("kunci lama tidak dapat membaca", before); err != nil {
		return err
	}
	// (2) old hash must equal HMAC(old, plaintext); new hashes are computed now, written after the re-encryption.
	rotateHMAC := o.OldHMAC != ""
	var newHashes, newKTPHashes []employeeHash
	if rotateHMAC {
		if newHashes, newKTPHashes, err = prepareHashes(ctx, tx, o); err != nil {
			return err
		}
	}
	// (3) re-encrypt.
	for _, c := range piiColumns {
		//nolint:gosec // table/column come from the constant piiColumns inventory, not from input
		q := "UPDATE payroll." + c.Table + " SET " + c.Column + " = " + c.encryptFn() + "(" + c.decryptFn() + "(" + c.Column + ", $1::text), $2::text) WHERE " + c.Column + " IS NOT NULL"
		if _, err = tx.ExecContext(ctx, q, o.OldKey, o.NewKey); err != nil {
			return sanitizeDBError("rotate-pii enkripsi ulang "+c.Column, err)
		}
	}
	if rotateHMAC {
		if err = writeHashes(ctx, tx, newHashes, newKTPHashes); err != nil {
			return err
		}
		rep.HMACRotated, rep.HashRows, rep.KTPHashRows = true, len(newHashes), len(newKTPHashes)
	}
	// (4) the 24h idempotency responses are encrypted with the old key.
	res, err := tx.ExecContext(ctx, `DELETE FROM payroll.pyr_idempotency_key`)
	if err != nil {
		return sanitizeDBError("rotate-pii idempotency", err)
	}
	rep.IdempotencyDeleted = affected(res)
	// (5) verify.
	if err = verifyRotated(ctx, tx, o, before, rep); err != nil {
		return err
	}
	// (6) audit (only when applying).
	if !o.Apply {
		return nil
	}
	return auditRotation(ctx, tx, o, *rep)
}

func verifyRotated(ctx context.Context, tx *sql.Tx, o RotatePIIOptions, before []PIIColumnStat, rep *RotatePIIReport) error {
	after, err := piiStats(ctx, tx, o.NewKey)
	if err != nil {
		return err
	}
	if err = failedStatsError("verifikasi gagal, kunci baru tidak dapat membaca", after); err != nil {
		return err
	}
	for i := range after {
		if after[i].Total != before[i].Total || after[i].Readable != before[i].Total {
			return fmt.Errorf("rotate-pii: verifikasi gagal, jumlah baris %s berubah (%d -> %d)", after[i].Column, before[i].Total, after[i].Total)
		}
	}
	oldLeft, err := piiStats(ctx, tx, o.OldKey)
	if err != nil {
		return err
	}
	for _, s := range oldLeft {
		rep.OldKeyReadable += s.Readable
	}
	if rep.OldKeyReadable != 0 {
		return fmt.Errorf("rotate-pii: verifikasi gagal, %d baris masih terbaca dengan kunci lama", rep.OldKeyReadable)
	}
	if rep.HMACRotated {
		if err = verifyNewHashes(ctx, tx, o); err != nil {
			return err
		}
	}
	rep.Columns = after
	return nil
}

// verifyNewHashes checks pe_npwp_hash and pe_ktp_hash against the new HMAC (strict: a NULL KTP hash on a valid KTP is a failure).
func verifyNewHashes(ctx context.Context, tx *sql.Tx, o RotatePIIOptions) error {
	bad, err := npwpHashMismatches(ctx, tx, o.NewKey, o.NewHMAC)
	if err != nil {
		return err
	}
	if bad != 0 {
		return fmt.Errorf("rotate-pii: verifikasi gagal, %d pe_npwp_hash tidak cocok dengan HMAC baru", bad)
	}
	badKTP, err := ktpHashMismatches(ctx, tx, o.NewKey, o.NewHMAC, true)
	if err != nil {
		return err
	}
	if badKTP != 0 {
		return fmt.Errorf("rotate-pii: verifikasi gagal, %d pe_ktp_hash tidak cocok dengan HMAC baru", badKTP)
	}
	return nil
}

// prepareHashes returns the new NPWP and KTP hashes (old hashes are checked first).
func prepareHashes(ctx context.Context, tx *sql.Tx, o RotatePIIOptions) (npwp, ktp []employeeHash, err error) {
	if npwp, err = prepareNPWPHashes(ctx, tx, o); err != nil {
		return nil, nil, err
	}
	if ktp, err = prepareKTPHashes(ctx, tx, o); err != nil {
		return nil, nil, err
	}
	return npwp, ktp, nil
}

func writeHashes(ctx context.Context, tx *sql.Tx, npwp, ktp []employeeHash) error {
	if err := writeNPWPHashes(ctx, tx, npwp); err != nil {
		return err
	}
	return writeKTPHashes(ctx, tx, ktp)
}

// failedStatsError returns an error naming the columns (and counts) that have unreadable rows; nil when none.
func failedStatsError(msg string, stats []PIIColumnStat) error {
	var parts []string
	for _, s := range stats {
		if s.Failed > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", s.Column, s.Failed))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return fmt.Errorf("rotate-pii: %s: baris gagal dibaca per kolom: %s", msg, strings.Join(parts, ", "))
}

// piiStats counts, per ciphertext column, the non-NULL rows and how many decrypt with key. It needs pg_temp.pii_ok.
func piiStats(ctx context.Context, q piiQuerier, key string) ([]PIIColumnStat, error) {
	out := make([]PIIColumnStat, 0, len(piiColumns))
	for _, c := range piiColumns {
		s := PIIColumnStat{Column: c.Column}
		// A non-owner VerifyPII (reported Partial, never OK) may lack SELECT on a table (payroll_etl has none on
		// pyr_slip_pdf): count nothing there instead of failing. RotatePII runs as the owner and always reads.
		var canRead bool
		if err := q.QueryRowContext(ctx, `SELECT has_table_privilege(current_user, $1, 'SELECT')`, "payroll."+c.Table).Scan(&canRead); err != nil {
			return nil, sanitizeDBError("rotate-pii hak "+c.Column, err)
		}
		if !canRead {
			s.Skipped = true
			out = append(out, s)
			continue
		}
		//nolint:gosec // table/column come from the constant piiColumns inventory, not from input
		query := "SELECT count(*) FILTER (WHERE " + c.Column + " IS NOT NULL), count(*) FILTER (WHERE " + c.Column +
			" IS NOT NULL AND " + c.okFn() + "(" + c.Column + ", $1::text)) FROM payroll." + c.Table
		if err := q.QueryRowContext(ctx, query, key).Scan(&s.Total, &s.Readable); err != nil {
			return nil, sanitizeDBError("rotate-pii hitung "+c.Column, err)
		}
		s.Failed = s.Total - s.Readable
		out = append(out, s)
	}
	return out, nil
}

type employeeHash struct {
	id      int64
	newHash []byte
	kind    any // NPWP only: pe_npwp_kind from the plaintext (D-134 (1)), written with the hash; nil = NULL
}

const taxIDRowsSQL = `SELECT pe_id,
  CASE WHEN pe_npwp_enc IS NOT NULL AND pg_temp.pii_ok(pe_npwp_enc, $1::text) THEN payroll.pgp_sym_decrypt(pe_npwp_enc, $1::text) END,
  pe_npwp_enc IS NOT NULL, pe_npwp_hash
FROM payroll.pyr_employee WHERE pe_npwp_enc IS NOT NULL OR pe_npwp_hash IS NOT NULL ORDER BY pe_id`

// scanNPWPRows streams the employees with an NPWP ciphertext or hash: fn gets (id, plaintext or "", plaintext known, stored hash).
func scanNPWPRows(ctx context.Context, q piiQuerier, key string, fn func(id int64, npwp string, readable bool, hash []byte)) error {
	rows, err := q.QueryContext(ctx, taxIDRowsSQL, key)
	if err != nil {
		return sanitizeDBError("rotate-pii baca NPWP", err)
	}
	defer closeQuiet(rows)
	for rows.Next() {
		var (
			id      int64
			npwp    sql.NullString
			hasEnc  bool
			hash    []byte
			canRead = true
		)
		if err = rows.Scan(&id, &npwp, &hasEnc, &hash); err != nil {
			return sanitizeDBError("rotate-pii baca NPWP", err)
		}
		if hasEnc && !npwp.Valid {
			canRead = false // ciphertext not readable with this key
		}
		fn(id, npwp.String, canRead, hash)
	}
	return rows.Err()
}

// npwpHashMismatches counts employees whose stored pe_npwp_hash differs from HMAC(hmacKey, NPWP decrypted with encKey).
// Unreadable ciphertext rows are not counted here (piiStats reports them).
func npwpHashMismatches(ctx context.Context, q piiQuerier, encKey, hmacKey string) (int, error) {
	bad := 0
	err := scanNPWPRows(ctx, q, encKey, func(_ int64, npwp string, readable bool, hash []byte) {
		if readable && !bytes.Equal(postgres.NPWPHash([]byte(hmacKey), npwp), hash) {
			bad++
		}
	})
	return bad, err
}

// prepareNPWPHashes checks the old hashes and returns the new hash per employee (nil hash = NULL).
func prepareNPWPHashes(ctx context.Context, tx *sql.Tx, o RotatePIIOptions) ([]employeeHash, error) {
	var out []employeeHash
	var bad []int64
	err := scanNPWPRows(ctx, tx, o.OldKey, func(id int64, npwp string, readable bool, hash []byte) {
		if !readable || !bytes.Equal(postgres.NPWPHash([]byte(o.OldHMAC), npwp), hash) {
			bad = append(bad, id)
			return
		}
		out = append(out, employeeHash{id: id, newHash: postgres.NPWPHash([]byte(o.NewHMAC), npwp), kind: postgres.NPWPKind(npwp)})
	})
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("rotate-pii: %d baris pe_npwp_hash tidak cocok dengan HMAC lama (pe_id %s); rotasi dibatalkan", len(bad), idList(bad))
	}
	return out, nil
}

const ktpRowsSQL = `SELECT pe_id,
  CASE WHEN pe_ktp_enc IS NOT NULL AND pg_temp.pii_ok(pe_ktp_enc, $1::text) THEN payroll.pgp_sym_decrypt(pe_ktp_enc, $1::text) END,
  pe_ktp_enc IS NOT NULL, pe_ktp_hash
FROM payroll.pyr_employee WHERE pe_ktp_enc IS NOT NULL OR pe_ktp_hash IS NOT NULL ORDER BY pe_id`

// scanKTPRows streams the employees with a KTP ciphertext or hash: fn gets (id, plaintext or "", plaintext known, stored hash).
func scanKTPRows(ctx context.Context, q piiQuerier, key string, fn func(id int64, ktp string, readable bool, hash []byte)) error {
	rows, err := q.QueryContext(ctx, ktpRowsSQL, key)
	if err != nil {
		return sanitizeDBError("rotate-pii baca KTP", err)
	}
	defer closeQuiet(rows)
	for rows.Next() {
		var (
			id     int64
			ktp    sql.NullString
			hasEnc bool
			hash   []byte
		)
		if err = rows.Scan(&id, &ktp, &hasEnc, &hash); err != nil {
			return sanitizeDBError("rotate-pii baca KTP", err)
		}
		fn(id, ktp.String, !hasEnc || ktp.Valid, hash)
	}
	return rows.Err()
}

// ktpHashMismatches counts employees whose stored pe_ktp_hash differs from HMAC(hmacKey, KTP decrypted with encKey).
// strict=false tolerates a NULL hash on a valid KTP (not backfilled yet). Unreadable ciphertext is not counted here.
func ktpHashMismatches(ctx context.Context, q piiQuerier, encKey, hmacKey string, strict bool) (int, error) {
	bad := 0
	err := scanKTPRows(ctx, q, encKey, func(_ int64, ktp string, readable bool, hash []byte) {
		if !readable || (!strict && hash == nil) {
			return
		}
		if !bytes.Equal(postgres.KTPHash([]byte(hmacKey), ktp), hash) {
			bad++
		}
	})
	return bad, err
}

// prepareKTPHashes checks the old KTP hashes and returns the new hash per employee. A NULL stored hash is accepted (not
// backfilled yet) and gets filled with the new HMAC; a stored hash that is not HMAC(old, KTP) aborts the rotation.
func prepareKTPHashes(ctx context.Context, tx *sql.Tx, o RotatePIIOptions) ([]employeeHash, error) {
	var out []employeeHash
	var bad []int64
	err := scanKTPRows(ctx, tx, o.OldKey, func(id int64, ktp string, readable bool, hash []byte) {
		if !readable || (hash != nil && !bytes.Equal(postgres.KTPHash([]byte(o.OldHMAC), ktp), hash)) {
			bad = append(bad, id)
			return
		}
		out = append(out, employeeHash{id: id, newHash: postgres.KTPHash([]byte(o.NewHMAC), ktp)})
	})
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("rotate-pii: %d baris pe_ktp_hash tidak cocok dengan HMAC lama (pe_id %s); rotasi dibatalkan", len(bad), idList(bad))
	}
	return out, nil
}

func writeKTPHashes(ctx context.Context, tx *sql.Tx, hashes []employeeHash) error {
	st, err := tx.PrepareContext(ctx, `UPDATE payroll.pyr_employee SET pe_ktp_hash = $1 WHERE pe_id = $2`)
	if err != nil {
		return sanitizeDBError("rotate-pii ktp hash", err)
	}
	defer closeQuiet(st)
	for _, h := range hashes {
		if _, err = st.ExecContext(ctx, h.newHash, h.id); err != nil {
			return sanitizeDBError("rotate-pii ktp hash", err)
		}
	}
	return nil
}

// idList renders up to 20 pe_id values (ids only: never a NIK, NPWP or key) for an error message.
func idList(ids []int64) string {
	const maxShown = 20
	parts := make([]string, 0, maxShown+1)
	for i, id := range ids {
		if i == maxShown {
			parts = append(parts, fmt.Sprintf("... +%d", len(ids)-maxShown))
			break
		}
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

func writeNPWPHashes(ctx context.Context, tx *sql.Tx, hashes []employeeHash) error {
	// D-134 (1): the NPWP kind is recomputed from the plaintext with the hash (fills rows not yet backfilled).
	st, err := tx.PrepareContext(ctx, `UPDATE payroll.pyr_employee SET pe_npwp_hash = $1, pe_npwp_kind = $3::smallint WHERE pe_id = $2`)
	if err != nil {
		return sanitizeDBError("rotate-pii hash", err)
	}
	defer closeQuiet(st)
	for _, h := range hashes {
		if _, err = st.ExecContext(ctx, h.newHash, h.id, h.kind); err != nil {
			return sanitizeDBError("rotate-pii hash", err)
		}
	}
	return nil
}

// auditRotation writes one PII_KEY_ROTATE row per company that holds ciphertext: counts per column, no NIK, no key.
func auditRotation(ctx context.Context, tx *sql.Tx, o RotatePIIOptions, rep RotatePIIReport) error {
	actor := o.Actor
	if actor == "" {
		actor = defaultRotateActor
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.pco_company_id,
  (SELECT count(pe_npwp_enc) FROM payroll.pyr_employee e WHERE e.pe_company_id = c.pco_company_id),
  (SELECT count(pe_ktp_enc) FROM payroll.pyr_employee e WHERE e.pe_company_id = c.pco_company_id),
  (SELECT count(pe_bank_acnt_enc) FROM payroll.pyr_employee e WHERE e.pe_company_id = c.pco_company_id),
  (c.pco_npwp_enc IS NOT NULL)::int,
  (SELECT count(*) FROM payroll.pyr_slip_pdf s WHERE s.psf_company_id = c.pco_company_id)
FROM payroll.pyr_company c ORDER BY c.pco_company_id`)
	if err != nil {
		return sanitizeDBError("rotate-pii audit", err)
	}
	type entry struct {
		company int16
		after   []byte
	}
	var entries []entry
	var first *entry // the first company is audited even when empty, so an Apply is never unaudited
	for rows.Next() {
		var co int16
		var n [5]int
		if err = rows.Scan(&co, &n[0], &n[1], &n[2], &n[3], &n[4]); err != nil {
			closeQuiet(rows)
			return sanitizeDBError("rotate-pii audit", err)
		}
		b, merr := json.Marshal(map[string]any{
			"columns": map[string]int{
				"pe_npwp_enc": n[0], "pe_ktp_enc": n[1], "pe_bank_acnt_enc": n[2], "pco_npwp_enc": n[3], "psf_pdf": n[4],
			},
			"hmac_rotated": rep.HMACRotated,
			// pyr_idempotency_key is global (per user, not per company): the SAME total is repeated on every row. Do not sum.
			"idempotency_deleted_total": rep.IdempotencyDeleted,
		})
		if merr != nil {
			closeQuiet(rows)
			return merr
		}
		e := entry{co, b}
		if first == nil {
			first = &e
		}
		if n[0]+n[1]+n[2]+n[3]+n[4] > 0 {
			entries = append(entries, e)
		}
	}
	closeQuiet(rows)
	if len(entries) == 0 && first != nil {
		entries = append(entries, *first)
	}
	if err = rows.Err(); err != nil {
		return sanitizeDBError("rotate-pii audit", err)
	}
	for _, e := range entries {
		if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_audit_log (pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_after)
VALUES ($1, 'PII_KEY_ROTATE', 'pii_key', 'rotate', $2, $3::jsonb)`, actor, e.company, string(e.after)); err != nil {
			return sanitizeDBError("rotate-pii audit", err)
		}
	}
	return nil
}

// VerifyPII is the read-only check after a rotation (and before restarting the services): per ciphertext column, how many
// non-NULL rows decrypt with key and how many do not; with hmacKey it also counts employees whose pe_npwp_hash differs
// from HMAC(hmacKey, NPWP). It writes nothing (the transaction is always rolled back; the helper function lives in
// pg_temp). With a non-owner connection RLS limits what it sees, so the report is flagged Partial and is never OK:
// use the owner DSN.
func VerifyPII(ctx context.Context, db *sql.DB, key, hmacKey string) (VerifyPIIReport, error) {
	var rep VerifyPIIReport
	if key == "" {
		return rep, errors.New("verify-pii: key wajib")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return rep, sanitizeDBError("verify-pii begin", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			log.Warn().Err(rbErr).Msg("etl verify-pii: rollback failed")
		}
	}()
	if _, err = tx.ExecContext(ctx, createPIIOKSQL); err != nil {
		return rep, sanitizeDBError("verify-pii persiapan", err)
	}
	if err = tx.QueryRowContext(ctx, `SELECT NOT (pg_has_role(current_user, c.relowner, 'USAGE') AND NOT c.relforcerowsecurity)
FROM pg_class c WHERE c.oid = 'payroll.pyr_employee'::regclass`).Scan(&rep.Partial); err != nil {
		return VerifyPIIReport{}, sanitizeDBError("verify-pii pemilik tabel", err)
	}
	if rep.Columns, err = piiStats(ctx, tx, key); err != nil {
		return VerifyPIIReport{}, err
	}
	if hmacKey != "" {
		rep.HashChecked = true
		if rep.HashMismatch, err = npwpHashMismatches(ctx, tx, key, hmacKey); err != nil {
			return VerifyPIIReport{}, err
		}
		if rep.KTPHashMismatch, err = ktpHashMismatches(ctx, tx, key, hmacKey, false); err != nil {
			return VerifyPIIReport{}, err
		}
	}
	return rep, nil
}
