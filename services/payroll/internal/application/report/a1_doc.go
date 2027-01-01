package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// 1721-A1 bukti potong PDF per tax subject (T229, D-124 (4b), 16§2.3-2.4). Same data and rules as A1Annual (a1.go), so the PDF
// and the recap workbook always agree. One PDF per subject (not per NIK), AES-256 encrypted with the DOB password of the
// subject's identity member (the same slip password policy of the company), watermark name + NIK, and DRAFT while the line map
// has no complete Tax sign-off, a month is left open, or lines 9, 11, 12..23 are not computed (D-125 (3), D-127 (5)). A single download (OnlyNIK) is the PDF itself; otherwise a zip of the subjects that
// have a placement in the requested division, stored in NIK order with mtime = approval time and capped at maxSlipZip. The file
// name uses the NIK of the subject in that division (`<year>A<nik>.pdf`). Form lines 9 and 12..23 are not computed (T228): the
// PDF prints "belum dihitung" for them. The audit row (jenis a1_pdf) holds counts and flags only: no NIK, amount, NPWP or
// password. Distribution by e-mail (doc_type BUKTI_POTONG) is not part of this file.

// ErrA1Rejected is returned for a single download whose subject is left out of the A1 data (a placement
// outside the caller scope, see the Ditolak sheet of the recap); the message names no NIK.
var ErrA1Rejected = errors.New("report: NIK ini termasuk subjek 1721-A1 yang ditolak (penempatan di luar scope); lihat rekap A1")

// A1DocConfig is the server side input of the A1 PDF download. PIIKey decrypts NPWP/KTP, Unmasked prints the tax id in full
// (only payroll.slip.file.export, D-125 (1)); OnlyNIK limits the download to the subject that has that NIK in the division.
type A1DocConfig struct {
	PIIKey   string
	Unmasked bool
	OnlyNIK  string
}

const (
	jenisA1PDF = "a1_pdf"
	letterA1   = "A"
	keyNoDOB   = "tanpa_password"
)

