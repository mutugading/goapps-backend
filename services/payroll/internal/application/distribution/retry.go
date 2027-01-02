package distribution

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Queue writes for the API (D-123 (1)(2), T222): create, cancel, retry-failed and resend by id. They only write the
// outbox (batch/item rows + audit); payroll-api never sends mail, `mailer send-due` delivers what is queued. Each call runs
// the existing use case (Create/Cancel/Resend) inside one scoped transaction of its own through inTx, so the batch lookup
// (RLS: outside the scope = NOT_FOUND), the use case and the reload of the batch see the same rows, and no session advisory
// lock is taken (the API reaches Postgres through PgBouncer in transaction mode, docs/database.md). The CLI paths are not
// touched.

const (
	// MinReasonLen is the shortest audited reason of cancel/retry/resend (runes, after trimming; D-123 (5)).
	MinReasonLen = 5
	// MaxReasonLen is the longest one.
	MaxReasonLen = 500

	auditRetry    = "DISTRIBUTION_RETRY"
	auditSchedule = "DISTRIBUTION_SCHEDULE"
	keyReason     = "alasan"
)

// inTx is a run.TxRunner that runs every callback in one transaction that is already open (scope already set). Options and
// the advisory lock are the outer transaction's business.
type inTx struct{ tx *sql.Tx }

func (t inTx) ScopedTx(_ context.Context, fn func(tx *sql.Tx) error) error { return fn(t.tx) }

func (t inTx) ScopedTxOpts(_ context.Context, _ *sql.TxOptions, fn func(tx *sql.Tx) error) error {
	return fn(t.tx)
}

func (t inTx) ScopedTxOptsLocked(_ context.Context, _ *sql.TxOptions, _, _ string, fn func(tx *sql.Tx) error) error {
	return fn(t.tx)
}

// within returns a copy of s whose use cases run inside tx.
func (s *Service) within(tx *sql.Tx) *Service {
	c := *s
	c.DB = inTx{tx: tx}
	return &c
}

var _ run.TxRunner = inTx{}

// CheckReason trims a reason and enforces MinReasonLen..MaxReasonLen runes (VALIDATION).
func CheckReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(r); n < MinReasonLen || n > MaxReasonLen {
		return "", apperr.New(apperr.CodeValidation, fmt.Sprintf("alasan wajib %d..%d karakter", MinReasonLen, MaxReasonLen),
			map[string]string{"field": "reason"})
	}
	return r, nil
}

// Created is the result of CreateQueued: the pre-check counts and the new batch.
type Created struct {
	CreateResult
	Batch Batch
}

// CreateQueued is Create for the API: SLIP_GAJI of an APPROVED/CLOSED period only (AllowOpen is never honored), an
// optional schedule (zero = due now), in a REPEATABLE READ transaction without the session lock. A concurrent create of
// the same period loses on uix_pdb_active (CONFLICT) or on the snapshot (RUN_IN_PROGRESS, retry).
func (s *Service) CreateQueued(ctx context.Context, q report.Query, o CreateOptions, scheduledAt time.Time) (Created, error) {
	var out Created
	q.AllowOpen = false
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		out = Created{}
		res, err := s.within(tx).Create(ctx, q, o)
		if err != nil {
			return err
		}
		out.CreateResult = res
		if !scheduledAt.IsZero() {
			at := scheduledAt.UTC()
			if _, err := tx.ExecContext(ctx, `UPDATE payroll.pyr_distribution_batch SET pdb_scheduled_at=$2 WHERE pdb_id=$1`, res.BatchID, at); err != nil {
				return fmt.Errorf("schedule batch: %w", err)
			}
			if err := s.audit(ctx, tx, q.CompanyID, q.Division, auditSchedule, res.BatchID,
				map[string]any{"date": at.Format(time.RFC3339)}); err != nil {
				return err
			}
		}
		out.Batch, err = loadBatch(ctx, tx, res.BatchID)
		return err
	})
	if errors.Is(err, ErrNoTemplate) {
		return Created{}, apperr.New(apperr.CodeBusinessRule, err.Error(), nil)
	}
	return out, busy(queueErr(err))
}

