package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/mutugading/goapps-backend/services/ppc/internal/domain/mlrmatch"
)

// ErrMlrEntryNotFound is returned when a pin/unpin targets an unknown MLR entry.
var ErrMlrEntryNotFound = errors.New("mlr entry not found")

// ErrMlrPlanItemNotFound is returned when a pin targets an unknown plan item.
var ErrMlrPlanItemNotFound = errors.New("plan item not found")

// MlrMatchRepository reads matcher input and writes match results on
// mlr_entry_staging (PL005, PLD-03). The ETL never touches these columns.
type MlrMatchRepository struct {
	db *DB
}

// NewMlrMatchRepository builds the matcher repository.
func NewMlrMatchRepository(db *DB) *MlrMatchRepository {
	return &MlrMatchRepository{db: db}
}

// ListEntriesToMatch returns status-5 TXT/SPG entries dated on or after since
// that are not PINNED, with the PPC machine (id, group) joined by number + area.
func (r *MlrMatchRepository) ListEntriesToMatch(ctx context.Context, since time.Time) ([]mlrmatch.Entry, error) {
	const q = `
		SELECT e.mes_sys_id, e.mes_area, e.mes_date, COALESCE(e.mes_so_no, ''),
		       COALESCE(e.mes_item_code, ''), COALESCE(e.mes_shade_code, ''), COALESCE(e.mes_sys_id_ref, ''),
		       m.machine_id, m.machine_group_id
		FROM mlr_entry_staging e
		LEFT JOIN machine m ON m.machine_no = e.mes_machine_no AND m.machine_area = e.mes_area
		WHERE e.mes_status = '5' AND e.mes_area IN ('TXT', 'SPG') AND e.mes_date >= $1::DATE
		  AND e.mes_match_status IS DISTINCT FROM 'PINNED'`
	rows, err := r.db.QueryContext(ctx, q, since)
	if err != nil {
		return nil, fmt.Errorf("query mlr entries to match: %w", err)
	}
	defer closeRows(rows)
	var out []mlrmatch.Entry
	for rows.Next() {
		var e mlrmatch.Entry
		var machineID, groupID sql.NullInt64
		if err := rows.Scan(&e.SysID, &e.Area, &e.Date, &e.SoNo, &e.ItemCode, &e.ShadeCode, &e.SysIDRef,
			&machineID, &groupID); err != nil {
			return nil, fmt.Errorf("scan mlr entry to match: %w", err)
		}
		e.MachineID = nullInt64Ptr(machineID)
		e.MachineGroupID = nullInt64Ptr(groupID)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mlr entries to match: %w", err)
	}
	return out, nil
}

