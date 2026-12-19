package distribution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
)

// ItemRow is one line of the batch report. The address is masked.
type ItemRow struct {
	ItemID                             int64
	NIK, Nama, Email, Status           string
	Attempts                           int
	SentAt, LastError, Message, Resend string
}

// BatchReport is the report of one batch.
type BatchReport struct {
	BatchID                      int64
	YYMM                         int
	Division, Status             string
	Total, Sent, Failed, Blocked int
	Rows                         []ItemRow
}

// Report reads the batch and its items (masked addresses) and writes the audit row.
func (s *Service) Report(ctx context.Context, q report.Query, batchID int64) (BatchReport, error) {
	var br BatchReport
	err := s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		br = BatchReport{BatchID: batchID}
		if err := recount(ctx, tx, batchID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT pdb_yymm, pdb_division::text, pdb_status, COALESCE(pdb_total,0), pdb_sent, pdb_failed, pdb_blocked
FROM payroll.pyr_distribution_batch WHERE pdb_id=$1 AND pdb_company_id=$2 AND pdb_division=$3`, batchID, q.CompanyID, q.Division).
			Scan(&br.YYMM, &br.Division, &br.Status, &br.Total, &br.Sent, &br.Failed, &br.Blocked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("batch %d tidak ada (atau di luar scope)", batchID)
			}
			return fmt.Errorf("read batch: %w", err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT i.pdi_id, i.pdi_nik, COALESCE(e.pe_nama,''), COALESCE(i.pdi_email_to,''), i.pdi_status, i.pdi_attempts,
 COALESCE(to_char(i.pdi_sent_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS'),''), COALESCE(i.pdi_last_error,''), COALESCE(i.pdi_message_id,''),
 COALESCE(i.pdi_resend_reason,'')
FROM payroll.pyr_distribution_item i LEFT JOIN payroll.pyr_employee e ON e.pe_id=i.pdi_employee_id
WHERE i.pdi_batch_id=$1 ORDER BY i.pdi_nik, i.pdi_id`, batchID)
		if err != nil {
			return fmt.Errorf("read items: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			var r ItemRow
			var email string
			if err := rows.Scan(&r.ItemID, &r.NIK, &r.Nama, &email, &r.Status, &r.Attempts, &r.SentAt, &r.LastError, &r.Message, &r.Resend); err != nil {
				return err
			}
			if email != "" {
				r.Email = MaskEmail(email)
			}
			br.Rows = append(br.Rows, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return s.audit(ctx, tx, q.CompanyID, q.Division, "DISTRIBUTION_REPORT", batchID, map[string]any{"baris": len(br.Rows)})
	})
	return br, err
}

// WriteReport writes the batch report workbook (sheet "item"; the PII it holds is NIK, name, masked address).
func WriteReport(br BatchReport, w io.Writer) error { return writeReport(br, true, w) }

// WriteExportReport writes the API variant (D-102 (3)): the same workbook without the Message-ID column.
func WriteExportReport(br BatchReport, w io.Writer) error { return writeReport(br, false, w) }

func writeReport(br BatchReport, withMessageID bool, w io.Writer) error {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }() //nolint:errcheck // in-memory workbook
	const sh = "item"
	if err := f.SetSheetName("Sheet1", sh); err != nil {
		return err
	}
	head := []any{"Item", "NIK", "Nama", "Email (masked)", "Status", "Percobaan", "Terkirim", "Kesalahan terakhir"}
	if withMessageID {
		head = append(head, "Message-ID")
	}
	head = append(head, "Alasan kirim ulang")
	rows := [][]any{
		{"Batch", br.BatchID, "Periode", br.YYMM, "Divisi", br.Division, "Status", br.Status},
		{"Total", br.Total, "Terkirim", br.Sent, "Gagal", br.Failed, "Diblokir", br.Blocked},
		{},
		head,
	}
	for _, r := range br.Rows {
		row := []any{r.ItemID, r.NIK, r.Nama, r.Email, r.Status, r.Attempts, r.SentAt, r.LastError}
		if withMessageID {
			row = append(row, r.Message)
		}
		rows = append(rows, append(row, r.Resend))
	}
	for i, row := range rows {
		cell, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			return err
		}
		if len(row) == 0 {
			continue
		}
		if err := f.SetSheetRow(sh, cell, &row); err != nil {
			return err
		}
	}
	return f.Write(w)
}

// ExportReport is the read-only batch report behind the API (D-102 (2)(3)): no recount and no write except one
// DISTRIBUTION_VIEW audit row (kind "report", row count only). Scope is loadBatch's (outside it = NOT_FOUND). The counts come
// from the items themselves (same grouping as recount), the address is masked, last_error scrubbed, and pdi_message_id,
// pdi_smtp_response and the hashes are never selected.
func (s *Service) ExportReport(ctx context.Context, id int64) (BatchReport, error) {
	var br BatchReport
	if id <= 0 {
		return br, readValidation("id", "id wajib diisi")
	}
	err := s.DB.ScopedTxOpts(ctx, snapshot(), func(tx *sql.Tx) error {
		b, e := loadBatch(ctx, tx, id)
		if e != nil {
			return e
		}
		br = BatchReport{BatchID: b.ID, YYMM: b.YYMM, Division: b.Division, Status: b.Status, Total: b.Total}
		rows, e := tx.QueryContext(ctx, exportItemsSQL, id)
		if e != nil {
			return fmt.Errorf("read items: %w", e)
		}
		defer closeRows(rows)
		for rows.Next() {
			var r ItemRow
			var email string
			if e = rows.Scan(&r.ItemID, &r.NIK, &r.Nama, &email, &r.Status, &r.Attempts, &r.SentAt, &r.LastError, &r.Resend); e != nil {
				return e
			}
			if email != "" {
				r.Email = MaskEmail(email)
			}
			r.LastError = scrub(r.LastError)
			br.count(r.Status)
			br.Rows = append(br.Rows, r)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return s.viewAudit(ctx, tx, b.CompanyID, b.Division, id, "report", len(br.Rows))
	})
	if err != nil {
		return BatchReport{}, err
	}
	return br, nil
}

const exportItemsSQL = `SELECT i.pdi_id, i.pdi_nik, COALESCE(e.pe_nama,''), COALESCE(i.pdi_email_to,''), i.pdi_status, i.pdi_attempts,
 COALESCE(to_char(i.pdi_sent_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS'),''), COALESCE(i.pdi_last_error,''), COALESCE(i.pdi_resend_reason,'')
FROM payroll.pyr_distribution_item i LEFT JOIN payroll.pyr_employee e ON e.pe_id=i.pdi_employee_id
WHERE i.pdi_batch_id=$1 ORDER BY i.pdi_nik, i.pdi_id`

// count adds one item status to Sent/Failed/Blocked with the same grouping as recount.
func (br *BatchReport) count(status string) {
	switch status {
	case "SENT":
		br.Sent++
	case "FAILED", "FAILED_FINAL":
		br.Failed++
	case "BLOCKED_NO_EMAIL", "BLOCKED_NO_PASSWORD", "EXCLUDED":
		br.Blocked++
	}
}

// ExportFileName is distribusi_<DIV>_<yymm>_batch<id>.xlsx; yymm is the last four digits of the period (0 without one: THR/Bonus).
func ExportFileName(br BatchReport) string {
	div := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, br.Division)
	yymm := "0"
	if br.YYMM > 0 {
		yymm = fmt.Sprintf("%04d", br.YYMM%10000)
	}
	return fmt.Sprintf("distribusi_%s_%s_batch%d.xlsx", div, yymm, br.BatchID)
}
