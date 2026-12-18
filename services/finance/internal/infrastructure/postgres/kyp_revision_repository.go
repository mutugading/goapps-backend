package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/kyp"
)

// kypQuerier is the read side shared by *sql.DB and *sql.Tx.
type kypQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// GetRevision returns the full content of one revision (header, materials, steps
// with inputs/machines/params, packing). Machines are ordered by machine code.
// The five reads run in one read-only REPEATABLE READ transaction, so a concurrent
// SaveDraft cannot commit between them.
func (r *KypDocumentRepository) GetRevision(ctx context.Context, kypID int64, revNo int32) (*kyp.Revision, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin kyp revision read: %w", err)
	}
	rev, err := readRevision(ctx, tx, kypID, revNo)
	if err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return nil, errors.Join(err, fmt.Errorf("rollback kyp revision read: %w", rbErr))
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit kyp revision read: %w", err)
	}
	return rev, nil
}

// readRevision loads a revision with q (a transaction for a consistent snapshot).
func readRevision(ctx context.Context, q kypQuerier, kypID int64, revNo int32) (*kyp.Revision, error) {
	rev, err := loadRevisionHead(ctx, q, kypID, revNo)
	if err != nil {
		return nil, err
	}
	if rev.Materials, err = loadMaterials(ctx, q, rev.ID); err != nil {
		return nil, err
	}
	if rev.Steps, err = loadSteps(ctx, q, rev.ID); err != nil {
		return nil, err
	}
	return rev, nil
}

// stepAt returns the slice index of stepID; a step outside the loaded set is an error,
// never a silent fallback to index 0.
func stepAt(index map[int64]int, stepID int64) (int, error) {
	i, ok := index[stepID]
	if !ok {
		return 0, fmt.Errorf("kyp step %d is not part of the loaded revision", stepID)
	}
	return i, nil
}

func loadRevisionHead(ctx context.Context, q kypQuerier, kypID int64, revNo int32) (*kyp.Revision, error) {
	var (
		rev                kyp.Revision
		status             string
		classCode, devDate sql.NullString
		descDisplay, srNo  sql.NullString
		custCode, custName sql.NullString
		weight             sql.NullString
		packX, packY       sql.NullFloat64
		releasedAt         sql.NullTime
		releasedBy         sql.NullString
		a                  kypAudit
	)
	err := q.QueryRowContext(ctx, `
		SELECT rv.revision_id, rv.kyp_id, h.name, rv.rev_no, rv.status,
		       rv.classification_code, COALESCE(cl.name, ''), to_char(rv.development_date, 'YYYY-MM-DD'),
		       rv.product_description, rv.product_desc_display, rv.sr_no, rv.customer_code, rv.customer_name,
		       rv.notes, rv.final_description, rv.packing_weight_kg::text, rv.packing_pos_x, rv.packing_pos_y,
		       rv.released_at, rv.released_by,
		       rv.created_at, rv.created_by, rv.updated_at, rv.updated_by
		FROM kyp_revision rv
		JOIN kyp_head h ON h.kyp_id = rv.kyp_id
		LEFT JOIN kyp_classification cl ON cl.code = rv.classification_code
		WHERE rv.kyp_id = $1 AND rv.rev_no = $2`, kypID, revNo).Scan(
		&rev.ID, &rev.KypID, &rev.KypName, &rev.RevNo, &status,
		&classCode, &rev.Header.ClassificationName, &devDate,
		&rev.Header.ProductDescription, &descDisplay, &srNo, &custCode, &custName,
		&rev.Notes, &rev.Packing.FinalDescription, &weight, &packX, &packY,
		&releasedAt, &releasedBy, &a.createdAt, &a.createdBy, &a.updatedAt, &a.updatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, kyp.ErrRevisionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get kyp revision: %w", err)
	}
	rev.Status = kyp.RevisionStatus(status)
	rev.Header.ClassificationCode, rev.Header.DevelopmentDate = classCode.String, devDate.String
	rev.Header.ProductDescDisplay, rev.Header.SrNo = descDisplay.String, srNo.String
	rev.Header.CustomerCode, rev.Header.CustomerName = custCode.String, custName.String
	rev.Packing.PackingWeightKg = trimDecimal(weight)
	rev.Packing.PositionX, rev.Packing.PositionY = packX.Float64, packY.Float64
	rev.ReleasedAt, rev.ReleasedBy = nullTimePtr(releasedAt), releasedBy.String
	rev.Audit = a.domain()
	return &rev, nil
}

