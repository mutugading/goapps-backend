package report

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

// retain_pdf (D-116 (6), 16§2.7, D-118): with SlipConfig.RetainPDF the password-protected slip PDF of an APPROVED/CLOSED
// run is kept in pyr_slip_pdf, encrypted again with the PII key (pgp_sym_encrypt_bytea, key from the transaction setting
// app.pii_key), once per (company, run, nik). A later download or send of the same run uses that copy only while it is
// unexpired, its sha256 matches, and its input fingerprint (D-118) equals the current one; otherwise the slip is
// rendered again. payroll_app has SELECT/INSERT only: a stale copy is not replaced (purge, T212). The PDF bytes and the
// NIK are never logged.

// retainSQL stores the copy; a row that exists already wins (DO NOTHING).
const retainSQL = `INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_expires_at)
VALUES ($1, $2, $3, payroll.pgp_sym_encrypt_bytea($4::bytea, current_setting('app.pii_key', true)), $5, $6, now() + interval '90 days')
ON CONFLICT DO NOTHING`

// retainedSQL reads the unexpired copy of one NIK.
const retainedSQL = `SELECT payroll.pgp_sym_decrypt_bytea(psf_pdf, current_setting('app.pii_key', true)), psf_sha256, psf_fingerprint
FROM payroll.pyr_slip_pdf WHERE psf_company_id = $1 AND psf_run_id = $2 AND psf_nik = $3 AND psf_expires_at > now()`

// RetainOn reports whether slips of this source are kept and reused: retain_pdf on, a PII key, and a run of an
// APPROVED/CLOSED period (a rehearsal on an OPEN period with -allow-open neither stores nor reuses).
func (s *SlipSource) RetainOn() bool {
	return s.cfg.RetainPDF && s.cfg.PIIKey != "" && (s.d.Status == statusApproved || s.d.Status == statusClosed)
}

