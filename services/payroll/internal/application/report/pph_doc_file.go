package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// PPh document downloads (D-93 (4)): PPH_MONTHLY (`<yymm>M<nik>.pdf`, zip `pph_monthly_<div>_<yymm>.zip`),
// PPH_DEC_SETTLE (`<yyyy>D<nik>.pdf`, zip `pph_dec_<div>_<yyyy>.zip`) and PPH_ANNUAL + nik (`<yyyy>S<nik>.pdf`). Same
// rules as SlipFile: every PDF is AES-256 encrypted with the DOB password of its NIK (the plain PDF never leaves this
// file), a zip is stored in NIK order with mtime = approval time and capped at maxSlipZip, NIKs without a birth date
// are skipped and counted. The audit row (REPORT_EXPORT) holds counts and flags only, never a NIK, amount or password.

// ErrPPHMismatch is returned when no document could be built because the PPh remarks of the run did not parse or did
// not match P1 (D-93 (1)); the message names no NIK.
var ErrPPHMismatch = errors.New("report: remark PPh tidak cocok dengan P1, dokumen tidak dibuat")

// PPHDocConfig is the server side input of a PPh document download. PIIKey decrypts the NPWP (printed masked);
// OnlyNIK limits the download to one NIK (PDF instead of zip).
type PPHDocConfig struct {
	PIIKey  string
	OnlyNIK string
}

const (
	jenisPPHMonthly   = "pph_monthly"
	jenisPPHDecSettle = "pph_dec_settle"
	jenisPPHAnnualPDF = "pph_annual_pdf"
	keyMismatch       = "mismatch"
)

// pphPerson is what a PPh document needs from pyr_employee.
type pphPerson struct {
	DOB   *time.Time
	NPWP  string
	TaxID string
}

// pphPack is one download: the NIKs in order and how to render the plain PDF of the i-th one.
type pphPack struct {
	num     int    // yymm (monthly) or year, the number in the file name
	letter  string // M, D or S
	zipName string
	niks    []string
	render  func(i int, p pphPerson) ([]byte, error) // plain PDF of niks[i]
}

// pack encrypts and zips the documents. single = the one-NIK download: the PDF itself, ErrNoBirthDate without a birth
// date. Otherwise a zip; NIKs without a birth date are counted in File.Skipped.
func (p pphPack) pack(people map[string]pphPerson, policy string, approvedAt time.Time, single bool) (File, error) {
	zf := newZipFiles(approvedAt, maxSlipZip)
	f := File{Name: p.zipName}
	for i, nik := range p.niks {
		name, err := docFileName(p.num, p.letter, nik)
		if err != nil {
			return File{}, err
		}
		pe := people[nik]
		pw, err := docPassword(policy, pe.DOB)
		if errors.Is(err, pdf.ErrNoBirthDate) {
			if single {
				return File{}, ErrNoBirthDate
			}
			f.Skipped++
			continue
		}
		if err != nil {
			return File{}, err
		}
		plain, err := p.render(i, pe)
		if err != nil {
			return File{}, err
		}
		enc, err := pdf.Encrypt(plain, pw)
		if err != nil {
			return File{}, err
		}
		if single {
			return File{Name: name, Content: enc, Rows: 1}, nil
		}
		if err := zf.add(name, enc); err != nil {
			return File{}, err
		}
		f.Rows++
	}
	if f.Rows == 0 {
		return f, nil // the caller words the error (it knows the mismatch count)
	}
	var err error
	if f.Content, err = zf.finish(); err != nil {
		return File{}, err
	}
	return f, nil
}

// noDocError explains an empty download: mismatches (when any) win over "nothing there".
func noDocError(skippedNoDOB, mismatch int) error {
	if mismatch > 0 {
		return fmt.Errorf("%w (tidak cocok: %d, tanpa tanggal lahir: %d; remark dibulatkan ke rupiah, THR dengan sen dapat tidak cocok)",
			ErrPPHMismatch, mismatch, skippedNoDOB)
	}
	return fmt.Errorf("%w: tidak ada dokumen PPh untuk NIK/periode ini (tanpa tanggal lahir: %d)", ErrNoRows, skippedNoDOB)
}

