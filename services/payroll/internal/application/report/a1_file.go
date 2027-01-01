package report

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// 1721-A1 workbook (T228, D-124 (4a)): sheet A1 (one row per accepted tax subject, form lines 1..7, 8, 10, plus the unmapped
// bruto, the gap to the PPHSLIP01 bruto and the flag "lebih luas dari YTD run", D-127 (6)), sheet Ditolak (rejected subjects with
// their reason codes) and sheet Bulan belum CLOSED (months not summed, D-127 (3)). Every sheet starts with the DRAFT label and
// its reasons while the output is DRAFT (D-127 (5)). Line 11 is printed "belum dihitung". The workbook holds
// NIKs, names, NPWP and rupiah: never commit it.

// A1 sheets.
const (
	SheetA1         = "A1"
	SheetA1Rejected = "Ditolak"
	SheetA1Open     = "Bulan belum CLOSED"
	A1DraftLabel    = "DRAFT — belum disetujui Tax"
	A1WiderFlag     = "CEK TAX"
)

// A1File builds `a1_<company>_<year>.xlsx` in memory. Rows = accepted subjects, Skipped = rejected subjects.
func (s *Service) A1File(ctx context.Context, q Query, cfg A1Config) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fmt.Sprintf("a1_%d_%d.xlsx", q.CompanyID, q.YYMM/100)}
	err := s.A1Annual(ctx, q, cfg, func(d A1Data) (int, error) {
		n, err := WriteA1(d, &buf)
		f.Rows, f.Skipped, f.SkippedNoHead = n, len(d.Rejected), d.SkippedNoHead
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// WriteA1 writes the workbook and returns the number of subject rows.
func WriteA1(d A1Data, w io.Writer) (int, error) {
	f := excelize.NewFile()
	defer f.Close() //nolint:errcheck // in-memory workbook
	if err := f.SetSheetName("Sheet1", SheetA1); err != nil {
		return 0, fmt.Errorf("rename sheet: %w", err)
	}
	for _, sh := range []string{SheetA1Rejected, SheetA1Open} {
		if _, err := f.NewSheet(sh); err != nil {
			return 0, fmt.Errorf("new sheet: %w", err)
		}
	}
	sw := &sheetWriter{f: f}
	sw.a1Rows(d)
	sw.a1Rejected(d)
	sw.a1Open(d)
	if sw.err != nil {
		return 0, sw.err
	}
	if err := f.Write(w); err != nil {
		return 0, err
	}
	return len(d.Rows), nil
}

func (s *sheetWriter) a1Header(d A1Data, title string) {
	if d.Draft {
		s.put(A1DraftLabel, strings.Join(d.DraftReasons(), "; "))
	} else {
		s.put("Peta baris disetujui Tax")
	}
	s.put(fmt.Sprintf("Bukti potong 1721-A1 %s, company %d, tahun %d, divisi %s", title, d.CompanyID, d.Year,
		strings.Join(d.Divisions, ", ")))
}

func (s *sheetWriter) a1Rows(d A1Data) {
	s.start(SheetA1)
	s.a1Header(d, "per NPWP")
	s.put("Satu baris per subjek pajak (rantai NIK + NPWP/KTP, ditutup transitif, D-127 (6)); nilai dibulatkan ke rupiah per baris sebelum dijumlah; baris 9, 11, 12-23 belum dihitung; " +
		A1WiderFlag + " = subjek lebih luas dari kelompok YTD run mana pun, cek Tax; kolom Konflik identitas " + A1WiderFlag +
		" = subjek berisi dua NPWP 16 digit/KTP berbeda, dipisah per penempatan seperti YTD run (D-134 (5)), cek Tax")
	hdr := make([]any, 0, 6+len(A1Lines)+8)
	hdr = append(hdr, "NIK (divisi)", hdrNama, "NPWP/NIK", "Sumber", "Masa awal", "Masa akhir")
	for _, l := range A1Lines[:a1BrutoLines] {
		hdr = append(hdr, "Baris "+l)
	}
	hdr = append(hdr, "Baris 8 (bruto)")
	hdr = append(hdr, "Baris 10", "Baris 11")
	s.put(append(hdr, "Belum dipetakan", "Potongan -1 mengurangi baris 8", "Tax adj Tunjangan", "Tax adj Potongan", "Bruto PPHSLIP01", "Selisih", "PPh dipotong",
		"Lebih luas dari YTD run", "Konflik identitas")...)
	for _, r := range d.Rows {
		row := []any{strings.Join(r.NIKs, ", "), r.Nama, r.TaxID, r.TaxIDSource, r.FirstYYMM, r.LastYYMM}
		for _, v := range r.Lines[:a1BrutoLines] {
			row = append(row, v)
		}
		row = append(row, r.Bruto(), r.Lines[a1Line10], pdf.A1NotComputed) // line 11: D-127 (5)
		wider, conflict := "", ""
		if r.WiderThanYTD {
			wider = A1WiderFlag
		}
		if r.IDConflict {
			conflict = A1WiderFlag
		}
		s.put(append(row, r.Unmapped, r.Reduced, r.AdjEarn, r.AdjDeduct, r.BrutoTotal, r.Gap(), r.PPhPaid, wider, conflict)...)
	}
	if d.SkippedNoHead > 0 {
		s.put()
		s.put("Detail tanpa head (dilewati, D-70)", d.SkippedNoHead)
	}
}

func (s *sheetWriter) a1Rejected(d A1Data) {
	s.start(SheetA1Rejected)
	s.a1Header(d, "ditolak")
	s.put(run1721Note)
	s.put("NIK (divisi)", "Alasan")
	for _, r := range d.Rejected {
		s.put(strings.Join(r.NIKs, ", "), strings.Join(r.Reasons, ", "))
	}
}

func (s *sheetWriter) a1Open(d A1Data) {
	s.start(SheetA1Open)
	s.a1Header(d, "bulan belum CLOSED")
	s.put("Bulan dengan run ACTIVE yang belum CLOSED tidak dijumlah di A1; keluaran tetap DRAFT sampai semua bulan CLOSED (D-127 (3))")
	s.put("Divisi", "Periode", "Status")
	for _, m := range d.OpenMonths {
		s.put(m.Div, m.YYMM, m.Status)
	}
}

const run1721Note = "YTD_PLACEMENT_OUT_OF_SCOPE = ada penempatan di divisi di luar scope dengan penghasilan tahun ini. Tidak digabung; perbaiki master/scope lalu ekspor ulang"
