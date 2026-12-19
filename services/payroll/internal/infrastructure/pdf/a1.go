package pdf

import (
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// 1721-A1 bukti potong per tax subject (T229, D-124 (4b), 16§2.3-2.4): same engine as the PPh documents (renderPPH: pure Go,
// PDF dates = approval time so the bytes are deterministic before encryption, watermark name + NIK). The struct carries plain
// decimals and strings only. Rows the report does not compute yet (9, 11, 12..23; T228, D-127 (5)) print "belum dihitung", never
// a guess.

const (
	labelKTP = "NIK (KTP)"

	// A1NotComputed is printed instead of an amount for the form lines that are not computed yet.
	A1NotComputed = "belum dihitung"

	// A1DraftNote is the first note of a DRAFT document (D-125 (3), D-127 (5)); A1Doc.DraftReasons follow it.
	A1DraftNote = "DRAFT: dokumen ini bukan bukti potong resmi dan tidak untuk dilaporkan atau diserahkan."
)

// A1Lines is the number of summed lines: form lines 1..7 (index 0..6), 10 (7) and 11 (8).
const A1Lines = 9

// A1Doc is one 1721-A1 document.
type A1Doc struct {
	PPHPerson
	Year      int
	TaxIDKTP  bool // the tax id is a KTP number, not an NPWP (label)
	FullTaxID bool // print NPWP/KTP unmasked
	Masa      string
	Lines     [A1Lines]decimal.Decimal
	Unmapped  decimal.Decimal // bruto without a mapping to lines 1..7 (info)
	Reduced   decimal.Decimal // mapped Potongan (pam_sign -1) without a bruto part, already in lines 1..7 (info, T233)
	Gap       decimal.Decimal // PPHSLIP01 bruto minus line 8 (info)
	PPhPaid   decimal.Decimal // Σ P1 + PPh THR/Bonus (info; not split into lines 22A/23A yet)
	Draft     bool
	// DraftReasons are printed after A1DraftNote (e.g. map not signed off, open months, lines not computed).
	DraftReasons []string
	Notes        []string
	ApprovedAt   time.Time
}

var a1LineLabels = [A1Lines]string{
	"Gaji/pensiun", "Tunjangan PPh", "Tunjangan lainnya, uang lembur, dan sebagainya", "Honorarium dan imbalan lain sejenisnya",
	"Premi asuransi yang dibayar pemberi kerja", "Natura dan kenikmatan lainnya", "Tantiem, bonus, gratifikasi, jasa produksi, dan THR",
	"Iuran pensiun atau THT/JHT", "Zakat/sumbangan keagamaan wajib lewat pemberi kerja",
}

// Bruto is line 8, the sum of lines 1..7.
func (a A1Doc) Bruto() decimal.Decimal {
	t := decimal.Zero
	for _, v := range a.Lines[:7] {
		t = t.Add(v)
	}
	return t
}

// RenderA1 builds the unencrypted 1721-A1 PDF of one subject (A4 portrait).
func RenderA1(a A1Doc) ([]byte, error) {
	rows := []pphRow{{cells: []string{"B. Rincian penghasilan dan penghitungan PPh 21"}, heading: true}}
	for i, v := range a.Lines[:7] {
		rows = append(rows, a1Row(fmt.Sprint(i+1), a1LineLabels[i], Money(v), false))
	}
	rows = append(rows, a1Row("8", "Jumlah penghasilan bruto (1 s.d. 7)", Money(a.Bruto()), true),
		a1Row("9", "Biaya jabatan/biaya pensiun", A1NotComputed, false),
		a1Row("10", a1LineLabels[7], Money(a.Lines[7]), false),
		a1Row("11", a1LineLabels[8], A1NotComputed, false), // D-127 (5): not 0,00 until computed
		a1Row("12-23", "Pengurang, neto, PTKP, PKP, PPh terutang dan dipotong", A1NotComputed, false))
	rows = append(rows, pphRow{cells: []string{"Informasi (bukan baris formulir)"}, heading: true})
	if !a.Unmapped.IsZero() {
		rows = append(rows, a1Row("", "Bruto yang belum dipetakan ke baris 1-7", Money(a.Unmapped), false))
	}
	if !a.Reduced.IsZero() {
		rows = append(rows, a1Row("", "Potongan yang mengurangi baris 1-7 (di luar bruto slip PPh)", Money(a.Reduced), false))
	}
	if !a.Gap.IsZero() {
		rows = append(rows, a1Row("", "Total selisih bruto slip PPh tahunan terhadap baris 8 (sudah termasuk yang di atas)", Money(a.Gap), false))
	}
	rows = append(rows, a1Row("", "PPh 21 dipotong setahun (belum dipisah per baris)", Money(a.PPhPaid), false))
	label := ""
	if a.TaxIDKTP {
		label = labelKTP
	}
	notes := make([]string, 0, len(a.Notes)+2)
	if a.Draft {
		n := A1DraftNote
		if len(a.DraftReasons) > 0 {
			n += " Alasan: " + strings.Join(a.DraftReasons, "; ") + "."
		}
		notes = append(notes, n)
	}
	if a.Masa != "" {
		notes = append(notes, "Masa perolehan: "+a.Masa)
	}
	notes = append(notes, a.Notes...)
	return renderPPH(pphDoc{title: fmt.Sprintf("Bukti Potong 1721-A1 %d", a.Year), subtitle: fmt.Sprintf("BUKTI POTONG PPh 21 TAHUNAN (1721-A1) %d", a.Year),
		person: a.PPHPerson, periodLabel: "Tahun Pajak", period: fmt.Sprint(a.Year), widths: []float64{16, 118, 46},
		aligns: []string{"L", "L", "R"}, heads: []string{"No", "Uraian", "Jumlah (Rp)"}, rows: rows, notes: notes,
		approvedAt: a.ApprovedAt, draft: a.Draft, idLabel: label, fullID: a.FullTaxID})
}

func a1Row(no, label, v string, bold bool) pphRow {
	return pphRow{cells: []string{no, label, v}, bold: bold}
}
