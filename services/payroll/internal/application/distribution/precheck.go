package distribution

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
)

// auditPrecheck is the audit action of a read-only pre-check (D-99 (3)).
const auditPrecheck = "DISTRIBUTION_PRECHECK"

// PrecheckResult is what Create would do on the same data (counts and NIK lists) plus the live batch already there.
type PrecheckResult struct {
	CreateResult
	// ExistingBatchID is the newest live (not CANCELLED/SUPERSEDED) batch of the same document and period, 0 = none. Create
	// would supersede it (stale run) or refuse (ErrBatchExists); the pre-check only reports it, it is not an error.
	ExistingBatchID int64
}

// Precheck classifies the ACTIVE run of q exactly like Create (same period rule, same loadEmployees, same classifyAll)
// but writes nothing except one DISTRIBUTION_PRECHECK audit row with the counts (no NIK, no address). It runs in a
// snapshot transaction without the create lock: it never inserts or supersedes. AllowOpen is never honored, so an
// un-approved period fails with report.ErrPeriodNotApproved like Create.
func (s *Service) Precheck(ctx context.Context, q report.Query, o CreateOptions) (PrecheckResult, error) {
	var res PrecheckResult
	q.AllowOpen = false
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		res = PrecheckResult{}
		return s.precheckInTx(ctx, tx, q, o, &res)
	})
	if err != nil {
		return PrecheckResult{}, err
	}
	return res, nil
}

func (s *Service) precheckInTx(ctx context.Context, tx *sql.Tx, q report.Query, o CreateOptions, res *PrecheckResult) error {
	src, err := report.LoadSlipSource(ctx, tx, q, report.SlipConfig{})
	if err != nil {
		return err
	}
	if _, res.ExistingBatchID, err = activeBatches(ctx, tx, q); err != nil {
		return err
	}
	if _, _, err = loadMailTemplate(ctx, tx, q.CompanyID); err != nil { // Create needs it too
		return err
	}
	emps, err := loadEmployees(ctx, tx, q)
	if err != nil {
		return err
	}
	if err := classifyAll(src, emps, o, &res.CreateResult, nil); err != nil {
		return err
	}
	key := ""
	if res.ExistingBatchID > 0 {
		key = strconv.FormatInt(res.ExistingBatchID, 10)
	}
	return s.Audit.Write(ctx, tx, audit.Entry{CompanyID: q.CompanyID, Division: q.Division, Action: auditPrecheck,
		Entity: auditEntity, EntityKey: key, After: map[string]any{
			"yymm": q.YYMM, "total": res.Total, "queued": res.Queued, "tanpa_email": res.NoEmail,
			"tanpa_password": res.NoBirthDate, "email_ganda": res.Dup, "allow_duplicate_email": o.AllowDuplicateEmail,
			"batch_ada": res.ExistingBatchID > 0}})
}
