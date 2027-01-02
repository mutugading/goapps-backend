package distribution

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
)

// Send-due (`mailer send-due`, D-123 (2)): the CronJob sends every slip batch that is due. A batch is due
// when it is DRAFT or RUNNING, its schedule (pdb_scheduled_at) is empty or past, and at least one item can be claimed now
// (QUEUED, FAILED whose retry time came, or SENDING whose lease ended: the same condition as claim). Batches of other
// companies, other doc types (THR/Bonus), CANCELLED, SUPERSEDED and DONE batches are never touched. Each batch is
// sent with Send, one at a time, under a per-batch advisory lock; a batch locked by another send-due is skipped.

// DueLockNS is the advisory lock namespace of one batch being sent by send-due; the key is the batch id.
const DueLockNS = "payroll.dist_send"

// Results of one due batch (DueResult.State).
const (
	DueOK       = "OK"        // Send ran (it may have sent nothing new)
	DueSkipLock = "SKIP_LOCK" // another send-due holds the batch
	DueError    = "ERROR"     // Send (or the lock) failed; Err has the scrubbed reason
)

// maxDueBatches caps one run so a runaway table cannot keep a CronJob busy forever; the rest comes with the next run.
const maxDueBatches = 200

// DueOptions selects the batches and bounds the run.
type DueOptions struct {
	CompanyID int16
	Division  string // "" = every division in the identity's scope
	// Limit is the maximum number of e-mails attempted in this run across all batches (0 = no limit).
	Limit int
	// SlipConfig carries the PII key (required) and the slip settings, as for Send.
	SlipConfig report.SlipConfig
}

// DueBatch is one batch selected by SendDue.
type DueBatch struct {
	ID    int64
	Query report.Query
}

// DueResult is the outcome of one due batch. It never holds an e-mail address or a NIK.
type DueResult struct {
	Batch DueBatch
	State string
	Send  SendResult
	Err   string
}

// Line is the one-line stdout summary of the batch.
func (r DueResult) Line() string {
	l := fmt.Sprintf("batch=%d yymm=%d divisi=%s hasil=%s terkirim=%d gagal=%d gagal_final=%d menunggu_retry=%d",
		r.Batch.ID, r.Batch.Query.YYMM, r.Batch.Query.Division, r.State, r.Send.Sent, r.Send.Failed, r.Send.FinalFailed, r.Send.Waiting)
	if r.Err != "" {
		l += " error=" + r.Err
	}
	return l
}

// SendDue sends every due batch of o.CompanyID in the scope of the identity in ctx. It returns one result per batch
// handled and, when at least one batch failed, an error after all batches were tried (so the CronJob shows red but one
// bad batch does not hold back the others).
func (s *Service) SendDue(ctx context.Context, o DueOptions) ([]DueResult, error) {
	o.SlipConfig.PIIKey = strings.TrimSpace(o.SlipConfig.PIIKey)
	if o.SlipConfig.PIIKey == "" {
		return nil, fmt.Errorf("send-due: %w", report.ErrNoPIIKey)
	}
	return runDue(ctx, dueDeps{list: s.listDue, lock: s.tryLockBatch, send: s.Send}, o)
}

// dueDeps are the three effects of SendDue, replaceable in unit tests.
type dueDeps struct {
	list func(ctx context.Context, o DueOptions) ([]DueBatch, error)
	lock func(ctx context.Context, batch int64) (unlock func(), ok bool, err error)
	send func(ctx context.Context, o SendOptions) (SendResult, error)
}