// writableBatch locks the batch row (it serializes the queue writes of one batch: under READ COMMITTED the next writer
// waits, under REPEATABLE READ it fails with 40001, mapped by busy to RUN_IN_PROGRESS "ulangi") and returns it with its
// period query. Outside
// the scope or missing = NOT_FOUND (RLS); not SLIP_GAJI, CANCELLED or SUPERSEDED = BUSINESS_RULE.
func writableBatch(ctx context.Context, tx *sql.Tx, id int64) (Batch, report.Query, error) {
	res, err := tx.ExecContext(ctx, `UPDATE payroll.pyr_distribution_batch SET pdb_status=pdb_status WHERE pdb_id=$1`, id)
	if err != nil {
		return Batch{}, report.Query{}, fmt.Errorf("lock batch: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return Batch{}, report.Query{}, errBatchNotFound()
	}
	b, err := loadBatch(ctx, tx, id)
	if err != nil {
		return Batch{}, report.Query{}, err
	}
	switch {
	case b.DocType != DocType:
		return Batch{}, report.Query{}, apperr.New(apperr.CodeBusinessRule, "hanya batch "+DocType+" yang dapat diubah dari API", nil)
	case b.Status == StCancelled || b.Status == StSuperseded:
		return Batch{}, report.Query{}, apperr.New(apperr.CodeBusinessRule, fmt.Sprintf("batch %d sudah berstatus %s", id, b.Status), nil)
	}
	return b, report.Query{CompanyID: b.CompanyID, Division: b.Division, YYMM: b.YYMM}, nil
}

// CancelBatch cancels a batch by id (Cancel, reason audited) and returns it.
func (s *Service) CancelBatch(ctx context.Context, id int64, reason string) (Batch, error) {
	reason, err := CheckReason(reason)
	if err != nil {
		return Batch{}, err
	}
	var b Batch
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		_, q, err := writableBatch(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := s.within(tx).Cancel(ctx, q, id, reason); err != nil {
			return err
		}
		b, err = loadBatch(ctx, tx, id)
		return err
	})
	return b, queueErr(err)
}

