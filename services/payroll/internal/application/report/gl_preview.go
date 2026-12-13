package report

import (
	"context"
	"database/sql"
	"errors"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// GLPreview is the GAJI journal of a period for the API preview (D-97 (3)(4)): either the valid journal (Problems
// empty) or the problems that stop it (Journal has no rows). Problems carry NIKs for the caller only; they are never
// logged or audited.
type GLPreview struct {
	Journal  GLJournal
	Problems []GLProblem
}

// PreviewGL builds the GAJI journal of the ACTIVE run like ExportGL, without the advisory lock and without recording
// pyr_gl_export (D-97 (4)). The period must be APPROVED/CLOSED (q.AllowOpen is ignored). A *GLError is not an error
// here: its problems are returned with a nil error. One REPORT_EXPORT audit row (jenis=gl, format=preview, via=api,
// counts only) is written in the same snapshot transaction. ErrNoRun, ErrPeriodNotApproved and ErrNoBookRate pass
// through for the caller to map.
func (s *Service) PreviewGL(ctx context.Context, q Query) (GLPreview, error) {
	var p GLPreview
	id, ok := scope.FromContext(ctx)
	if !ok || id.UserID == "" {
		return p, ErrNoActor
	}
	q.AllowOpen = false
	q.Extra = map[string]any{keyVia: viaAPI, "format": "preview"}
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		p = GLPreview{}
		st, runID, err := glRun(ctx, tx, q)
		if err != nil {
			return err
		}
		in, err := loadGLInput(ctx, tx, q, runID)
		var ge *GLError
		if errors.As(err, &ge) { // GL_LAYOUT_INVALID from the layout read: a problem, like those of BuildGL
			p.Problems = ge.Problems
			return s.writeAudit(ctx, tx, q, "gl", 0, map[string]any{keyNIK: 0, keyPeriodStatus: st})
		}
		if err != nil {
			return err
		}
		j, err := BuildGL(in)
		switch {
		case errors.As(err, &ge):
			p.Problems = ge.Problems
		case err != nil:
			return err
		default:
			p.Journal = j
		}
		// baris = journal rows (0 when problems stop it); nik = NIK count, never the NIKs themselves
		return s.writeAudit(ctx, tx, q, "gl", len(p.Journal.Rows), map[string]any{keyNIK: len(in.Heads), keyPeriodStatus: st})
	})
	if err != nil {
		return GLPreview{}, err
	}
	return p, nil
}