func runDue(ctx context.Context, d dueDeps, o DueOptions) ([]DueResult, error) {
	batches, err := d.list(ctx, o)
	if err != nil {
		return nil, err
	}
	var out []DueResult
	failed, remaining := 0, o.Limit
	for _, b := range batches {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if o.Limit > 0 && remaining <= 0 {
			break
		}
		r := DueResult{Batch: b}
		unlock, ok, err := d.lock(ctx, b.ID)
		switch {
		case err != nil:
			r.State, r.Err = DueError, scrub(err.Error())
		case !ok:
			r.State = DueSkipLock
		default:
			so := SendOptions{BatchID: b.ID, Query: b.Query, SlipConfig: o.SlipConfig}
			if o.Limit > 0 {
				so.Limit = remaining
			}
			res, serr := d.send(ctx, so)
			unlock()
			r.Send, r.State = res, DueOK
			if serr != nil {
				r.State, r.Err = DueError, scrub(serr.Error())
			}
			remaining -= res.Sent + res.Failed + res.FinalFailed
		}
		if r.State == DueError {
			failed++
		}
		out = append(out, r)
	}
	if failed > 0 {
		return out, fmt.Errorf("send-due: %d dari %d batch gagal", failed, len(out))
	}
	return out, nil
}

// listDue reads the due batches through RLS (the identity's scopes), oldest batch first.
func (s *Service) listDue(ctx context.Context, o DueOptions) ([]DueBatch, error) {
	var out []DueBatch
	now := s.Now().UTC()
	err := s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		out = out[:0]
		rows, err := tx.QueryContext(ctx, `SELECT b.pdb_id, b.pdb_division::text, b.pdb_yymm
FROM payroll.pyr_distribution_batch b
WHERE b.pdb_company_id=$1 AND ($2::text = '' OR b.pdb_division=$2::text) AND b.pdb_doc_type=$3 AND b.pdb_yymm IS NOT NULL
  AND b.pdb_status IN ('DRAFT','RUNNING') AND (b.pdb_scheduled_at IS NULL OR b.pdb_scheduled_at <= $4)
  AND EXISTS (SELECT 1 FROM payroll.pyr_distribution_item i WHERE i.pdi_batch_id=b.pdb_id
              AND i.pdi_status IN ('QUEUED','FAILED','SENDING') AND COALESCE(i.pdi_next_attempt_at, $4) <= $4)
ORDER BY b.pdb_id LIMIT $5`, o.CompanyID, o.Division, DocType, now, maxDueBatches)
		if err != nil {
			return fmt.Errorf("due batches: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			b := DueBatch{Query: report.Query{CompanyID: o.CompanyID}}
			if err := rows.Scan(&b.ID, &b.Query.Division, &b.Query.YYMM); err != nil {
				return fmt.Errorf("scan due batch: %w", err)
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

// connGetter is what a *postgres.DB offers through its embedded *sql.DB: a dedicated connection for a session lock.
type connGetter interface {
	Conn(ctx context.Context) (*sql.Conn, error)
}

// tryLockBatch takes the session advisory lock (DueLockNS, batch id) without waiting. It needs a direct database
// connection, not PgBouncer in transaction mode (the CronJob uses the direct DSN like the other CLI jobs).
func (s *Service) tryLockBatch(ctx context.Context, batch int64) (func(), bool, error) {
	cg, ok := s.DB.(connGetter)
	if !ok {
		return nil, false, errors.New("lock batch: koneksi database tidak mendukung lock sesi")
	}
	conn, err := cg.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("lock batch: %w", err)
	}
	key := fmt.Sprint(batch)
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1), hashtext($2))`, DueLockNS, key).Scan(&got); err != nil {
		_ = conn.Close() //nolint:errcheck // the lock query already failed
		return nil, false, fmt.Errorf("lock batch: %w", err)
	}
	if !got {
		_ = conn.Close() //nolint:errcheck // nothing was locked
		return nil, false, nil
	}
	return func() {
		// ctx may be cancelled already (SIGTERM); the lock must still be released.
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(uctx, `SELECT pg_advisory_unlock(hashtext($1), hashtext($2))`, DueLockNS, key); err != nil {
			log.Error().Err(err).Str("lock", DueLockNS).Msg("advisory unlock failed; discarding connection")
			_ = conn.Raw(func(any) error { return driver.ErrBadConn }) //nolint:errcheck // marks the connection bad so the pool drops it
		}
		if err := conn.Close(); err != nil {
			log.Warn().Err(err).Msg("close batch lock connection")
		}
	}, true, nil
}
