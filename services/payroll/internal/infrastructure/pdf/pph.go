package pdf

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
	"github.com/shopspring/decimal"
)

// PPh documents (D-93 (4)(5c), 16§2.2): PPH_MONTHLY, PPH_DEC_SETTLE and the PPHSLIP01 per NIK (PPH_ANNUAL). The structs
// carry plain decimals and strings only (no dependency on the report package); the caller decides which values to
// pass. Same rules as the slip: pure Go (fpdf), PDF dates = approval time so the bytes are deterministic before
// encryption, NPWP is masked, watermark name + NIK. Encrypt, Validate, Password and ContentHash from slip.go apply.

const (
	pphPageW, pphPageH = 210.0, 297.0
	pphMargin          = 15.0
	pphBoxTop          = 36.0
	pphTableTop        = 64.0
	pphBottom          = pphPageH - 30.0 // last y of the notes
)

// PPHPerson is the header block shared by the three documents.
type PPHPerson struct {
	Company   string
	NIK, Nama string
	Division  string
	NPWP      string // plaintext or already masked; always printed masked (MaskNPWP)
	PTKP      string // PTKP status (tax code), e.g. "K1"
}

// PPHMonthly is the monthly PPh 21 explanation (TER month, D-93 (1)(5b)). Rate is the TER percentage as printed in
// the remark ("1.5"). Credit is the PPh THR already withheld in the same month; PPh (P1) is what the payslip deducts.
// Subsidi, PPhCompany (P5) and Addition (P7) are info rows printed only when non-zero (not part of the cross check).
type PPHMonthly struct {
	PPHPerson
	PeriodName string // e.g. "Januari 2027"
	Category   string // TER category A | B | C
	Band       string // income band text, e.g. "5.400.001 - 5.650.000"
	Rate       string
	Gross      decimal.Decimal // monthly gross
	THRGross   decimal.Decimal // THR/Bonus gross in this month, zero = no THR
	PPhTER     decimal.Decimal // ROUND((Gross+THR) x rate) before the THR credit
	Credit     decimal.Decimal // PPh THR already withheld
	PPh        decimal.Decimal // P1
	Subsidi    decimal.Decimal
	PPhCompany decimal.Decimal
	Addition   decimal.Decimal
	Notes      []string
	ApprovedAt time.Time
}

// PPHDecSettle is the annual settlement of the December (or resignation) month (06§6.2). PPhDec is the amount the
// payslip deducts: positive = kurang bayar, negative = lebih bayar.
type PPHDecSettle struct {
	PPHPerson
	Year       int
	PeriodName string
	Bruto      decimal.Decimal
	Pengurang  decimal.Decimal
	BiayaJab   decimal.Decimal
	PTKPAmount decimal.Decimal
	PKP        decimal.Decimal
	PPhYear    decimal.Decimal // PPh setahun
	PPhPaid    decimal.Decimal // PPh dibayar Jan..Nov
	PPhDec     decimal.Decimal // P1 of the settlement month
	WorkMonths int             // 0 = full year, not printed
	Resign     bool
	PPhCompany decimal.Decimal
	Addition   decimal.Decimal
	Notes      []string
	ApprovedAt time.Time
}

// PPHAnnualMonth is one month of PPHSLIP01. Has is false for a month that is not CLOSED (printed "-").
type PPHAnnualMonth struct {
	Has        bool
	Bruto, PPh decimal.Decimal
}

// PPHAnnual is the PPHSLIP01 per NIK (11§2.5): Jan..Dec, THR, Bonus, adjustments.
type PPHAnnual struct {
	PPHPerson
	Year       int
	Months     [12]PPHAnnualMonth
	THRGross   decimal.Decimal
	THRPPh     decimal.Decimal
	BonusGross decimal.Decimal
	BonusPPh   decimal.Decimal
	AdjEarn    decimal.Decimal
	AdjDeduct  decimal.Decimal
	Notes      []string
	ApprovedAt time.Time
}

var monthNames = [12]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

