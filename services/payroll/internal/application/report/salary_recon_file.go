package report

import (
	"fmt"
	"io"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
)

// SheetRecon is the detail sheet of the SALARY005 workbook.
const SheetRecon = "Recon"

// WriteSalaryRecon writes the workbook (Recon: one row per NIK and component that changed, was added, or belongs to a
// resigned NIK; Ringkasan: count per status and the components found in one period only) and returns the Recon row
// count. The workbook holds real NIKs and rupiah: never commit it.
func WriteSalaryRecon(d ReconData, w io.Writer) (int, error) {
	f := excelize.NewFile()
	defer f.Close() //nolint:errcheck // in-memory workbook
	if err := f.SetSheetName("Sheet1", SheetRecon); err != nil {
		return 0, fmt.Errorf("rename sheet: %w", err)
	}
	if _, err := f.NewSheet(SheetSummary); err != nil {
		return 0, fmt.Errorf("new sheet: %w", err)
	}
	sw := &sheetWriter{f: f}
	sw.reconDetail(d)
	sw.reconSummary(d)
	if sw.err != nil {
		return 0, sw.err
	}
	if err := f.Write(w); err != nil {
		return 0, err
	}
	return len(d.Rows), nil
}

func (s *sheetWriter) reconDetail(d ReconData) {
	s.start(SheetRecon)
	s.put("Salary Reconciliation (Master)")
	s.put(fmt.Sprintf("Periode %d dibanding %d (komponen fixed income, ROUND basis)", d.YYMM, d.YYMMBefore))
	s.put()
	s.put("No.", hdrNIK, hdrNama, hdrDept, "Komponen", hdrNama+" Komponen",
		fmt.Sprintf("Nilai %d", d.YYMMBefore), fmt.Sprintf("Nilai %d", d.YYMM), "Selisih", "Status")
	for i, r := range d.Rows {
		var before, after any
		if r.HasBefore {
			before = r.Before
		}
		if r.HasAfter {
			after = r.After
		}
		s.put(i+1, r.NIK, r.Nama, optStr(r.Dept), r.Comp.Key(), r.Comp.Name, before, after, r.Diff(), r.Status)
	}
}

func (s *sheetWriter) reconSummary(d ReconData) {
	s.start(SheetSummary)
	s.put("Status", "Jumlah Baris", "Jumlah NIK", "Σ Selisih")
	cnt := CountRecon(d.Rows)
	var rows, niks int
	total := decimal.Zero
	for _, st := range []string{ReconChange, ReconAdd, ReconResigned} {
		c := cnt[st]
		s.put(st, c.Rows, c.NIK, c.Diff)
		rows, niks, total = rows+c.Rows, niks+c.NIK, total.Add(c.Diff)
	}
	s.put("Total", rows, niks, total)
	s.put()
	s.put("Komponen digabung ke komponen dasar (pc_base_component_sysid)", d.Merged)
	s.put("Catatan: himpunan komponen = gabungan komponen kedua run; nilai dibulatkan per baris sebelum digabung (D-87 (6b)(6c))")
	s.put()
	s.put("Komponen hanya ada di satu periode (kemungkinan varian legacy tanpa peta komponen dasar, D-87 (3))")
	s.put("Komponen", hdrNama, "Periode", "Jumlah NIK")
	for _, o := range d.OnlyOne {
		s.put(o.Comp.Key(), o.Comp.Name, o.YYMM, o.NIK)
	}
}
