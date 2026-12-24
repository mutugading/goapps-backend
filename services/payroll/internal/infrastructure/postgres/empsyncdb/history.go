package empsyncdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/empsync"
)

// Item categories written by the history besides the empsync.Cat* report categories (D-112 (1)).
const (
	ItemUpdate = "UPDATE" // one row per changed column of an existing employee
	ItemCreate = "CREATE" // one row per draft employee
)

const (
	itemCols     = 9    // columns per pyr_emp_sync_item row
	itemBatchMax = 1000 // rows per INSERT (9000 parameters, far under the 65535 limit)
)

// histItem is one pyr_emp_sync_item row; values are already masked (empsync.Change.Masked, empsync.Item never has PII).
type histItem struct {
	division, category, nik, field, oldVal, newVal, note string
}

// historyItems flattens a plan: changes, drafts, report lines. No raw PII passes through (D-17).
func historyItems(p empsync.Plan) []histItem {
	out := make([]histItem, 0, len(p.Report)+len(p.Creates)+len(p.Updates))
	for _, u := range p.Updates {
		for _, c := range u.Changes {
			o, n := c.Masked()
			out = append(out, histItem{u.Division, ItemUpdate, u.NIK, c.Field, o, n, ""})
		}
	}
	for _, c := range p.Creates {
		out = append(out, histItem{c.Division, ItemCreate, c.NIK, "", "", "", "draft pe_sts_payroll=1"})
	}
	for _, it := range p.Report {
		out = append(out, histItem{it.Division, it.Category, it.NIK, it.Field, "", "", it.Note})
	}
	return out
}

// recordEmpSyncRun stores one run + its items in its own transaction (D-112 (1)). It runs for dry-runs too.
func recordEmpSyncRun(ctx context.Context, db *sql.DB, res SyncHRISEmpResult) (err error) {
	counts, err := json.Marshal(res.Counts)
	if err != nil {
		return fmt.Errorf("riwayat sync: %w", err)
	}
	if res.Counts == nil {
		counts = []byte("{}")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("riwayat sync: %w", scrubPG(err))
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			err = errors.Join(err, rbErr)
		}
	}()
	var runID int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO payroll.pyr_emp_sync_run
(pesr_company_id, pesr_division, pesr_hris_company, pesr_apply, pesr_applied, pesr_hris_rows, pesr_payroll_rows, pesr_over_limit, pesr_counts, pesr_actor)
VALUES ($1, NULLIF($2,''), $3, $4, $5, $6, $7, $8, $9::jsonb, $10) RETURNING pesr_id`,
		res.CompanyID, res.Division, res.HRISCompany, res.Apply, res.Applied, res.HRISRows, res.PayrollRows, res.OverLimit,
		string(counts), SyncHRISActor).Scan(&runID); err != nil {
		return fmt.Errorf("riwayat sync (run): %w", scrubPG(err))
	}
	items := historyItems(res.Plan)
	for start := 0; start < len(items); start += itemBatchMax {
		batch := items[start:min(start+itemBatchMax, len(items))]
		var sb strings.Builder
		sb.WriteString(`INSERT INTO payroll.pyr_emp_sync_item (pesi_run_id, pesi_company_id, pesi_division, pesi_category, pesi_nik, pesi_field, pesi_old, pesi_new, pesi_note) VALUES `)
		args := make([]any, 0, len(batch)*itemCols)
		for i, it := range batch {
			if i > 0 {
				sb.WriteByte(',')
			}
			b := i * itemCols
			fmt.Fprintf(&sb, "($%d,$%d,NULLIF($%d,''),$%d,$%d,$%d,$%d,$%d,$%d)", b+1, b+2, b+3, b+4, b+5, b+6, b+7, b+8, b+9)
			args = append(args, runID, res.CompanyID, it.division, it.category, it.nik, it.field, it.oldVal, it.newVal, it.note)
		}
		if _, err = tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("riwayat sync (item): %w", scrubPG(err))
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("riwayat sync: %w", scrubPG(err))
	}
	return nil
}