// MaskNPWP keeps the last four digits and masks the other digits with "*"; separators stay. Masking twice is a no-op.
func MaskNPWP(s string) string {
	digits := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	var b strings.Builder
	seen := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			seen++
			if digits-seen >= 4 {
				c = '*'
			}
		}
		b.WriteRune(c)
	}
	return b.String()
}

// pphRow is one printed row of the figures table.
type pphRow struct {
	cells   []string // one per column
	bold    bool
	heading bool // shaded sub heading, only cells[0] is printed
}

type pphDoc struct {
	title, subtitle     string // PDF title, line under the company
	person              PPHPerson
	periodLabel, period string // box field, e.g. "Masa Pajak" / "Januari 2027"
	widths              []float64
	aligns              []string
	heads               []string
	rows                []pphRow
	notes               []string
	approvedAt          time.Time
	draft               bool   // DRAFT watermark (1721-A1 before Tax sign-off, T229)
	idLabel             string // label of the tax id cell, "" = NPWP
	fullID              bool   // print the tax id unmasked (A1, only for payroll.slip.file.export, D-125 (1))
}

func pphDec(label string, v decimal.Decimal) pphRow { return pphRow{cells: []string{label, Money(v)}} }

func pphInfo(rows []pphRow, label string, v decimal.Decimal) []pphRow {
	if v.IsZero() {
		return rows
	}
	return append(rows, pphDec(label, v))
}

// RenderPPHMonthly builds the unencrypted monthly PPh 21 PDF (A4 portrait).
func RenderPPHMonthly(m PPHMonthly) ([]byte, error) {
	rows := []pphRow{{cells: []string{"Perhitungan PPh 21 (TER)"}, heading: true},
		{cells: []string{"Kategori TER", orDash(m.Category)}},
		{cells: []string{"Rentang penghasilan", orDash(m.Band)}},
		{cells: []string{"Tarif TER", orDash(m.Rate) + " %"}},
		pphDec("Penghasilan bruto bulan ini", m.Gross)}
	rows = pphInfoIf(rows, !m.THRGross.IsZero(), "THR / Bonus bulan ini", m.THRGross)
	rows = append(rows, pphDec("PPh 21 menurut tarif TER", m.PPhTER))
	rows = pphInfoIf(rows, !m.Credit.IsZero(), "Kredit PPh THR yang sudah dipotong", m.Credit.Neg())
	rows = append(rows, pphRow{cells: []string{"PPh 21 dipotong bulan ini", Money(m.PPh)}, bold: true})
	if !m.Subsidi.IsZero() || !m.PPhCompany.IsZero() || !m.Addition.IsZero() {
		rows = append(rows, pphRow{cells: []string{"Informasi (tidak ikut perhitungan di atas)"}, heading: true})
		rows = pphInfo(rows, "Subsidi PPh", m.Subsidi)
		rows = pphInfo(rows, "PPh ditanggung perusahaan", m.PPhCompany)
		rows = pphInfo(rows, "PPh tambahan (addition)", m.Addition)
	}
	return renderPPH(pphDoc{title: "PPh 21 Bulanan " + m.PeriodName, subtitle: "RINCIAN PPh 21 BULANAN", person: m.PPHPerson,
		periodLabel: "Masa Pajak", period: m.PeriodName, widths: []float64{120, 60}, aligns: []string{"L", "R"},
		heads: []string{"Keterangan", "Nilai (Rp)"}, rows: rows, notes: m.Notes, approvedAt: m.ApprovedAt})
}

