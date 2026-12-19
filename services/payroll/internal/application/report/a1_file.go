package report

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/xuri/excelize/v2"
)

// 1721-A1 workbook (T228, D-124 (4a)): sheet A1 (one row per accepted tax subject, form lines 1..7, 8, 10, 11, plus the
// unmapped bruto and the gap to the PPHSLIP01 bruto) and sheet Ditolak (rejected subjects with their reason codes). Every
// sheet starts with the DRAFT label until Tax signs off the line map (D-125 (3)). The workbook holds NIKs, names, NPWP and
// rupiah: never commit it.

// A1 sheets.
const (
	SheetA1         = "A1"
	SheetA1Rejected = "Ditolak"
	A1DraftLabel    = "DRAFT — belum disetujui Tax"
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
	if _, err := f.NewSheet(SheetA1Rejected); err != nil {
		return 0, fmt.Errorf("new sheet: %w", err)
	}
	sw := &sheetWriter{f: f}
	sw.a1Rows(d)
	sw.a1Rejected(d)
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
		s.put(A1DraftLabel)
	} else {
		s.put("Peta baris disetujui Tax")
	}
	s.put(fmt.Sprintf("Bukti potong 1721-A1 %s, company %d, tahun %d, divisi %s", title, d.CompanyID, d.Year,
		strings.Join(d.Divisions, ", ")))
}

func (s *sheetWriter) a1Rows(d A1Data) {
	s.start(SheetA1)
	s.a1Header(d, "per NPWP")
	s.put("Satu baris per subjek pajak (kunci YTD run: rantai NIK + NPWP/KTP, D-124 (2)); nilai dibulatkan ke rupiah per baris sebelum dijumlah; baris 9, 12-23 belum dihitung")
	hdr := make([]any, 0, 6+len(A1Lines)+7)
	hdr = append(hdr, "NIK (divisi)", hdrNama, "NPWP/NIK", "Sumber", "Masa awal", "Masa akhir")
	for _, l := range A1Lines[:a1BrutoLines] {
		hdr = append(hdr, "Baris "+l)
	}
	hdr = append(hdr, "Baris 8 (bruto)")
	for _, l := range A1Lines[a1BrutoLines:] {
		hdr = append(hdr, "Baris "+l)
	}
	s.put(append(hdr, "Belum dipetakan", "Tax adj Tunjangan", "Tax adj Potongan", "Bruto PPHSLIP01", "Selisih", "PPh dipotong")...)
	for _, r := range d.Rows {
		row := []any{strings.Join(r.NIKs, ", "), r.Nama, r.TaxID, r.TaxIDSource, r.FirstYYMM, r.LastYYMM}
		for _, v := range r.Lines[:a1BrutoLines] {
			row = append(row, v)
		}
		row = append(row, r.Bruto())
		for _, v := range r.Lines[a1BrutoLines:] {
			row = append(row, v)
		}
		s.put(append(row, r.Unmapped, r.AdjEarn, r.AdjDeduct, r.BrutoTotal, r.Gap(), r.PPhPaid)...)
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

const run1721Note = "YTD_NPWP_CONFLICT = dua NPWP berbeda dalam satu subjek; YTD_PLACEMENT_OUT_OF_SCOPE = ada penempatan di divisi di luar scope dengan penghasilan tahun ini. Tidak digabung; perbaiki master/scope lalu ekspor ulang"
