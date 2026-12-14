package erpintegration

import (
	"fmt"
	"strings"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"

	domain "github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"
)

// SheetErpAdjControl is the worksheet of the control report export.
const SheetErpAdjControl = "AdjControl"

// ErpAdjControlHeaders are the export columns.
var ErpAdjControlHeaders = []string{
	"Txn", "Item Code", "Item Name", "Grade1", "Grade2", "Item Count", "Qty Kg",
	"Old Min Rate", "Old Max Rate", "Old Value", "New Rate", "New Value", "Delta", "Flags",
}

func nullStr(d decimal.NullDecimal) string {
	if !d.Valid {
		return ""
	}
	return d.Decimal.String()
}

// ExportAdjControl renders the control report as .xlsx bytes and the file
// name erp_adj_control_<period>_<batchID>.xlsx.
func ExportAdjControl(period string, batchID int64, rows []domain.AdjControlRow) (content []byte, fileName string, err error) {
	f := excelize.NewFile()
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			content, fileName, err = nil, "", fmt.Errorf("adj control export: close workbook: %w", cerr)
		}
	}()
	if _, err = f.NewSheet(SheetErpAdjControl); err != nil {
		return nil, "", fmt.Errorf("adj control export: new sheet: %w", err)
	}
	headers := ErpAdjControlHeaders
	if err = f.SetSheetRow(SheetErpAdjControl, "A1", &headers); err != nil {
		return nil, "", fmt.Errorf("adj control export: header: %w", err)
	}
	for i := range rows {
		r := rows[i]
		cell, cerr := excelize.CoordinatesToCellName(1, i+2)
		if cerr != nil {
			return nil, "", fmt.Errorf("adj control export: cell: %w", cerr)
		}
		row := []any{
			r.TxnCode, r.ItemCode, r.ItemName, r.Grade1, r.Grade2, r.ItemCount, r.QtyKg.String(),
			nullStr(r.OldMinRate), nullStr(r.OldMaxRate), nullStr(r.OldValue),
			nullStr(r.NewRate), nullStr(r.NewValue), nullStr(r.Delta), strings.Join(r.Flags, ","),
		}
		if err = f.SetSheetRow(SheetErpAdjControl, cell, &row); err != nil {
			return nil, "", fmt.Errorf("adj control export: row %d: %w", i+2, err)
		}
	}
	if idx, ierr := f.GetSheetIndex(SheetErpAdjControl); ierr == nil {
		f.SetActiveSheet(idx)
	}
	_ = f.DeleteSheet("Sheet1") //nolint:errcheck // default sheet may already be absent
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, "", fmt.Errorf("adj control export: write workbook: %w", err)
	}
	return buf.Bytes(), fmt.Sprintf("erp_adj_control_%s_%d.xlsx", period, batchID), nil
}
