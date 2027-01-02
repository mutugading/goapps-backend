package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
)

// SheetOvertimeFile is the sheet of the standalone overtime workbook (T071; per dept → NIK). SheetOvertime stays the
// F-2 `OT payroll` sheet inside the reco workbook.
const SheetOvertimeFile = "Overtime"

// ErrNoRows is returned when a report has no row to write (overtime: none in the period, or none in the dept);
// nothing is audited and no file is handed out.
var ErrNoRows = errors.New("report: tidak ada baris untuk laporan ini")

// SheetOvertime is the F-2 `OT payroll` sheet (SALARY003, 11§2.2).
const SheetOvertime = "OT payroll"

// otTypes fixes the column order: psh_jam_lembur key, label, and the multiplier that turned actual hours into paid hours.
var otTypes = []struct {
	Key, Label string
	Mult       int64 // lembur1 is 1.5 and Executive NAS is ×2: see overtimeMult
	NAS        bool
}{
	{"lembur1", "Biasa 1", 0, false}, {"lembur2", "Biasa 2", 2, false},
	{"nas1", "Libnas 1", 2, true}, {"nas2", "Libnas 2", 3, true}, {"nas3", "Libnas 3", 4, true},
	{"off1", "Off 1", 2, false}, {"off2", "Off 2", 3, false}, {"off3", "Off 3", 4, false},
	{"nasp1", "Libnas Pendek 1", 2, false}, {"nasp2", "Libnas Pendek 2", 3, false}, {"nasp3", "Libnas Pendek 3", 4, false},
}

// overtimeMult is the legacy multiplier of an OT column; Executive NAS columns are all ×2 (D11).
func overtimeMult(i int, executive bool) decimal.Decimal {
	t := otTypes[i]
	switch {
	case i == 0:
		return decimal.RequireFromString("1.5")
	case t.NAS && executive:
		return decimal.NewFromInt(2)
	}
	return decimal.NewFromInt(t.Mult)
}

// OTRow is one NIK of the overtime report: paid hours as frozen in psh_jam_lembur, actual hours = paid ÷ multiplier,
// rupiah = round(paid × rate) per column (as the slip).
type OTRow struct {
	NIK, Nama, Dept, Level string
	Rate                   decimal.Decimal
	Paid, Actual, Rupiah   [11]decimal.Decimal
}

// TotalPaid sums the paid hours of the 11 columns.
func (r OTRow) TotalPaid() decimal.Decimal { return sumDec(r.Paid[:]) }

// TotalActual sums the actual hours of the 11 columns.
func (r OTRow) TotalActual() decimal.Decimal { return sumDec(r.Actual[:]) }

// TotalRupiah sums the rupiah of the 11 columns.
func (r OTRow) TotalRupiah() decimal.Decimal { return sumDec(r.Rupiah[:]) }

func sumDec(v []decimal.Decimal) decimal.Decimal {
	t := decimal.Zero
	for _, x := range v {
		t = t.Add(x)
	}
	return t
}

// BuildOTRow derives actual hours and rupiah from the frozen paid hours.
func BuildOTRow(nik, nama, dept, level string, rate decimal.Decimal, jam map[string]decimal.Decimal) OTRow {
	r := OTRow{NIK: nik, Nama: nama, Dept: dept, Level: level, Rate: rate}
	exec := strings.EqualFold(strings.TrimSpace(level), "executive")
	for i, t := range otTypes {
		p := jam[t.Key]
		r.Paid[i] = p
		r.Actual[i] = p.Div(overtimeMult(i, exec)).Round(2)
		r.Rupiah[i] = roundMoney(p.Mul(rate))
	}
	return r
}