func loadMaterials(ctx context.Context, q kypQuerier, revisionID int64) ([]kyp.Material, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.material_id, m.ref_key, m.group_no, m.material_type_code, COALESCE(t.name, ''), m.suitable_line,
		       m.denier, m.filament, m.luster, m.shade_name, m.cross_section, m.trial_code, m.item_code, m.sort_order,
		       COALESCE(m.position_x, 0), COALESCE(m.position_y, 0)
		FROM kyp_material m LEFT JOIN kyp_material_type t ON t.code = m.material_type_code
		WHERE m.revision_id = $1 ORDER BY m.group_no, m.sort_order, m.material_id`, revisionID)
	if err != nil {
		return nil, fmt.Errorf("load kyp materials: %w", err)
	}
	defer closeRows(rows)
	out := []kyp.Material{}
	for rows.Next() {
		var m kyp.Material
		if err := rows.Scan(&m.ID, &m.RefKey, &m.GroupNo, &m.MaterialTypeCode, &m.MaterialTypeName, &m.SuitableLine,
			&m.Denier, &m.Filament, &m.Luster, &m.ShadeName, &m.CrossSection, &m.TrialCode, &m.ItemCode, &m.SortOrder,
			&m.PositionX, &m.PositionY); err != nil {
			return nil, fmt.Errorf("scan kyp material: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate kyp materials: %w", err)
	}
	return out, nil
}

func loadSteps(ctx context.Context, q kypQuerier, revisionID int64) ([]kyp.Step, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT s.step_id, s.label, s.process_type_code, COALESCE(p.name, ''), s.sort_order, s.output_text,
		       s.tpm::text, COALESCE(s.twist_direction, ''), s.notes, COALESCE(s.position_x, 0), COALESCE(s.position_y, 0)
		FROM kyp_step s LEFT JOIN kyp_process_type p ON p.code = s.process_type_code
		WHERE s.revision_id = $1 ORDER BY s.sort_order, s.label`, revisionID)
	if err != nil {
		return nil, fmt.Errorf("load kyp steps: %w", err)
	}
	defer closeRows(rows)
	steps := []kyp.Step{}
	index := map[int64]int{}
	for rows.Next() {
		var (
			s     kyp.Step
			tpm   sql.NullString
			twist string
		)
		if err := rows.Scan(&s.ID, &s.Label, &s.ProcessTypeCode, &s.ProcessTypeName, &s.SortOrder, &s.OutputText,
			&tpm, &twist, &s.Notes, &s.PositionX, &s.PositionY); err != nil {
			return nil, fmt.Errorf("scan kyp step: %w", err)
		}
		s.TPM, s.TwistDirection = trimDecimal(tpm), kyp.TwistDirection(twist)
		s.Inputs, s.Machines, s.Params = []kyp.StepInput{}, []kyp.StepMachine{}, []kyp.StepParam{}
		index[s.ID] = len(steps)
		steps = append(steps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate kyp steps: %w", err)
	}
	if len(steps) == 0 {
		return steps, nil
	}
	if err := loadInputs(ctx, q, revisionID, steps, index); err != nil {
		return nil, err
	}
	if err := loadMachines(ctx, q, revisionID, steps, index); err != nil {
		return nil, err
	}
	return steps, loadParams(ctx, q, revisionID, steps, index)
}