// RetryFailed queues the FAILED and FAILED_FINAL items of a batch again, due now (attempts and last_error stay recorded),
// reopens a DONE batch and audits the reason with the counts (allowlisted audit keys: jumlah = all, failed = FAILED, the
// rest were FAILED_FINAL). Only the latest item of each NIK counts: an older failed item whose NIK was resent since
// (pdi_resend_of_item_id chain) is history and is never queued again, so a retry cannot mail a slip twice. The batch must
// still belong to the ACTIVE run of an APPROVED/CLOSED period; nothing to retry = BUSINESS_RULE.
func (s *Service) RetryFailed(ctx context.Context, id int64, reason string) (Batch, int, error) {
	reason, err := CheckReason(reason)
	if err != nil {
		return Batch{}, 0, err
	}
	var b Batch
	var n int
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		before, q, err := writableBatch(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := loadBatchSource(ctx, tx, id, q, "retry", report.SlipConfig{}); err != nil {
			return err
		}
		failed, final, err := s.requeueFailed(ctx, tx, id)
		if err != nil {
			return err
		}
		if n = failed + final; n == 0 {
			return apperr.New(apperr.CodeBusinessRule, fmt.Sprintf("batch %d tidak punya item FAILED/FAILED_FINAL", id), nil)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE payroll.pyr_distribution_batch SET pdb_status='RUNNING', pdb_finished_at=NULL
WHERE pdb_id=$1 AND pdb_status='DONE'`, id); err != nil {
			return fmt.Errorf("reopen batch: %w", err)
		}
		if err := recount(ctx, tx, id); err != nil {
			return err
		}
		if err := s.auditChange(ctx, tx, q.CompanyID, q.Division, auditRetry, id, map[string]any{keyStatus: before.Status},
			map[string]any{keyReason: reason, "jumlah": failed + final, "failed": failed}); err != nil {
			return err
		}
		b, err = loadBatch(ctx, tx, id)
		return err
	})
	if err != nil {
		return Batch{}, 0, queueErr(err)
	}
	return b, n, nil
}

// requeueFailed moves the FAILED/FAILED_FINAL items of the batch that are the latest item of their NIK to QUEUED (due now)
// and counts them by old status. Older items of a NIK keep their status (history of a resend).
func (s *Service) requeueFailed(ctx context.Context, tx *sql.Tx, id int64) (failed, final int, err error) {
	err = tx.QueryRowContext(ctx, `WITH t AS (
  SELECT o.pdi_id, o.pdi_status FROM payroll.pyr_distribution_item o
  WHERE o.pdi_batch_id=$1 AND o.pdi_status IN ('FAILED','FAILED_FINAL')
    AND o.pdi_id = (SELECT max(x.pdi_id) FROM payroll.pyr_distribution_item x WHERE x.pdi_batch_id=$1 AND x.pdi_nik=o.pdi_nik)
  FOR UPDATE OF o),
u AS (
  UPDATE payroll.pyr_distribution_item i SET pdi_status='QUEUED', pdi_next_attempt_at=$2
  FROM t WHERE i.pdi_id=t.pdi_id RETURNING t.pdi_status AS old)
SELECT count(*) FILTER (WHERE old='FAILED'), count(*) FILTER (WHERE old='FAILED_FINAL') FROM u`, id, s.Now().UTC()).Scan(&failed, &final)
	if err != nil {
		return 0, 0, fmt.Errorf("requeue failed items: %w", err)
	}
	return failed, final, nil
}

// ResendItem queues a new item for the NIK of itemID (Resend: current address, reason audited, original kept). itemID must
// be the latest item of its NIK in the batch, so a repeated click on the same row cannot queue a second mail. Runs in a
// REPEATABLE READ transaction like Resend.
func (s *Service) ResendItem(ctx context.Context, itemID int64, reason string, allowDuplicateEmail bool) (Batch, int64, error) {
	reason, err := CheckReason(reason)
	if err != nil {
		return Batch{}, 0, err
	}
	var b Batch
	var newID int64
	err = s.DB.ScopedTxOpts(ctx, snapshot(), func(tx *sql.Tx) error {
		var batchID, latest int64
		var nik string
		err := tx.QueryRowContext(ctx, `SELECT i.pdi_batch_id, i.pdi_nik, (SELECT max(x.pdi_id) FROM payroll.pyr_distribution_item x
  WHERE x.pdi_batch_id=i.pdi_batch_id AND x.pdi_nik=i.pdi_nik) FROM payroll.pyr_distribution_item i WHERE i.pdi_id=$1`, itemID).
			Scan(&batchID, &nik, &latest)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.New(apperr.CodeNotFound, "item distribusi tidak ditemukan", nil)
		}
		if err != nil {
			return fmt.Errorf("read item: %w", err)
		}
		_, q, err := writableBatch(ctx, tx, batchID)
		if err != nil {
			return err
		}
		if latest != itemID {
			return apperr.New(apperr.CodeBusinessRule, fmt.Sprintf("item %d sudah dikirim ulang (item terbaru %d)", itemID, latest), nil)
		}
		newID, err = s.within(tx).Resend(ctx, ResendOptions{BatchID: batchID, NIK: nik, Reason: reason, Query: q,
			AllowDuplicateEmail: allowDuplicateEmail})
		if err != nil {
			return err
		}
		b, err = loadBatch(ctx, tx, batchID)
		return err
	})
	if err != nil {
		return Batch{}, 0, busy(queueErr(err))
	}
	return b, newID, nil
}

// busy rewords RUN_IN_PROGRESS from a REPEATABLE READ conflict (40001, mapped in postgres.scopedTx with a message about the
// period) for the distribution queue: another request changed the same batch or period at the same time.
func busy(err error) error {
	var ae *apperr.Error
	if errors.As(err, &ae) && ae.Code == apperr.CodeRunInProgress {
		return apperr.New(apperr.CodeRunInProgress, "batch distribusi ini baru saja diubah proses lain; muat ulang lalu ulangi", nil)
	}
	return err
}

// queueErr turns the plain refusals of Cancel/Resend/loadBatchSource (fmt.Errorf without a cause, e.g. "item NIK x masih
// QUEUED") into BUSINESS_RULE. Domain errors, wrapped errors (database, report sentinels) and driver/context errors pass
// through unchanged, so nothing internal is exposed as a business message.
func queueErr(err error) error {
	var ae *apperr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae), errors.Unwrap(err) != nil,
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, sql.ErrNoRows), errors.Is(err, sql.ErrTxDone), errors.Is(err, sql.ErrConnDone),
		errors.Is(err, driver.ErrBadConn), errors.Is(err, ErrNoTemplate), errors.Is(err, scope.ErrNoIdentity),
		errors.Is(err, report.ErrPeriodNotApproved), errors.Is(err, report.ErrNoRun), errors.Is(err, report.ErrNoRows):
		return err
	}
	if fmt.Sprintf("%T", err) != plainErrType {
		return err
	}
	return apperr.New(apperr.CodeBusinessRule, scrub(err.Error()), nil)
}

// plainErrType is the dynamic type of errors.New / fmt.Errorf without %w.
var plainErrType = fmt.Sprintf("%T", errors.New(""))
