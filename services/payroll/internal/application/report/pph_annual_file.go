package report

import (
	"fmt"
	"io"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

// PPHSLIP01 sheets (D-92 (3)).
const (
	SheetPPHDetail  = "Detail"
	SheetPPHCompany = "Ditanggung"
)

// pphMonthNames are the month column headers.
var pphMonthNames = [pphMonths]string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

const (
	hdrTotal       = "Total"
	notePlacement  = "ada penempatan lain (tidak digabung, D-92 (6a))"
	noteIDConflict = "CEK TAX: NPWP/KTP bentrok dengan penempatan lain (dua NPWP 16 digit atau KTP berbeda), dihitung per penempatan (D-134 (5))"
	pphNoEstimate  = "Hanya data aktual: bulan yang belum CLOSED dibiarkan kosong, tanpa estimasi (D-87 (4))"
	pphRoundingTxt = "Nilai dibulatkan ke rupiah per baris sebelum dijumlah (D-87 (6c))"
)

// WritePPHAnnual writes the PPHSLIP01 workbook (Detail: tax=2 components not paid by the company plus THR/Bonus lines;
// Ditanggung: tax=2 components paid by the company; Ringkasan: per NIK bruto, PPh P1, P5 per month, THR/Bonus,
// pyr_tax_adj, year totals, and the run kind per month) and returns the Ringkasan row count (NIKs). Months that are not
// shown stay empty and carry a note. The workbook holds real NIKs and rupiah: never commit it.
func WritePPHAnnual(d PPHAnnualData, w io.Writer) (int, error) {
	f := excelize.NewFile()
	defer f.Close() //nolint:errcheck // in-memory workbook
	if err := f.SetSheetName("Sheet1", SheetPPHDetail); err != nil {
		return 0, fmt.Errorf("rename sheet: %w", err)
	}
	for _, n := range []string{SheetPPHCompany, SheetSummary} {
		if _, err := f.NewSheet(n); err != nil {
			return 0, fmt.Errorf("new sheet: %w", err)
		}
	}
	sw := &sheetWriter{f: f}
	sw.pphLines(SheetPPHDetail, "Penghasilan kena pajak (tax=2, dipotong karyawan) + THR/Bonus", d, d.Detail)
	sw.pphLines(SheetPPHCompany, "Komponen pajak ditanggung perusahaan (tax=2, tax_paid_company=Y)", d, d.PaidByCompany)
	sw.pphSummary(d)
	if sw.err != nil {
		return 0, sw.err
	}
	if err := f.Write(w); err != nil {
		return 0, err
	}
	return len(d.Emps), nil
}

// monthCell is the value of a month column: nil (empty) when the month is not shown or has no value.
func monthCell(d PPHAnnualData, i int, v decimal.Decimal, has bool) any {
	if !d.Months[i].Closed() || !has {
		return nil
	}
	return v
}

func (s *sheetWriter) pphHeader(title string, d PPHAnnualData) {
	s.put("PPHSLIP01 Slip PPh Tahunan " + title)
	s.put(fmt.Sprintf("Tahun %d, divisi %s, bulan CLOSED: %d dari 12", d.Year, d.Division, d.MonthsClosed()))
	s.put(pphNoEstimate)
}

// pphFooter writes the month notes under the month columns starting at column first (1-based).
func (s *sheetWriter) pphFooter(d PPHAnnualData, label string, first int) {
	s.put()
	row := make([]any, first-1+pphMonths)
	row[0] = label
	for i, m := range d.Months {
		if m.Closed() {
			row[first-1+i] = m.Kind
		} else {
			row[first-1+i] = m.Note()
		}
	}
	s.put(row...)
}

func (s *sheetWriter) pphLines(sheet, title string, d PPHAnnualData, lines []PPHLine) {
	s.start(sheet)
	s.pphHeader(title, d)
	s.put()
	const lineCols = 6 + pphMonths + 3
	hdr := make([]any, 0, lineCols)
	hdr = append(hdr, hdrNIK, hdrNama, "Sumber", "Type", "ID", "Deskripsi")
	for _, m := range pphMonthNames {
		hdr = append(hdr, m)
	}
	s.put(append(hdr, PPHSourceTHR, PPHSourceBonus, hdrTotal)...)
	var tm [pphMonths]decimal.Decimal
	var tHas [pphMonths]bool
	tThr, tBonus, tAll := decimal.Zero, decimal.Zero, decimal.Zero
	for _, l := range lines {
		row := make([]any, 0, lineCols)
		row = append(row, l.NIK, l.Nama, l.Source, l.Comp.Type, l.Comp.ID, l.Comp.Name)
		for i := range pphMonths {
			row = append(row, monthCell(d, i, l.Months[i], l.Has[i]))
			tm[i], tHas[i] = tm[i].Add(l.Months[i]), tHas[i] || l.Has[i]
		}
		row = append(row, optDec(l.Thr), optDec(l.Bonus), l.Total())
		s.put(row...)
		tThr, tBonus, tAll = tThr.Add(l.Thr), tBonus.Add(l.Bonus), tAll.Add(l.Total())
	}
	row := make([]any, 6, lineCols)
	row[0] = hdrTotal
	for i := range pphMonths {
		row = append(row, monthCell(d, i, tm[i], tHas[i]))
	}
	s.put(append(row, tThr, tBonus, tAll)...)
	s.pphFooter(d, "Jenis run / catatan", 7)
}

func optDec(v decimal.Decimal) any {
	if v.IsZero() {
		return nil
	}
	return v
}

func (s *sheetWriter) pphSummary(d PPHAnnualData) {
	s.start(SheetSummary)
	s.pphHeader("Ringkasan per NIK", d)
	s.put(pphRoundingTxt + "; bruto bulanan = Σ tax=2 tanpa ditanggung perusahaan, tanpa id 75, dikurangi P4 dan P8; PPh = P1")
	hdr := make([]any, 0, 2+3*pphMonths+10)
	hdr = append(hdr, hdrNIK, hdrNama)
	for _, block := range []string{"Bruto", "PPh P1", "P5"} {
		for _, m := range pphMonthNames {
			hdr = append(hdr, block+" "+m)
		}
	}
	hdr = append(hdr, "THR Bruto", "THR PPh", "Bonus Bruto", "Bonus PPh", "Tax Adj Tunjangan", "Tax Adj Potongan",
		"Total Bruto", "Total PPh", "Total P5", "Catatan")
	s.put(hdr...)
	for _, e := range d.Emps {
		row := []any{e.NIK, e.Nama}
		for _, arr := range [][pphMonths]decimal.Decimal{e.Bruto, e.P1, e.P5} {
			for i := range pphMonths {
				row = append(row, monthCell(d, i, arr[i], true))
			}
		}
		var note any
		switch {
		case e.IDConflict:
			note = noteIDConflict
		case e.OtherPlacement:
			note = notePlacement
		}
		s.put(append(row, e.ThrGross, e.ThrPPh, e.BonusGross, e.BonusPPh, e.AdjEarn, e.AdjDeduct,
			e.TotalBruto(), e.TotalPPh(), sumMonths(e.P5), note)...)
	}
	s.pphFooter(d, "Jenis run / catatan", 3)
	s.put("Catatan: PPh lewat addition P7 (pyr_addition Potongan 7) tidak termasuk; Tax Adj hanya bulan CLOSED")
	if d.SkippedNoHead > 0 {
		s.put("NIK dengan detail tanpa head (dilewati, D-70)", d.SkippedNoHead)
	}
}