// fingerprint is the sha256 of the slip inputs that can change after the run while the run itself stays (D-118): the
// password inputs (policy, birth date), the employee row version (pe_version moves with every HR edit, NPWP and
// account included), the company name, the approval time, and the layout settings (logo, Perhatian, IT contact).
// Run amounts are not in it: they cannot change within one run id.
func (s *SlipSource) fingerprint(nik, periodName string) []byte {
	x := s.extra[nik]
	h := sha256.New()
	field := func(b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	dob := ""
	if x.DOB != nil {
		dob = x.DOB.Format(time.DateOnly)
	}
	var ver [8]byte
	binary.BigEndian.PutUint64(ver[:], uint64(x.Version)) //nolint:gosec // pe_version is a positive counter
	field([]byte("slip-fp-v1"))
	field([]byte(s.policy))
	field([]byte(dob))
	field(ver[:])
	field([]byte(s.company))
	field([]byte(s.approvedAt.UTC().Format(time.RFC3339Nano)))
	field([]byte(periodName))
	logo := sha256.Sum256(s.cfg.Logo)
	field(logo[:])
	for _, p := range s.cfg.Perhatian {
		field([]byte(p))
	}
	field([]byte(s.cfg.ContactIT))
	return h.Sum(nil)
}

// Retained returns the kept password-protected PDF of nik when retain_pdf is on and an unexpired copy exists whose sha256
// and input fingerprint match; ok=false means render. A mismatching copy is ignored (warned, without NIK).
func (s *SlipSource) Retained(ctx context.Context, tx *sql.Tx, nik, periodName string) (enc []byte, ok bool, err error) {
	if !s.RetainOn() {
		return nil, false, nil
	}
	if err = setPIIKey(ctx, tx, s.cfg.PIIKey); err != nil {
		return nil, false, err
	}
	var sum, fp []byte
	err = tx.QueryRowContext(ctx, retainedSQL, s.companyID, s.d.RunID, nik).Scan(&enc, &sum, &fp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, redact("read slip copy", err, s.cfg.PIIKey)
	}
	if got := sha256.Sum256(enc); !bytes.Equal(got[:], sum) {
		log.Warn().Int64("run_id", s.d.RunID).Msg("slip copy sha256 mismatch; slip rendered again")
		return nil, false, nil
	}
	if !bytes.Equal(fp, s.fingerprint(nik, periodName)) {
		return nil, false, nil // slip input changed since the copy was kept (D-118): render again
	}
	return enc, true, nil
}

// PendingCopy is a freshly rendered password-protected PDF waiting to be kept (retain_pdf). StoreCopies writes it in a
// READ COMMITTED transaction of its own after the read (REPEATABLE READ) transaction ended, so a concurrent download or
// send of the same run cannot turn the INSERT into a serialization failure (40001) of the whole export.
type PendingCopy struct {
	nik     string
	enc, fp []byte
}

// Pending returns the copy to keep for a fresh render of nik (nil when retain_pdf is off).
func (s *SlipSource) Pending(nik, periodName string, enc []byte) []PendingCopy {
	if !s.RetainOn() || len(enc) == 0 {
		return nil
	}
	return []PendingCopy{{nik: nik, enc: enc, fp: s.fingerprint(nik, periodName)}}
}

// scopedTxRunner is the part of run.TxRunner StoreCopies needs.
type scopedTxRunner interface {
	ScopedTx(ctx context.Context, fn func(tx *sql.Tx) error) error
}

// StoreCopies keeps copies (retain_pdf) in one READ COMMITTED transaction of db with the caller's scope (mailer: one
// item at a time). It returns how many rows were inserted; a failure is logged without NIK and swallowed.
func (s *SlipSource) StoreCopies(ctx context.Context, db scopedTxRunner, copies []PendingCopy) int {
	if len(copies) == 0 || !s.RetainOn() {
		return 0
	}
	stored := 0
	if err := db.ScopedTx(ctx, func(tx *sql.Tx) error {
		stored = s.StoreCopiesTx(ctx, tx, copies) // the tx may be retried
		return nil
	}); err != nil {
		log.Warn().Err(err).Int64("run_id", s.d.RunID).Msg("slip copies not kept (retain_pdf); slips were handed out")
		return 0
	}
	return stored
}

// StoreCopiesTx keeps copies inside tx, which must be a READ COMMITTED transaction separate from the REPEATABLE READ
// read transaction (a concurrent first store of the same run/NIK then just hits ON CONFLICT DO NOTHING instead of a
// 40001). A row that exists already (concurrent first render, or a stale copy that only the purge removes) is left
// alone. The inserts run under a savepoint: a failure is rolled back to it, logged without NIK, and swallowed, so the
// rest of tx (the audit row) and the download/send go on. It returns how many rows were inserted.
func (s *SlipSource) StoreCopiesTx(ctx context.Context, tx *sql.Tx, copies []PendingCopy) int {
	if len(copies) == 0 || !s.RetainOn() {
		return 0
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT slip_copy`); err != nil {
		log.Warn().Err(err).Int64("run_id", s.d.RunID).Msg("slip copies not kept (retain_pdf): savepoint")
		return 0
	}
	stored, err := s.insertCopies(ctx, tx, copies)
	if err != nil {
		log.Warn().Err(err).Int64("run_id", s.d.RunID).Int("copies", len(copies)).Msg("slip copies not kept (retain_pdf); slips are handed out")
		if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT slip_copy`); rbErr != nil {
			log.Warn().Err(rbErr).Msg("slip copies: rollback to savepoint")
		}
		return 0
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT slip_copy`); err != nil {
		log.Warn().Err(err).Msg("slip copies: release savepoint")
	}
	return stored
}

func (s *SlipSource) insertCopies(ctx context.Context, tx *sql.Tx, copies []PendingCopy) (int, error) {
	if err := setPIIKey(ctx, tx, s.cfg.PIIKey); err != nil {
		return 0, err
	}
	stored := 0
	for _, c := range copies {
		sum := sha256.Sum256(c.enc)
		res, err := tx.ExecContext(ctx, retainSQL, s.companyID, s.d.RunID, c.nik, c.enc, sum[:], c.fp)
		if err != nil {
			return 0, redact("store slip copy", err, s.cfg.PIIKey)
		}
		if n, err := res.RowsAffected(); err == nil {
			stored += int(n)
		}
	}
	return stored, nil
}

// renderRetained is the password-protected PDF of nik: the kept copy when there is one (reused), else a fresh render
// plus the copy to keep (pending; empty when retain_pdf is off).
func (s *SlipSource) renderRetained(ctx context.Context, tx *sql.Tx, nik, periodName string) (enc []byte, reused bool, pending []PendingCopy, err error) {
	if enc, reused, err = s.Retained(ctx, tx, nik, periodName); err != nil || reused {
		return enc, reused, nil, err
	}
	if _, enc, err = s.Render(nik, periodName); err != nil {
		return nil, false, nil, err
	}
	return enc, false, s.Pending(nik, periodName, enc), nil
}