func loadInputs(ctx context.Context, q kypQuerier, revisionID int64, steps []kyp.Step, index map[int64]int) error {
	rows, err := q.QueryContext(ctx, `
		SELECT i.step_id, CASE WHEN i.source_material_id IS NOT NULL THEN 'MATERIAL' ELSE 'STEP' END,
		       COALESCE(m.ref_key, s.label), COALESCE(i.position, ''), i.ends, i.sort_order
		FROM kyp_step_input i
		LEFT JOIN kyp_material m ON m.material_id = i.source_material_id
		LEFT JOIN kyp_step s ON s.step_id = i.source_step_id
		WHERE i.revision_id = $1 ORDER BY i.step_id, i.sort_order, i.input_id`, revisionID)
	if err != nil {
		return fmt.Errorf("load kyp step inputs: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var (
			stepID        int64
			src, position string
			in            kyp.StepInput
		)
		if err := rows.Scan(&stepID, &src, &in.SourceRef, &position, &in.Ends, &in.SortOrder); err != nil {
			return fmt.Errorf("scan kyp step input: %w", err)
		}
		in.SourceType, in.Position = kyp.SourceType(src), kyp.Position(position)
		i, err := stepAt(index, stepID)
		if err != nil {
			return err
		}
		steps[i].Inputs = append(steps[i].Inputs, in)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate kyp step inputs: %w", err)
	}
	return nil
}