// A1PDFFile builds the PDF (OnlyNIK set) or the zip of the division (empty). Rows = documents, Skipped = subjects without a
// birth date plus the rejected subjects of the division (zip only).
func (s *Service) A1PDFFile(ctx context.Context, q Query, cfg A1DocConfig) (File, error) {
	var f File
	div := q.Division
	acfg := A1Config{PIIKey: strings.TrimSpace(cfg.PIIKey), Unmasked: cfg.Unmasked}
	if acfg.PIIKey == "" {
		return File{}, ErrNoPIIKey
	}
	err := s.a1Tx(ctx, q, acfg, jenisA1PDF, func(tx *sql.Tx, d A1Data) (int, map[string]any, error) {
		subjects, err := a1Select(d, div, cfg.OnlyNIK)
		if err != nil {
			return 0, nil, err
		}
		head, err := a1DocHeader(ctx, tx, d, subjects)
		if err != nil {
			return 0, nil, err
		}
		out, noDOB, err := a1Pack(subjects, d, div, cfg.OnlyNIK, head)
		if err != nil {
			return 0, nil, err
		}
		f = out // set last: the tx may be retried
		return f.Rows, map[string]any{keyNIKFilter: cfg.OnlyNIK != "", keyNoDOB: noDOB}, nil
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// a1Pack encrypts the documents of the subjects and packs them: single (only != "") = the PDF itself, ErrNoBirthDate without a
// birth date; otherwise a zip, subjects without a birth date are counted (noDOB).
func a1Pack(subjects []A1Row, d A1Data, div, only string, head a1Head) (f File, noDOB int, err error) {
	single := only != ""
	zf := newZipFiles(head.zipTime(d, subjects), maxSlipZip)
	for _, sub := range subjects {
		nik := only
		if !single {
			nik, _ = sub.NIKIn(div)
		}
		at := head.approvedAt(d, sub)
		content, name, err := a1Encrypted(sub, d, head.company, head.policy[at], nik, div, at)
		if errors.Is(err, pdf.ErrNoBirthDate) {
			if single {
				return File{}, 0, ErrNoBirthDate
			}
			noDOB++
			continue
		}
		if err != nil {
			return File{}, 0, err
		}
		if single {
			return File{Name: name, Content: content, Rows: 1, SkippedNoHead: d.SkippedNoHead}, 0, nil
		}
		if err := zf.add(name, content); err != nil {
			return File{}, 0, err
		}
		f.Rows++
	}
	f.Name = fileNameExt("a1", Query{Division: div, YYMM: d.Year}, "zip")
	f.Skipped = noDOB + a1RejectedIn(d, div)
	f.SkippedNoHead = d.SkippedNoHead
	if f.Rows == 0 {
		return File{}, noDOB, fmt.Errorf("%w: tidak ada bukti potong 1721-A1 untuk divisi/tahun ini (tanpa tanggal lahir: %d)", ErrNoRows, noDOB)
	}
	if f.Content, err = zf.finish(); err != nil {
		return File{}, noDOB, err
	}
	return f, noDOB, nil
}

// a1Select picks the subjects of the download: the one with NIK only in div, or every subject with a placement in div.
func a1Select(d A1Data, div, only string) ([]A1Row, error) {
	var out []A1Row
	for _, r := range d.Rows {
		if only != "" {
			if r.Has(only, div) {
				return []A1Row{r}, nil
			}
			continue
		}
		if _, ok := r.NIKIn(div); ok {
			out = append(out, r)
		}
	}
	if only == "" {
		return out, nil
	}
	for _, rj := range d.Rejected {
		for _, n := range rj.NIKs {
			if n == only+" ("+div+")" {
				return nil, ErrA1Rejected
			}
		}
	}
	return nil, fmt.Errorf("%w: NIK tidak punya data 1721-A1 tahun %d", ErrNoRows, d.Year)
}

// a1RejectedIn counts the rejected subjects with a placement in div.
func a1RejectedIn(d A1Data, div string) int {
	n := 0
	suffix := " (" + div + ")"
	for _, rj := range d.Rejected {
		for _, m := range rj.NIKs {
			if strings.HasSuffix(m, suffix) {
				n++
				break
			}
		}
	}
	return n
}

// a1Encrypted renders and encrypts the document of one subject as seen from (nik, division); it returns the bytes and the file name.
func a1Encrypted(r A1Row, d A1Data, company, policy, nik, division string, approvedAt time.Time) ([]byte, string, error) {
	pw, err := docPassword(policy, r.DOB)
	if err != nil {
		return nil, "", err
	}
	plain, err := pdf.RenderA1(a1PDFDoc(r, d, company, nik, division, approvedAt))
	if err != nil {
		return nil, "", err
	}
	enc, err := pdf.Encrypt(plain, pw)
	if err != nil {
		return nil, "", err
	}
	name, err := docFileName(d.Year, letterA1, nik)
	return enc, name, err
}

// a1PDFDoc maps the A1 row to the document: the lines are already ROUND'ed rupiah sums (a1.go).
func a1PDFDoc(r A1Row, d A1Data, company, nik, division string, approvedAt time.Time) pdf.A1Doc {
	doc := pdf.A1Doc{PPHPerson: pdf.PPHPerson{Company: company, NIK: nik, Nama: r.Nama, Division: division, NPWP: r.TaxID},
		Year: d.Year, TaxIDKTP: r.TaxIDSource == "KTP", FullTaxID: d.Unmasked, Lines: r.Lines, Unmapped: r.Unmapped, Reduced: r.Reduced, Gap: r.Gap(),
		PPhPaid: r.PPhPaid, Draft: d.Draft, DraftReasons: d.DraftReasons(), ApprovedAt: approvedAt}
	if r.FirstYYMM != 0 {
		doc.Masa = PeriodName(r.FirstYYMM) + " s.d. " + PeriodName(r.LastYYMM)
	}
	if len(r.Members) > 1 {
		doc.Notes = append(doc.Notes, "Penghasilan digabung dari beberapa penempatan (NIK) dengan NPWP/NIK yang sama.")
	}
	if r.IDConflict {
		doc.Notes = append(doc.Notes, "NPWP/KTP karyawan ini bentrok dengan penempatan lain (dua NPWP 16 digit atau KTP berbeda); penghasilan tidak digabung, dihitung per penempatan; perlu dicek Tax (D-134 (5)).")
	}
	if r.WiderThanYTD {
		doc.Notes = append(doc.Notes, "Subjek ini lebih luas dari kelompok YTD yang dipakai perhitungan PPh bulanan; perlu dicek Tax (D-127 (6)).")
	}
	if open := d.OpenMonthsIn(r.Divs()); len(open) > 0 {
		doc.Notes = append(doc.Notes, "Bulan belum CLOSED, tidak dijumlah: "+a1OpenText(open)+".")
	}
	return doc
}

// a1OpenText lists open months as "Juni 2027 (SOLO)", at most 6, then "dan N lainnya".
func a1OpenText(open []A1OpenMonth) string {
	const maxShown = 6
	parts := make([]string, 0, maxShown+1)
	for i, m := range open {
		if i == maxShown {
			parts = append(parts, fmt.Sprintf("dan %d lainnya", len(open)-maxShown))
			break
		}
		parts = append(parts, PeriodName(m.YYMM)+" ("+m.Div+")")
	}
	return strings.Join(parts, ", ")
}

// a1Head is the header data of an A1 download: the company name, the approval time per division (last period of the year of
// that division) and the ACTIVE slip password policy at each approval time in use.
type a1Head struct {
	company  string
	approved map[string]time.Time // division → approval time of its last month (absent: 31 December)
	policy   map[time.Time]string // approval time → policy code
}

// approvedAt is the approval time of a subject: that of the latest last month over the divisions of its placements (T234 (a):
// the same for every download that contains the subject, so a subject worked in two divisions never gets two dates or two
// password policies); the latest approval among the divisions that share that month; 31 December when none is recorded.
func (h a1Head) approvedAt(d A1Data, r A1Row) time.Time {
	best, at := 0, time.Time{}
	for _, dv := range r.Divs() {
		m := a1LastMonth(d, dv)
		t, ok := h.approved[dv]
		if !ok {
			t = time.Time{}
		}
		if m > best || (m == best && t.After(at)) {
			best, at = m, t
		}
	}
	if at.IsZero() {
		return a1FixedApproval(d.Year)
	}
	return at
}

// zipTime is the mtime of the zip: the latest approval time of its subjects.
func (h a1Head) zipTime(d A1Data, subjects []A1Row) time.Time {
	t := a1FixedApproval(d.Year)
	for i, r := range subjects {
		if a := h.approvedAt(d, r); i == 0 || a.After(t) {
			t = a
		}
	}
	return t
}

// a1FixedApproval is the date used when no approval is recorded; never the wall clock.
func a1FixedApproval(year int) time.Time { return time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC) }

// a1DocHeader reads the company name, the approval time of the last month of every division of the subjects and the ACTIVE
// slip password policy valid at each approval time of the subjects (T234 (a), D-127 (3)(4)).
func a1DocHeader(ctx context.Context, tx *sql.Tx, d A1Data, subjects []A1Row) (a1Head, error) {
	h := a1Head{approved: map[string]time.Time{}, policy: map[time.Time]string{}}
	if err := tx.QueryRowContext(ctx, `SELECT pco_name FROM payroll.pyr_company WHERE pco_company_id = $1`, d.CompanyID).Scan(&h.company); err != nil {
		return a1Head{}, fmt.Errorf("read company: %w", err)
	}
	for _, r := range subjects {
		for _, dv := range r.Divs() {
			if _, done := h.approved[dv]; done {
				continue
			}
			at, err := a1ApprovedAt(ctx, tx, d, dv)
			if err != nil {
				return a1Head{}, err
			}
			h.approved[dv] = at
		}
	}
	for _, r := range subjects {
		at := h.approvedAt(d, r)
		if _, ok := h.policy[at]; ok {
			continue
		}
		code, err := a1PolicyAt(ctx, tx, d.CompanyID, at)
		if err != nil {
			return a1Head{}, err
		}
		h.policy[at] = code
	}
	return h, nil
}

// a1ApprovedAt is the approval time of the last month of the division in the year; zero when none is recorded.
func a1ApprovedAt(ctx context.Context, tx *sql.Tx, d A1Data, div string) (time.Time, error) {
	var ap sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT approved_at FROM payroll.pyr_period
WHERE pp_company_id = $1 AND pp_yymm = $2 AND pp_division = $3`, d.CompanyID, a1LastMonth(d, div), div).Scan(&ap)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read period: %w", err)
	}
	if !ap.Valid {
		return time.Time{}, nil
	}
	return ap.Time.UTC(), nil
}

// a1PolicyAt is the code of the ACTIVE slip password policy valid at the given time.
func a1PolicyAt(ctx context.Context, tx *sql.Tx, companyID int16, at time.Time) (string, error) {
	var code string
	err := tx.QueryRowContext(ctx, `SELECT pspp_policy_code FROM payroll.pyr_slip_password_policy
WHERE pspp_company_id = $1 AND pspp_status = 'ACTIVE' AND pspp_valid_from <= $2::date
ORDER BY pspp_valid_from DESC LIMIT 1`, companyID, at).Scan(&code)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("tidak ada kebijakan password slip ACTIVE")
	}
	if err != nil {
		return "", fmt.Errorf("read policy: %w", err)
	}
	return code, nil
}

// a1LastMonth is the last period of the year of the division (December when it is not a division of the year).
func a1LastMonth(d A1Data, div string) int {
	if m, ok := d.LastMonths[div]; ok {
		return m
	}
	return d.Year*100 + 12
}