// ListPriors returns the stored match of the given entries (R2 references).
func (r *MlrMatchRepository) ListPriors(ctx context.Context, sysIDs []string) (map[string]mlrmatch.Prior, error) {
	out := make(map[string]mlrmatch.Prior, len(sysIDs))
	if len(sysIDs) == 0 {
		return out, nil
	}
	const q = `
		SELECT mes_sys_id, COALESCE(mes_so_no, ''), COALESCE(mes_item_code, ''), COALESCE(mes_shade_code, ''),
		       COALESCE(mes_match_status, ''), mes_plan_item_id
		FROM mlr_entry_staging WHERE mes_sys_id = ANY($1::TEXT[])`
	rows, err := r.db.QueryContext(ctx, q, sysIDs)
	if err != nil {
		return nil, fmt.Errorf("query mlr priors: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var p mlrmatch.Prior
		var planID sql.NullInt64
		if err := rows.Scan(&p.SysID, &p.SoNo, &p.ItemCode, &p.ShadeCode, &p.Status, &planID); err != nil {
			return nil, fmt.Errorf("scan mlr prior: %w", err)
		}
		p.PlanItemID = nullInt64Ptr(planID)
		out[p.SysID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mlr priors: %w", err)
	}
	return out, nil
}

// ListPlanCandidates returns non-CLOSED plan items whose window can reach a date
// on or after since (month >= since month, or a planned window ending after it).
func (r *MlrMatchRepository) ListPlanCandidates(ctx context.Context, since time.Time) ([]mlrmatch.PlanCandidate, error) {
	const q = `
		SELECT ppi_id, ppi_type, ppi_status, ppi_demand_id, ppi_cpm_product_sys_id,
		       ppi_preferred_machine_id, ppi_machine_group_id, ppi_month,
		       ppi_planned_start_date, COALESCE(ppi_planned_duration_days, 0)
		FROM production_plan_item
		WHERE ppi_status <> 'CLOSED'
		  AND (ppi_month >= TO_CHAR($1::DATE, 'YYYY-MM')
		       OR ppi_planned_start_date + COALESCE(ppi_planned_duration_days, 0) >= $1::DATE)`
	rows, err := r.db.QueryContext(ctx, q, since)
	if err != nil {
		return nil, fmt.Errorf("query plan candidates: %w", err)
	}
	defer closeRows(rows)
	var out []mlrmatch.PlanCandidate
	for rows.Next() {
		var p mlrmatch.PlanCandidate
		var demandID, prefMachine, group sql.NullInt64
		var start sql.NullTime
		var duration int64
		if err := rows.Scan(&p.ID, &p.Type, &p.Status, &demandID, &p.ProductID,
			&prefMachine, &group, &p.Month, &start, &duration); err != nil {
			return nil, fmt.Errorf("scan plan candidate: %w", err)
		}
		p.DemandID = nullInt64Ptr(demandID)
		p.PreferredMachineID = nullInt64Ptr(prefMachine)
		p.MachineGroupID = nullInt64Ptr(group)
		if start.Valid {
			v := start.Time
			p.PlannedStart = &v
		}
		p.DurationDays = int(duration)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate plan candidates: %w", err)
	}
	return out, nil
}

// ListDemandsForContracts returns demands (any status except CANCELLED) whose
// contract number is one of soNos, compared trimmed and upper-cased.
func (r *MlrMatchRepository) ListDemandsForContracts(ctx context.Context, soNos []string) ([]mlrmatch.Demand, error) {
	if len(soNos) == 0 {
		return nil, nil
	}
	const q = `
		SELECT pd_id, pd_contract_no, pd_cpm_product_sys_id
		FROM production_demand
		WHERE pd_status <> 'CANCELLED' AND pd_cpm_product_sys_id IS NOT NULL
		  AND UPPER(TRIM(pd_contract_no)) = ANY($1::TEXT[])`
	rows, err := r.db.QueryContext(ctx, q, soNos)
	if err != nil {
		return nil, fmt.Errorf("query demands for contracts: %w", err)
	}
	defer closeRows(rows)
	var out []mlrmatch.Demand
	for rows.Next() {
		var d mlrmatch.Demand
		if err := rows.Scan(&d.ID, &d.ContractNo, &d.ProductID); err != nil {
			return nil, fmt.Errorf("scan demand for contract: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate demands for contracts: %w", err)
	}
	return out, nil
}

// ClearLeftRunning empties the match of entries that left status 5, except
// PINNED ones (PLD-03). Returns the number of rows cleared.
func (r *MlrMatchRepository) ClearLeftRunning(ctx context.Context) (int64, error) {
	const q = `
		UPDATE mlr_entry_staging SET
			mes_plan_item_id = NULL, mes_match_status = NULL, mes_match_rule = NULL,
			mes_match_reason = NULL, mes_matched_at = NOW()
		WHERE mes_status <> '5' AND mes_match_status IS NOT NULL AND mes_match_status <> 'PINNED'`
	res, err := r.db.ExecContext(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("clear left-running mlr matches: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("clear left-running mlr matches rows: %w", err)
	}
	return n, nil
}

// SaveResults writes match results in one transaction. The WHERE clause skips
// rows pinned in the meantime, so a concurrent pin always wins.
func (r *MlrMatchRepository) SaveResults(ctx context.Context, results []mlrmatch.Result) error {
	if len(results) == 0 {
		return nil
	}
	const q = `
		UPDATE mlr_entry_staging SET
			mes_match_status = $2, mes_plan_item_id = $3, mes_match_rule = $4,
			mes_match_reason = $5, mes_cpm_product_sys_id = $6, mes_matched_at = NOW()
		WHERE mes_sys_id = $1 AND mes_match_status IS DISTINCT FROM 'PINNED'
		  AND (mes_match_status, mes_plan_item_id, mes_match_rule, mes_match_reason, mes_cpm_product_sys_id)
		      IS DISTINCT FROM ($2::VARCHAR, $3::BIGINT, $4::VARCHAR, $5::VARCHAR, $6::BIGINT)`
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, q)
		if err != nil {
			return fmt.Errorf("prepare mlr match save: %w", err)
		}
		defer func() {
			if closeErr := stmt.Close(); closeErr != nil {
				log.Warn().Err(closeErr).Msg("failed to close mlr match save statement")
			}
		}()
		for i := range results {
			res := &results[i]
			if _, err := stmt.ExecContext(ctx, res.SysID, res.Status, res.PlanItemID,
				nullableText(res.Rule), nullableText(res.Reason), res.ProductID); err != nil {
				return fmt.Errorf("save mlr match %s: %w", res.SysID, err)
			}
		}
		return nil
	})
}

// Pin links an entry to a plan item by hand (PINNED). The matcher never
// overwrites it until Unpin.
func (r *MlrMatchRepository) Pin(ctx context.Context, sysID string, planItemID, userID int64) error {
	var exists bool
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM production_plan_item WHERE ppi_id = $1)`, planItemID).Scan(&exists); err != nil {
		return fmt.Errorf("check plan item %d: %w", planItemID, err)
	}
	if !exists {
		return ErrMlrPlanItemNotFound
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE mlr_entry_staging SET
			mes_match_status = 'PINNED', mes_plan_item_id = $2, mes_match_rule = NULL, mes_match_reason = NULL,
			mes_pinned_by = $3, mes_pinned_at = NOW(), mes_matched_at = NOW()
		WHERE mes_sys_id = $1`, sysID, planItemID, userID)
	if err != nil {
		return fmt.Errorf("pin mlr entry %s: %w", sysID, err)
	}
	return checkAffected(res, ErrMlrEntryNotFound)
}

// Unpin drops a manual link; the next matcher pass evaluates the entry again.
func (r *MlrMatchRepository) Unpin(ctx context.Context, sysID string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE mlr_entry_staging SET
			mes_match_status = NULL, mes_plan_item_id = NULL, mes_match_rule = NULL, mes_match_reason = NULL,
			mes_pinned_by = NULL, mes_pinned_at = NULL, mes_matched_at = NOW()
		WHERE mes_sys_id = $1`, sysID)
	if err != nil {
		return fmt.Errorf("unpin mlr entry %s: %w", sysID, err)
	}
	return checkAffected(res, ErrMlrEntryNotFound)
}