// loadPPHPeople reads the birth date, NPWP (decrypted with key, in memory only) and PTKP status of niks.
func loadPPHPeople(ctx context.Context, tx *sql.Tx, q Query, key string, niks []string) (map[string]pphPerson, error) {
	out := make(map[string]pphPerson, len(niks))
	if len(niks) == 0 {
		return out, nil
	}
	if err := setPIIKey(ctx, tx, key); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `WITH k AS (SELECT COALESCE(current_setting('app.pii_key', true), '') AS v)
SELECT e.pe_nik, e.pe_birth_date, COALESCE(e.pe_tax_id, ''),
  CASE WHEN k.v = '' OR e.pe_npwp_enc IS NULL THEN '' ELSE payroll.pgp_sym_decrypt(e.pe_npwp_enc, k.v) END
FROM k, payroll.pyr_employee e
WHERE e.pe_company_id = $1 AND e.pe_division = $2 AND e.pe_nik = ANY($3::text[])`, q.CompanyID, q.Division, textArray(niks))
	if err != nil {
		return nil, redact("read PPh PII", err, key)
	}
	defer closeRows(rows)
	for rows.Next() {
		var nik string
		var dob sql.NullTime
		var p pphPerson
		if err := rows.Scan(&nik, &dob, &p.TaxID, &p.NPWP); err != nil {
			return nil, redact("scan PPh PII", err, key)
		}
		p.NPWP = strings.TrimSpace(p.NPWP)
		if dob.Valid {
			t := dob.Time
			p.DOB = &t
		}
		out[nik] = p
	}
	if err := rows.Err(); err != nil {
		return nil, redact("read PPh PII", err, key)
	}
	return out, nil
}

func pphBase(company, division string, nik, nama, taxCode string, p pphPerson) pdf.PPHPerson {
	if taxCode == "" {
		taxCode = p.TaxID
	}
	return pdf.PPHPerson{Company: company, NIK: nik, Nama: nama, Division: division, NPWP: p.NPWP, PTKP: taxCode}
}

func pphMonthlyPDF(e PPHMonthlyEmp, base pdf.PPHPerson, periodName string, approvedAt time.Time) ([]byte, error) {
	return pdf.RenderPPHMonthly(pdf.PPHMonthly{PPHPerson: base, PeriodName: periodName, Category: e.Remark.Category,
		Band: rupiah(e.Remark.BandMin) + " - " + rupiah(e.Remark.BandMax), Rate: e.Remark.Rate.String(), Gross: e.Gross,
		THRGross: e.Remark.THRGross, PPhTER: e.PPhTER, Credit: e.Remark.THRPPh, PPh: e.PPh, Subsidi: e.Subsidi,
		PPhCompany: e.PPhCompany, Addition: e.Addition, ApprovedAt: approvedAt})
}

const noteDecPaid = "PPh dibayar = jumlah PPh masa sebelumnya yang dicatat perhitungan Desember (data run, tanpa penggabungan penempatan lain)"

func pphDecSettlePDF(e PPHDecSettleEmp, base pdf.PPHPerson, year int, periodName string, approvedAt time.Time) ([]byte, error) {
	r := e.Remark
	return pdf.RenderPPHDecSettle(pdf.PPHDecSettle{PPHPerson: base, Year: year, PeriodName: periodName, Bruto: r.Bruto,
		Pengurang: r.Pengurang, BiayaJab: r.BiayaJab, PTKPAmount: r.PTKP, PKP: r.PKP, PPhYear: r.PPhYear, PPhPaid: r.PPhPaid,
		PPhDec: e.PPh, WorkMonths: r.WorkMonths, Resign: r.Resign, PPhCompany: e.PPhCompany, Addition: e.Addition,
		Notes: []string{noteDecPaid}, ApprovedAt: approvedAt})
}