// RenderPPHDecSettle builds the unencrypted PPh settlement PDF (A4 portrait).
func RenderPPHDecSettle(s PPHDecSettle) ([]byte, error) {
	rows := []pphRow{{cells: []string{"Perhitungan PPh 21 setahun"}, heading: true},
		pphDec("Penghasilan bruto setahun", s.Bruto),
		pphDec("Pengurang (iuran pensiun/JHT dan sejenisnya)", s.Pengurang),
		pphDec("Biaya jabatan", s.BiayaJab),
		pphDec("PTKP setahun", s.PTKPAmount),
		pphDec("Penghasilan kena pajak (PKP)", s.PKP),
		{cells: []string{"PPh 21 setahun", Money(s.PPhYear)}, bold: true},
		pphDec("PPh 21 yang sudah dibayar (Jan - sebelum masa ini)", s.PPhPaid)}
	label := "PPh 21 kurang bayar (dipotong bulan ini)"
	if s.PPhDec.IsNegative() {
		label = "PPh 21 lebih bayar (dikembalikan bulan ini)"
	}
	rows = append(rows, pphRow{cells: []string{label, Money(s.PPhDec)}, bold: true})
	if s.WorkMonths > 0 || s.Resign {
		rows = append(rows, pphRow{cells: []string{"Keterangan masa kerja"}, heading: true})
		if s.WorkMonths > 0 {
			rows = append(rows, pphRow{cells: []string{"Bulan kerja", fmt.Sprint(s.WorkMonths)}})
		}
		if s.Resign {
			rows = append(rows, pphRow{cells: []string{"Masa pajak terakhir (resign)", "Ya"}})
		}
	}
	if !s.PPhCompany.IsZero() || !s.Addition.IsZero() {
		rows = append(rows, pphRow{cells: []string{"Informasi (tidak ikut perhitungan di atas)"}, heading: true})
		rows = pphInfo(rows, "PPh ditanggung perusahaan", s.PPhCompany)
		rows = pphInfo(rows, "PPh tambahan (addition)", s.Addition)
	}
	return renderPPH(pphDoc{title: fmt.Sprintf("PPh 21 Desember %d", s.Year), subtitle: fmt.Sprintf("PERHITUNGAN PPh 21 AKHIR TAHUN %d", s.Year),
		person: s.PPHPerson, periodLabel: "Masa Pajak", period: s.PeriodName, widths: []float64{120, 60}, aligns: []string{"L", "R"},
		heads: []string{"Keterangan", "Nilai (Rp)"}, rows: rows, notes: s.Notes, approvedAt: s.ApprovedAt})
}

// RenderPPHAnnual builds the unencrypted PPHSLIP01 PDF of one NIK (A4 portrait).
func RenderPPHAnnual(a PPHAnnual) ([]byte, error) {
	rows := make([]pphRow, 0, 20)
	totB, totP := decimal.Zero, decimal.Zero
	for i, m := range a.Months {
		if !m.Has {
			rows = append(rows, pphRow{cells: []string{monthNames[i], "-", "-"}})
			continue
		}
		totB, totP = totB.Add(m.Bruto), totP.Add(m.PPh)
		rows = append(rows, pphRow{cells: []string{monthNames[i], Money(m.Bruto), Money(m.PPh)}})
	}
	rows = append(rows, pphRow{cells: []string{"Subtotal gaji bulanan", Money(totB), Money(totP)}, bold: true})
	if !a.THRGross.IsZero() || !a.THRPPh.IsZero() {
		rows = append(rows, pphRow{cells: []string{"THR", Money(a.THRGross), Money(a.THRPPh)}})
		totB, totP = totB.Add(a.THRGross), totP.Add(a.THRPPh)
	}
	if !a.BonusGross.IsZero() || !a.BonusPPh.IsZero() {
		rows = append(rows, pphRow{cells: []string{"Bonus", Money(a.BonusGross), Money(a.BonusPPh)}})
		totB, totP = totB.Add(a.BonusGross), totP.Add(a.BonusPPh)
	}
	if !a.AdjEarn.IsZero() {
		rows = append(rows, pphRow{cells: []string{"Penyesuaian pajak (penghasilan)", Money(a.AdjEarn), ""}})
		totB = totB.Add(a.AdjEarn)
	}
	if !a.AdjDeduct.IsZero() {
		rows = append(rows, pphRow{cells: []string{"Penyesuaian pajak (potongan)", Money(a.AdjDeduct), ""}})
	}
	rows = append(rows, pphRow{cells: []string{"TOTAL", Money(totB), Money(totP)}, bold: true})
	return renderPPH(pphDoc{title: fmt.Sprintf("Slip PPh Tahunan %d", a.Year), subtitle: fmt.Sprintf("SLIP PPh 21 TAHUNAN %d", a.Year),
		person: a.PPHPerson, periodLabel: "Tahun Pajak", period: fmt.Sprint(a.Year), widths: []float64{80, 52, 48},
		aligns: []string{"L", "R", "R"}, heads: []string{"Bulan", "Penghasilan bruto (Rp)", "PPh 21 (Rp)"}, rows: rows,
		notes: a.Notes, approvedAt: a.ApprovedAt})
}