func loadOvertime(ctx context.Context, tx *sql.Tx, q Query, runID int64) ([]OTRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT h.psh_nik, COALESCE(h.psh_nama,''), COALESCE(h.psh_dept,''), COALESCE(e.pe_level,''),
  COALESCE(h.psh_rate_perjam::text,'0'), h.psh_jam_lembur::text
FROM payroll.pyr_salary_head h
LEFT JOIN payroll.pyr_employee e ON e.pe_company_id = $2 AND e.pe_nik = h.psh_nik AND e.pe_division = h.psh_division
WHERE h.psh_run_id = $1 AND h.psh_jam_lembur IS NOT NULL
ORDER BY COALESCE(h.psh_dept,''), h.psh_nik`, runID, q.CompanyID)
	if err != nil {
		return nil, fmt.Errorf("read overtime: %w", err)
	}
	defer closeRows(rows)
	var out []OTRow
	for rows.Next() {
		var nik, nama, dept, level, rate, raw string
		if err := rows.Scan(&nik, &nama, &dept, &level, &rate, &raw); err != nil {
			return nil, fmt.Errorf("scan overtime: %w", err)
		}
		rt, err := decimal.NewFromString(rate)
		if err != nil {
			return nil, fmt.Errorf("rate %s: %w", nik, err)
		}
		jam, err := parseJam(raw)
		if err != nil {
			return nil, fmt.Errorf("jam_lembur %s: %w", nik, err)
		}
		r := BuildOTRow(nik, nama, dept, level, rt, jam)
		if r.TotalPaid().IsZero() {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *sheetWriter) overtime(d RecoData) {
	s.start(SheetOvertime)
	s.put("Employee Overtime Report")
	s.put("Processing Month " + fmt.Sprint(d.YYMM))
	s.put()
	h := make([]any, 0, 5+2*len(otTypes)+2+len(otTypes)+1)
	h = append(h, "No.", hdrNIK, hdrNama, hdrDept, "Rate / Jam")
	for _, t := range otTypes {
		h = append(h, "Jam Actual "+t.Label, "Jam Paid "+t.Label)
	}
	h = append(h, "Total Jam Actual", "Total Jam Paid")
	for _, t := range otTypes {
		h = append(h, "Rp "+t.Label)
	}
	h = append(h, "Total Rp")
	s.put(h...)
	for i, r := range d.Overtime {
		v := make([]any, 0, 5+2*len(otTypes)+2+len(otTypes)+1)
		v = append(v, i+1, r.NIK, r.Nama, optStr(r.Dept), r.Rate)
		for j := range otTypes {
			v = append(v, nz(r.Actual[j]), nz(r.Paid[j]))
		}
		v = append(v, r.TotalActual(), r.TotalPaid())
		for j := range otTypes {
			v = append(v, nz(r.Rupiah[j]))
		}
		v = append(v, r.TotalRupiah())
		s.put(v...)
	}
}

// OvertimeData is the standalone overtime report: the OT rows of one period, ordered by dept then NIK.
type OvertimeData struct {
	YYMM int
	Rows []OTRow
}

// OTDeptTotal is one dept of the overtime report (sheet Ringkasan).
type OTDeptTotal struct {
	Dept                 string
	NIK                  int
	Paid, Actual, Rupiah decimal.Decimal
}

// FilterOTDept keeps the rows of one dept (exact match after trimming); an empty dept keeps all.
func FilterOTDept(rows []OTRow, dept string) []OTRow {
	dept = strings.TrimSpace(dept)
	if dept == "" {
		return rows
	}
	var out []OTRow
	for _, r := range rows {
		if strings.TrimSpace(r.Dept) == dept {
			out = append(out, r)
		}
	}
	return out
}

// OTDeptTotals sums the rows per dept in order of appearance (rows are ordered by dept).
func OTDeptTotals(rows []OTRow) []OTDeptTotal {
	var out []OTDeptTotal
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Dept != r.Dept {
			out = append(out, OTDeptTotal{Dept: r.Dept})
		}
		t := &out[len(out)-1]
		t.NIK++
		t.Paid, t.Actual, t.Rupiah = t.Paid.Add(r.TotalPaid()), t.Actual.Add(r.TotalActual()), t.Rupiah.Add(r.TotalRupiah())
	}
	return out
}

// ExportOvertime loads the ACTIVE run (report.Load, same period/scope rules as reco), derives the overtime rows with
// loadOvertime, filters by dept, and lets build write them; the audit row (jenis=overtime, counts only) is written in
// the same transaction. No row (after the filter) is ErrNoRows and nothing is audited.
func (s *Service) ExportOvertime(ctx context.Context, q Query, dept string, build func(OvertimeData) (rows int, err error)) error {
	return s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		d, err := Load(ctx, tx, q)
		if err != nil {
			return err
		}
		all, err := loadOvertime(ctx, tx, q, d.RunID)
		if err != nil {
			return err
		}
		od := OvertimeData{YYMM: q.YYMM, Rows: FilterOTDept(all, dept)}
		if len(od.Rows) == 0 {
			return ErrNoRows
		}
		rows, err := build(od)
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, tx, q, "overtime", rows, map[string]any{"dept_filter": strings.TrimSpace(dept) != "", keyPeriodStatus: d.Status})
	})
}

// WriteOvertime writes the workbook (Overtime per dept → NIK with a subtotal per dept and a grand total, Ringkasan per
// dept) and returns the NIK row count. No row yields a valid workbook with headers only. The workbook holds real NIKs
// and rupiah: never commit it.
func WriteOvertime(d OvertimeData, w io.Writer) (int, error) {
	f := excelize.NewFile()
	defer f.Close() //nolint:errcheck // in-memory workbook
	if err := f.SetSheetName("Sheet1", SheetOvertimeFile); err != nil {
		return 0, fmt.Errorf("rename sheet: %w", err)
	}
	if _, err := f.NewSheet(SheetSummary); err != nil {
		return 0, fmt.Errorf("new sheet: %w", err)
	}
	sw := &sheetWriter{f: f}
	sw.overtimeByDept(d)
	sw.overtimeSummary(d)
	if sw.err != nil {
		return 0, sw.err
	}
	if err := f.Write(w); err != nil {
		return 0, err
	}
	return len(d.Rows), nil
}

func otFileHeader() []any {
	h := make([]any, 0, 4+2*len(otTypes)+2+len(otTypes)+1)
	h = append(h, "No.", hdrNIK, hdrNama, "Rate / Jam")
	for _, t := range otTypes {
		h = append(h, "Jam Actual "+t.Label, "Jam Paid "+t.Label)
	}
	h = append(h, "Total Jam Actual", "Total Jam Paid")
	for _, t := range otTypes {
		h = append(h, "Rp "+t.Label)
	}
	return append(h, "Total Rp")
}

func (s *sheetWriter) overtimeByDept(d OvertimeData) {
	s.start(SheetOvertimeFile)
	s.put("Employee Overtime Report")
	s.put("Processing Month " + fmt.Sprint(d.YYMM))
	s.put()
	s.put(otFileHeader()...)
	var cur string
	var n int
	var sub, grand [3]decimal.Decimal // paid, actual, rupiah
	flush := func() {
		if n > 0 {
			s.otTotalRow("Total "+deptLabel(cur), sub)
		}
		n, sub = 0, [3]decimal.Decimal{}
	}
	for i, r := range d.Rows {
		if i == 0 || r.Dept != cur {
			flush()
			cur = r.Dept
			s.put("Dept: " + deptLabel(cur))
		}
		n++
		v := make([]any, 0, 4+2*len(otTypes)+2+len(otTypes)+1)
		v = append(v, n, r.NIK, r.Nama, r.Rate)
		for j := range otTypes {
			v = append(v, nz(r.Actual[j]), nz(r.Paid[j]))
		}
		v = append(v, r.TotalActual(), r.TotalPaid())
		for j := range otTypes {
			v = append(v, nz(r.Rupiah[j]))
		}
		v = append(v, r.TotalRupiah())
		s.put(v...)
		for k, x := range [3]decimal.Decimal{r.TotalPaid(), r.TotalActual(), r.TotalRupiah()} {
			sub[k], grand[k] = sub[k].Add(x), grand[k].Add(x)
		}
	}
	flush()
	if len(d.Rows) > 0 {
		s.otTotalRow("Grand Total", grand)
	}
}

// otTotalRow writes a total line under the same columns as the NIK rows (actual/paid hours and rupiah totals).
func (s *sheetWriter) otTotalRow(label string, t [3]decimal.Decimal) {
	v := make([]any, 4+2*len(otTypes)+2+len(otTypes)+1)
	v[2] = label
	v[4+2*len(otTypes)] = t[1]
	v[4+2*len(otTypes)+1] = t[0]
	v[len(v)-1] = t[2]
	s.put(v...)
}

func deptLabel(d string) string {
	if strings.TrimSpace(d) == "" {
		return "(tanpa dept)"
	}
	return d
}

func (s *sheetWriter) overtimeSummary(d OvertimeData) {
	s.start(SheetSummary)
	s.put(hdrDept, "Jumlah NIK", "Total Jam Actual", "Total Jam Paid", "Total Rp")
	var nik int
	var paid, actual, rp decimal.Decimal
	for _, t := range OTDeptTotals(d.Rows) {
		s.put(deptLabel(t.Dept), t.NIK, t.Actual, t.Paid, t.Rupiah)
		nik, paid, actual, rp = nik+t.NIK, paid.Add(t.Paid), actual.Add(t.Actual), rp.Add(t.Rupiah)
	}
	s.put("Total", nik, actual, paid, rp)
}