// pphAnnualPDF maps one PPHEmp of the loaded year to the PPHSLIP01 PDF: months that are not CLOSED print "-" and are
// listed in one note (no estimate, D-87 (4)); another placement is noted, not merged (D-92 (6a)).
func pphAnnualPDF(d PPHAnnualData, e PPHEmp, base pdf.PPHPerson, approvedAt time.Time) ([]byte, error) {
	a := pdf.PPHAnnual{PPHPerson: base, Year: d.Year, THRGross: e.ThrGross, THRPPh: e.ThrPPh, BonusGross: e.BonusGross,
		BonusPPh: e.BonusPPh, AdjEarn: e.AdjEarn, AdjDeduct: e.AdjDeduct, ApprovedAt: approvedAt}
	var open []string
	for i, m := range d.Months {
		if m.Closed() {
			a.Months[i] = pdf.PPHAnnualMonth{Has: true, Bruto: e.Bruto[i], PPh: e.P1[i]}
		} else {
			open = append(open, pphMonthNames[i])
		}
	}
	if len(open) > 0 {
		a.Notes = append(a.Notes, "Bulan belum CLOSED atau belum ada periode (dikosongkan): "+strings.Join(open, ", "))
	}
	a.Notes = append(a.Notes, pphNoEstimate)
	if e.IDConflict {
		a.Notes = append(a.Notes, noteIDConflict)
	}
	if e.OtherPlacement {
		a.Notes = append(a.Notes, notePlacement)
	}
	return pdf.RenderPPHAnnual(a)
}

// pphDocTx runs fn in a snapshot transaction (scoped, payroll_app) with the PII key checked first.
func (s *Service) pphDocTx(ctx context.Context, cfg *PPHDocConfig, fn func(tx *sql.Tx) error) error {
	cfg.PIIKey = strings.TrimSpace(cfg.PIIKey)
	if cfg.PIIKey == "" {
		return ErrNoPIIKey
	}
	return s.DB.ScopedTxOpts(ctx, run.SnapshotTx, fn)
}