// loadMachines reads step machines ordered by machine code (kyp_step_machine has no sort order).
func loadMachines(ctx context.Context, q kypQuerier, revisionID int64, steps []kyp.Step, index map[int64]int) error {
	rows, err := q.QueryContext(ctx, `
		SELECT sm.step_id, sm.machine_id::text, COALESCE(mc.mc_code, ''), COALESCE(mc.mc_name, '')
		FROM kyp_step_machine sm
		JOIN kyp_step s ON s.step_id = sm.step_id
		LEFT JOIN mst_machine mc ON mc.mc_id = sm.machine_id
		WHERE s.revision_id = $1 ORDER BY sm.step_id, mc.mc_code, sm.machine_id`, revisionID)
	if err != nil {
		return fmt.Errorf("load kyp step machines: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var (
			stepID int64
			m      kyp.StepMachine
		)
		if err := rows.Scan(&stepID, &m.MachineID, &m.MachineCode, &m.MachineName); err != nil {
			return fmt.Errorf("scan kyp step machine: %w", err)
		}
		i, err := stepAt(index, stepID)
		if err != nil {
			return err
		}
		steps[i].Machines = append(steps[i].Machines, m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate kyp step machines: %w", err)
	}
	return nil
}

func loadParams(ctx context.Context, q kypQuerier, revisionID int64, steps []kyp.Step, index map[int64]int) error {
	rows, err := q.QueryContext(ctx, `
		SELECT p.step_id, p.label, p.value, p.unit, p.sort_order
		FROM kyp_step_param p JOIN kyp_step s ON s.step_id = p.step_id
		WHERE s.revision_id = $1 ORDER BY p.step_id, p.sort_order, p.param_id`, revisionID)
	if err != nil {
		return fmt.Errorf("load kyp step params: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var (
			stepID int64
			p      kyp.StepParam
		)
		if err := rows.Scan(&stepID, &p.Label, &p.Value, &p.Unit, &p.SortOrder); err != nil {
			return fmt.Errorf("scan kyp step param: %w", err)
		}
		i, err := stepAt(index, stepID)
		if err != nil {
			return err
		}
		steps[i].Params = append(steps[i].Params, p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate kyp step params: %w", err)
	}
	return nil
}

// SaveDraft replaces the whole content of a DRAFT revision in one transaction (KD-03)
// and returns it as read back inside that transaction. The head row is locked first,
// the same lock K005 release/create-revision take.
func (r *KypDocumentRepository) SaveDraft(ctx context.Context, kypID int64, revNo int32, c kyp.Content, actor string) (*kyp.Revision, error) {
	var saved *kyp.Revision
	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		revisionID, err := lockDraft(ctx, tx, kypID, revNo)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if err := saveRevisionHeader(ctx, tx, revisionID, c, actor, now); err != nil {
			return err
		}
		// Children cascade: inputs, machines and params go with their steps/materials.
		if _, err := tx.ExecContext(ctx, `DELETE FROM kyp_step WHERE revision_id = $1`, revisionID); err != nil {
			return fmt.Errorf("clear kyp steps: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kyp_material WHERE revision_id = $1`, revisionID); err != nil {
			return fmt.Errorf("clear kyp materials: %w", err)
		}
		matIDs, err := insertMaterials(ctx, tx, revisionID, c.Materials)
		if err != nil {
			return err
		}
		stepIDs, err := insertSteps(ctx, tx, revisionID, c.Steps)
		if err != nil {
			return err
		}
		if err := insertStepChildren(ctx, tx, revisionID, c.Steps, matIDs, stepIDs); err != nil {
			return err
		}
		if err := touchHead(ctx, tx, kypID, actor, now); err != nil {
			return err
		}
		saved, err = readRevision(ctx, tx, kypID, revNo)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("save kyp revision: %w", kypMapWriteErr(err))
	}
	return saved, nil
}

// lockHead locks the kyp_head row (FOR UPDATE, or FOR SHARE when shared) so that save, release,
// create-revision and delete of one KYP are serialized; ErrKypNotFound when it does not exist.
func lockHead(ctx context.Context, tx *sql.Tx, kypID int64, shared bool) error {
	mode := "UPDATE"
	if shared {
		mode = "SHARE"
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT kyp_id FROM kyp_head WHERE kyp_id = $1 FOR `+mode, kypID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return kyp.ErrKypNotFound
	}
	if err != nil {
		return fmt.Errorf("lock kyp head: %w", err)
	}
	return nil
}

// lockRevision locks one revision row and returns its id and status; ErrRevisionNotFound.
func lockRevision(ctx context.Context, tx *sql.Tx, kypID int64, revNo int32) (int64, kyp.RevisionStatus, error) {
	var (
		revisionID int64
		status     string
	)
	err := tx.QueryRowContext(ctx, `SELECT revision_id, status FROM kyp_revision WHERE kyp_id = $1 AND rev_no = $2 FOR UPDATE`,
		kypID, revNo).Scan(&revisionID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", kyp.ErrRevisionNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("lock kyp revision: %w", err)
	}
	return revisionID, kyp.RevisionStatus(status), nil
}

// lockDraft locks the head, then returns the revision id when it is a DRAFT.
func lockDraft(ctx context.Context, tx *sql.Tx, kypID int64, revNo int32) (int64, error) {
	if err := lockHead(ctx, tx, kypID, false); err != nil {
		return 0, err
	}
	revisionID, status, err := lockRevision(ctx, tx, kypID, revNo)
	if err != nil {
		return 0, err
	}
	if err := status.EnsureEditable(); err != nil {
		return 0, err
	}
	return revisionID, nil
}

func saveRevisionHeader(ctx context.Context, tx *sql.Tx, revisionID int64, c kyp.Content, actor string, now time.Time) error {
	h, p := c.Header, c.Packing
	_, err := tx.ExecContext(ctx, `UPDATE kyp_revision SET classification_code = $2, development_date = $3,
		product_description = $4, product_desc_display = $5, sr_no = $6, customer_code = $7, customer_name = $8,
		notes = $9, final_description = $10, packing_weight_kg = $11, packing_pos_x = $12, packing_pos_y = $13,
		updated_at = $14, updated_by = $15 WHERE revision_id = $1`,
		revisionID, nullIfEmpty(h.ClassificationCode), nullIfEmpty(h.DevelopmentDate), h.ProductDescription,
		nullIfEmpty(h.ProductDescDisplay), nullIfEmpty(h.SrNo), nullIfEmpty(h.CustomerCode), nullIfEmpty(h.CustomerName),
		c.Notes, p.FinalDescription, nullIfEmpty(p.PackingWeightKg), p.PositionX, p.PositionY, now, actor)
	if err != nil {
		return fmt.Errorf("update kyp revision header: %w", err)
	}
	return nil
}

func insertMaterials(ctx context.Context, tx *sql.Tx, revisionID int64, materials []kyp.Material) (map[string]int64, error) {
	ids := make(map[string]int64, len(materials))
	for _, m := range materials {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO kyp_material (revision_id, ref_key, group_no, material_type_code,
			suitable_line, denier, filament, luster, shade_name, cross_section, trial_code, item_code, sort_order,
			position_x, position_y) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING material_id`,
			revisionID, m.RefKey, m.GroupNo, m.MaterialTypeCode, m.SuitableLine, m.Denier, m.Filament, m.Luster,
			m.ShadeName, m.CrossSection, m.TrialCode, m.ItemCode, m.SortOrder, m.PositionX, m.PositionY).Scan(&id); err != nil {
			return nil, fmt.Errorf("insert kyp material %s: %w", m.RefKey, err)
		}
		ids[strings.ToLower(m.RefKey)] = id
	}
	return ids, nil
}

func insertSteps(ctx context.Context, tx *sql.Tx, revisionID int64, steps []kyp.Step) (map[string]int64, error) {
	ids := make(map[string]int64, len(steps))
	for _, s := range steps {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO kyp_step (revision_id, label, process_type_code, sort_order,
			output_text, tpm, twist_direction, notes, position_x, position_y)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING step_id`,
			revisionID, s.Label, s.ProcessTypeCode, s.SortOrder, s.OutputText, nullIfEmpty(s.TPM),
			nullIfEmpty(string(s.TwistDirection)), s.Notes, s.PositionX, s.PositionY).Scan(&id); err != nil {
			return nil, fmt.Errorf("insert kyp step %s: %w", s.Label, err)
		}
		ids[strings.ToUpper(s.Label)] = id
	}
	return ids, nil
}

func insertStepChildren(ctx context.Context, tx *sql.Tx, revisionID int64, steps []kyp.Step, matIDs, stepIDs map[string]int64) error {
	for _, s := range steps {
		stepID := stepIDs[strings.ToUpper(s.Label)]
		for _, in := range s.Inputs {
			var matID, srcStepID sql.NullInt64
			if in.SourceType == kyp.SourceMaterial {
				matID = sql.NullInt64{Int64: matIDs[strings.ToLower(in.SourceRef)], Valid: true}
			} else {
				srcStepID = sql.NullInt64{Int64: stepIDs[strings.ToUpper(in.SourceRef)], Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO kyp_step_input (revision_id, step_id, source_material_id,
				source_step_id, position, ends, sort_order) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
				revisionID, stepID, matID, srcStepID, nullIfEmpty(string(in.Position)), in.Ends, in.SortOrder); err != nil {
				return fmt.Errorf("insert kyp step input %s<-%s: %w", s.Label, in.SourceRef, err)
			}
		}
		for _, m := range s.Machines {
			if _, err := tx.ExecContext(ctx, `INSERT INTO kyp_step_machine (step_id, machine_id) VALUES ($1, $2::uuid)`,
				stepID, m.MachineID); err != nil {
				return fmt.Errorf("insert kyp step machine %s: %w", s.Label, err)
			}
		}
		for _, p := range s.Params {
			if _, err := tx.ExecContext(ctx, `INSERT INTO kyp_step_param (step_id, label, value, unit, sort_order)
				VALUES ($1,$2,$3,$4,$5)`, stepID, p.Label, p.Value, p.Unit, p.SortOrder); err != nil {
				return fmt.Errorf("insert kyp step param %s: %w", s.Label, err)
			}
		}
	}
	return nil
}