func pphInfoIf(rows []pphRow, ok bool, label string, v decimal.Decimal) []pphRow {
	if !ok {
		return rows
	}
	return append(rows, pphDec(label, v))
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func renderPPH(d pphDoc) ([]byte, error) {
	p := fpdf.New("P", "mm", "A4", "")
	p.SetCompression(false)
	p.SetCatalogSort(true)
	p.SetCreationDate(d.approvedAt.UTC())
	p.SetModificationDate(d.approvedAt.UTC())
	p.SetProducer("goapps-payroll", true)
	p.SetCreator("goapps-payroll", true)
	p.SetTitle(d.title, false)
	p.SetMargins(pphMargin, pphMargin, pphMargin)
	p.SetAutoPageBreak(false, 0)
	tr := p.UnicodeTranslatorFromDescriptor("")
	p.AddPage()

	pphWatermark(p, tr, d.person.Nama+" / "+d.person.NIK)
	if d.draft {
		pphDraftMark(p)
	}
	pphHeader(p, tr, d)
	y := pphTable(p, tr, d)
	if err := pphNotes(p, tr, d, y); err != nil {
		return nil, err
	}
	p.SetFont("Helvetica", "I", 7.5)
	p.SetXY(pphMargin, pphPageH-pphMargin-5)
	p.CellFormat(pphPageW-2*pphMargin, 5, "Dokumen ini dibuat otomatis oleh sistem, tidak memerlukan tanda tangan.", "T", 0, "C", false, 0, "")

	var b bytes.Buffer
	if err := p.Output(&b); err != nil {
		return nil, fmt.Errorf("render pph: %w", err)
	}
	return b.Bytes(), nil
}

func pphWatermark(p *fpdf.Fpdf, tr func(string) string, text string) {
	p.SetFont("Helvetica", "B", 30)
	p.SetTextColor(200, 200, 200)
	p.SetAlpha(0.3, "Normal")
	t := tr(text)
	p.TransformBegin()
	p.TransformRotate(45, pphPageW/2, pphPageH/2)
	p.Text(pphPageW/2-p.GetStringWidth(t)/2, pphPageH/2, t)
	p.TransformEnd()
	p.SetAlpha(1, "Normal")
	p.SetTextColor(0, 0, 0)
}

// pphDraftMark prints a large red, see-through DRAFT diagonally across the page, 40 mm lower than the name watermark. It is
// drawn before the header and the table, so they stay readable on top of it. Only A1 sets pphDoc.draft (T229); the PPh
// documents leave it false and render exactly as before (TestPPHRenderUnchanged).
func pphDraftMark(p *fpdf.Fpdf) {
	p.SetFont("Helvetica", "B", 70)
	p.SetTextColor(220, 60, 60)
	p.SetAlpha(0.18, "Normal")
	const t = "DRAFT"
	p.TransformBegin()
	p.TransformRotate(45, pphPageW/2, pphPageH/2)
	p.Text(pphPageW/2-p.GetStringWidth(t)/2, pphPageH/2+40, t)
	p.TransformEnd()
	p.SetAlpha(1, "Normal")
	p.SetTextColor(0, 0, 0)
}

func pphHeader(p *fpdf.Fpdf, tr func(string) string, d pphDoc) {
	w := pphPageW - 2*pphMargin
	p.SetFont("Helvetica", "B", 13)
	p.SetXY(pphMargin, 12)
	p.CellFormat(w, 7, tr(spaced(d.person.Company)), "", 1, "C", false, 0, "")
	p.SetFont("Helvetica", "B", 11)
	p.SetX(pphMargin)
	p.CellFormat(w, 7, tr(d.subtitle), "", 1, "C", false, 0, "")

	pr := d.person
	idLabel, id := labelNPWP, MaskNPWP(pr.NPWP)
	if d.idLabel != "" {
		idLabel = d.idLabel
	}
	if d.fullID {
		id = pr.NPWP
	}
	pairs := [3][2][2]string{
		{{"Nama", pr.Nama}, {"NIK", pr.NIK}},
		{{"Divisi", pr.Division}, {idLabel, id}},
		{{"Status PTKP", pr.PTKP}, {d.periodLabel, d.period}},
	}
	p.SetDrawColor(120, 120, 120)
	p.Rect(pphMargin, pphBoxTop, w, 21, "D")
	p.SetDrawColor(0, 0, 0)
	cw := w / 2
	for r, row := range pairs {
		for c, kv := range row {
			x, y := pphMargin+float64(c)*cw+1.5, pphBoxTop+1+float64(r)*6.5
			p.SetFont("Helvetica", "B", 8)
			p.SetXY(x, y)
			p.CellFormat(24, 5, tr(kv[0]), "", 0, "L", false, 0, "")
			fitCell(p, tr, kv[0], ": "+orDash(kv[1]), kv[0] == idLabel, cw-27, x+24, y)
		}
	}
}

// pphTable draws the figures and returns the y below the last row.
func pphTable(p *fpdf.Fpdf, tr func(string) string, d pphDoc) float64 {
	y := pphTableTop
	p.SetFillColor(225, 225, 225)
	p.SetFont("Helvetica", "B", 8.5)
	x := pphMargin
	for i, h := range d.heads {
		p.SetXY(x, y)
		p.CellFormat(d.widths[i], 6, tr(h), "1", 0, d.aligns[i], true, 0, "")
		x += d.widths[i]
	}
	y += 6
	p.SetDrawColor(210, 210, 210)
	total := 0.0
	for _, w := range d.widths {
		total += w
	}
	for _, r := range d.rows {
		style := ""
		if r.bold {
			style = "B"
		}
		if r.heading {
			p.SetFont("Helvetica", "B", 8.5)
			p.SetXY(pphMargin, y)
			p.CellFormat(total, 6, tr(r.cells[0]), "B", 0, "L", true, 0, "")
			y += 6.5
			continue
		}
		p.SetFont("Helvetica", style, 9)
		x = pphMargin
		for i, c := range r.cells {
			p.SetXY(x, y)
			p.CellFormat(d.widths[i], 6, tr(c), "", 0, d.aligns[i], false, 0, "")
			x += d.widths[i]
		}
		y += 6
		p.Line(pphMargin, y, pphMargin+total, y)
		y += 0.5
	}
	p.SetDrawColor(0, 0, 0)
	return y
}

func pphNotes(p *fpdf.Fpdf, tr func(string) string, d pphDoc, y float64) error {
	if len(d.notes) == 0 {
		return nil
	}
	w := pphPageW - 2*pphMargin
	y += 4
	p.SetFont("Helvetica", "B", 8)
	p.SetXY(pphMargin, y)
	p.CellFormat(w, 4, "Catatan", "", 0, "L", false, 0, "")
	y += 5
	p.SetFont("Helvetica", "", 7.5)
	for _, n := range d.notes {
		for _, t := range split(p, tr("- "+n), w-2, 0) {
			if y+3.5 > pphBottom {
				return ErrTooManyLines
			}
			p.SetXY(pphMargin+1, y)
			p.CellFormat(w-2, 3.5, t, "", 0, "L", false, 0, "")
			y += 3.5
		}
	}
	return nil
}