// PPHMonthlyFile builds the PPH_MONTHLY download of an APPROVED/CLOSED ENGINE run (D-93 (2)(4)): cfg.OnlyNIK set = that
// NIK's PDF, empty = the zip of the division. NIKs without a TER remark of this month are left out silently (counted as
// not applicable), NIKs whose remark does not match P1 are counted in Mismatch, NIKs without a birth date in Skipped.
func (s *Service) PPHMonthlyFile(ctx context.Context, q Query, cfg PPHDocConfig) (File, error) {
	q.AllowOpen, q.AllowLegacy = false, false
	var f File
	err := s.pphDocTx(ctx, &cfg, func(tx *sql.Tx) error {
		f = File{} // the tx may be retried
		d, err := LoadPPHMonthly(ctx, tx, q, cfg.OnlyNIK)
		if err != nil {
			return err
		}
		company, policy, approvedAt, err := slipHeader(ctx, tx, q, d.RunID)
		if err != nil {
			return err
		}
		niks := make([]string, len(d.Emps))
		for i, e := range d.Emps {
			niks[i] = e.NIK
		}
		people, err := loadPPHPeople(ctx, tx, q, cfg.PIIKey, niks)
		if err != nil {
			return err
		}
		period := PeriodName(q.YYMM)
		pack := pphPack{num: q.YYMM, letter: "M", zipName: fileNameExt("pph_monthly", q, "zip"), niks: niks,
			render: func(i int, p pphPerson) ([]byte, error) {
				e := d.Emps[i]
				return pphMonthlyPDF(e, pphBase(company, q.Division, e.NIK, e.Nama, e.TaxCode, p), period, approvedAt)
			}}
		if f, err = s.finishPPHDoc(ctx, tx, q, jenisPPHMonthly, pack, people, policy, approvedAt, cfg.OnlyNIK, d.PPHDocCounts); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// PPHDecSettleFile builds the PPH_DEC_SETTLE download (December, or the leaver month of tax v2) like PPHMonthlyFile.
func (s *Service) PPHDecSettleFile(ctx context.Context, q Query, cfg PPHDocConfig) (File, error) {
	q.AllowOpen, q.AllowLegacy = false, false
	var f File
	err := s.pphDocTx(ctx, &cfg, func(tx *sql.Tx) error {
		f = File{}
		d, err := LoadPPHDecSettle(ctx, tx, q, cfg.OnlyNIK)
		if err != nil {
			return err
		}
		company, policy, approvedAt, err := slipHeader(ctx, tx, q, d.RunID)
		if err != nil {
			return err
		}
		niks := make([]string, len(d.Emps))
		for i, e := range d.Emps {
			niks[i] = e.NIK
		}
		people, err := loadPPHPeople(ctx, tx, q, cfg.PIIKey, niks)
		if err != nil {
			return err
		}
		year, period := q.YYMM/100, PeriodName(q.YYMM)
		pack := pphPack{num: year, letter: "D", zipName: fileNameExt("pph_dec", Query{Division: q.Division, YYMM: year}, "zip"), niks: niks,
			render: func(i int, p pphPerson) ([]byte, error) {
				e := d.Emps[i]
				return pphDecSettlePDF(e, pphBase(company, q.Division, e.NIK, e.Nama, e.TaxCode, p), year, period, approvedAt)
			}}
		f, err = s.finishPPHDoc(ctx, tx, q, jenisPPHDecSettle, pack, people, policy, approvedAt, cfg.OnlyNIK, d.PPHDocCounts)
		return err
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// finishPPHDoc packs the documents, words an empty result, and writes the audit row (counts and flags only).
func (s *Service) finishPPHDoc(ctx context.Context, tx *sql.Tx, q Query, jenis string, pack pphPack, people map[string]pphPerson,
	policy string, approvedAt time.Time, only string, c PPHDocCounts) (File, error) {
	f, err := pack.pack(people, policy, approvedAt, only != "")
	if err != nil {
		return File{}, err
	}
	f.Mismatch, f.SkippedNoHead = c.Mismatch, c.SkippedNoHead
	if f.Rows == 0 {
		return File{}, noDocError(f.Skipped, c.Mismatch)
	}
	err = s.writeAudit(ctx, tx, q, jenis, f.Rows, map[string]any{keyPeriodStatus: c.Status, "skipped": f.Skipped,
		keyMismatch: c.Mismatch, keyNIKFilter: only != "", keySkippedNoHead: c.SkippedNoHead})
	return f, err
}

// PPHAnnualPDF builds the PPHSLIP01 PDF of one NIK for the year of q.YYMM (D-93 (4)): CLOSED months only, ENGINE or
// LEGACY runs like the workbook. A NIK without any line in the year is ErrNoRows, without a birth date ErrNoBirthDate.
func (s *Service) PPHAnnualPDF(ctx context.Context, q Query, cfg PPHDocConfig) (File, error) {
	if cfg.OnlyNIK == "" {
		return File{}, fmt.Errorf("%w: PPH_ANNUAL PDF butuh NIK", ErrNoRows)
	}
	q.AllowOpen, q.AllowLegacy = false, true
	var f File
	err := s.pphDocTx(ctx, &cfg, func(tx *sql.Tx) error {
		f = File{}
		d, err := loadPPHAnnual(ctx, tx, q)
		if err != nil {
			return err
		}
		e, ok := findPPHEmp(d, cfg.OnlyNIK)
		if !ok {
			return fmt.Errorf("%w: NIK tidak punya data PPh tahun %d", ErrNoRows, d.Year)
		}
		last := d.lastClosed()
		company, policy, approvedAt, err := slipHeader(ctx, tx, Query{CompanyID: q.CompanyID, YYMM: last.YYMM, Division: q.Division}, last.RunID)
		if err != nil {
			return err
		}
		people, err := loadPPHPeople(ctx, tx, q, cfg.PIIKey, []string{e.NIK})
		if err != nil {
			return err
		}
		pack := pphPack{num: d.Year, letter: "S", niks: []string{e.NIK},
			render: func(_ int, p pphPerson) ([]byte, error) {
				return pphAnnualPDF(d, e, pphBase(company, q.Division, e.NIK, e.Nama, "", p), approvedAt)
			}}
		if f, err = pack.pack(people, policy, approvedAt, true); err != nil {
			return err
		}
		f.SkippedNoHead = d.SkippedNoHead
		return s.writeAudit(ctx, tx, q, jenisPPHAnnualPDF, f.Rows, map[string]any{"months_closed": d.MonthsClosed(),
			"run_kinds": d.RunKinds(), keyNIKFilter: true, keySkippedNoHead: d.SkippedNoHead})
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

func findPPHEmp(d PPHAnnualData, nik string) (PPHEmp, bool) {
	for _, e := range d.Emps {
		if e.NIK == nik {
			return e, true
		}
	}
	return PPHEmp{}, false
}

// lastClosed is the latest shown month (loadPPHAnnual guarantees at least one); its approval time dates the PDF.
func (d PPHAnnualData) lastClosed() PPHMonth {
	for i := len(d.Months) - 1; i >= 0; i-- {
		if d.Months[i].Closed() {
			return d.Months[i]
		}
	}
	return PPHMonth{}
}
