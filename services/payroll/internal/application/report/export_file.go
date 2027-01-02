package report

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// File is one finished workbook: the bytes are only handed out after the audit row committed (T030d).
type File struct {
	Name    string
	Content []byte
	Rows    int
	// Skipped is the number of rows left out of the file (BANK: employees failing the pre-check) or flagged
	// (RECO: components without a GL setup); the CLI lists them in a separate workbook.
	Skipped int
	// SkippedNoHead is the number of NIKs left out because they have detail lines but no head row (D-70); a count
	// only, kept apart from Skipped because that one means something else per kind.
	SkippedNoHead int
	// Mismatch is the number of NIKs of a PPh document download (PPH_MONTHLY, PPH_DEC_SETTLE) left out because the PPh
	// remark could not be parsed or failed the cross check against P1 (D-93 (1)); the API adds it to the skipped count.
	Mismatch int
	// Rejected lists the BANK employees counted in Skipped, with the pre-check reasons (D-117): NIK, name, reason only,
	// never an account number or amount. Nil for the other kinds.
	Rejected []BankIssue
}

// NewBankText builds the company part of the cover/title text of the bank file from the report configuration and the
// transfer date; the division part (branch, escrow account, signers) is merged in by WithDivision from the
// pyr_report_division row the export read (D-121 (2)). The CLI and the API share it so both produce the same workbook.
func NewBankText(rc config.ReportConfig, transferDate time.Time) BankText {
	return BankText{Letterhead: rc.Letterhead, CompanyName: rc.CompanyName, FeePerTransfer: rc.TransferFee,
		TransferDate: transferDate, PeriodDate: transferDate}
}

// RecoFile builds the F-2 reconciliation workbook in memory (same ExportReco + WriteReco as `cmd/report reco`).
func (s *Service) RecoFile(ctx context.Context, q Query, key string) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fileName("reco", q)}
	err := s.ExportReco(ctx, q, key, func(d RecoData) (int, error) {
		n, err := WriteReco(d, &buf)
		f.Rows, f.Skipped, f.SkippedNoHead = n, len(PreChecks(d.Rows)), d.SkippedNoHead
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// OvertimeFile builds the standalone overtime workbook (SALARY003, D-87 (5)) in memory, optionally for one dept. A
// period or dept without overtime is ErrNoRows (nothing is audited).
func (s *Service) OvertimeFile(ctx context.Context, q Query, dept string) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fileName("overtime", q)}
	err := s.ExportOvertime(ctx, q, dept, func(d OvertimeData) (int, error) {
		n, err := WriteOvertime(d, &buf)
		f.Rows = n
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// SalaryReconFile builds the SALARY005 master reconciliation workbook (D-87 (3)) in memory: the fixed-income components
// of yymmBefore and q.YYMM compared per NIK. Both periods need an ACTIVE run (ErrNoRun); a yymmBefore that is 0 or not
// before q.YYMM is ErrReconBefore.
func (s *Service) SalaryReconFile(ctx context.Context, q Query, yymmBefore int) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fileName(fmt.Sprintf("salary_recon_%d", yymmBefore), q)}
	err := s.ExportSalaryRecon(ctx, q, yymmBefore, func(d ReconData) (int, error) {
		n, err := WriteSalaryRecon(d, &buf)
		f.Rows = n
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// PPHAnnualFile builds the PPHSLIP01 workbook `pph_annual_<division>_<year>.xlsx` in memory (D-92 (3)). A year without
// a CLOSED month is ErrNoRun.
func (s *Service) PPHAnnualFile(ctx context.Context, q Query) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fileName("pph_annual", Query{Division: q.Division, YYMM: q.YYMM / 100})}
	err := s.ExportPPHAnnual(ctx, q, func(d PPHAnnualData) (int, error) {
		n, err := WritePPHAnnual(d, &buf)
		f.Rows, f.SkippedNoHead = n, d.SkippedNoHead
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// TextLoader returns the company part of the bank cover/title text for a transfer date. It runs only after the period
// check, so a missing PAYROLL_REPORT_* setting never hides a period error (and nothing is audited when it fails). The
// division part comes from pyr_report_division (BankData.Division, D-121 (2)).
type TextLoader func(transferDate time.Time) (BankText, error)

// BankFile builds the F-1 Mandiri workbook in memory (same ExportBank + WriteBank as `cmd/report bank`). Employees
// failing the pre-check are not written: they are counted in Skipped and listed in Rejected (NIK order, D-117). A
// period without a single payable row is ErrNoPayableRows and nothing is audited.
func (s *Service) BankFile(ctx context.Context, q Query, key, bank string, transferDate time.Time, load TextLoader) (File, error) {
	var buf bytes.Buffer
	f := File{Name: fileName("bank", q)}
	q.Extra = map[string]any{"transfer_date": transferDate.Format("2006-01-02")}
	err := s.ExportBank(ctx, q, key, bank, func(d BankData) (int, error) {
		f.Skipped, f.SkippedNoHead, f.Rejected = len(d.Issues), d.SkippedNoHead, d.Issues
		text, err := load(transferDate)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrBankConfig, err)
		}
		n, err := WriteBank(d, text.WithDivision(d.Division), &buf)
		f.Rows = n
		return n, err
	})
	if err != nil {
		return File{}, err
	}
	f.Content = buf.Bytes()
	return f, nil
}

// maxSlipZip is the largest slip zip handed out by the API (the gRPC limit is 100 MB, D-92 (6b)).
const maxSlipZip = 90 << 20

// ErrTooLarge is returned when the slip zip of a division would exceed maxSlipZip (D-92 (6b)).
var ErrTooLarge = errors.New("report: zip slip melebihi batas unduh, gunakan CLI cmd/report slip")

// ErrNoBirthDate is returned when the single slip asked for has no birth date, so no password can be derived (the
// message names no NIK).
var ErrNoBirthDate = errors.New("report: tanggal lahir kosong, slip tidak dapat dienkripsi")

// ErrPasswordPolicy is returned when the ACTIVE slip password policy of the company is not implemented (pdf.ErrPolicy). The
// message names neither the policy code nor a NIK (T231 (f)).
var ErrPasswordPolicy = errors.New("report: kebijakan password dokumen company ini belum didukung; hubungi admin payroll")

// docPassword derives the PDF password like pdf.Password, but turns pdf.ErrPolicy into ErrPasswordPolicy (no policy code);
// pdf.ErrNoBirthDate passes through. Used by the slip, PPh and A1 documents.
func docPassword(policy string, dob *time.Time) (string, error) {
	pw, err := pdf.Password(policy, dob)
	if errors.Is(err, pdf.ErrPolicy) {
		return "", ErrPasswordPolicy
	}
	return pw, err
}

// SlipFile builds the payslip download of one APPROVED/CLOSED ENGINE run in memory (D-92 (2)): cfg.OnlyNIK set = that
// NIK's PDF `<yymm>G<nik>.pdf`; empty = a zip `slip_<division>_<yymm>.zip` with one PDF per NIK, in NIK order. Every PDF
// is AES-256 encrypted with the DOB password of its NIK; the plain PDF never leaves this function. NIKs without a birth
// date are left out of the zip and counted in Skipped. The audit row (jenis=payslip) holds counts and flags only. The zip
// layout is deterministic (order, names, store method, mtime = approval time); the PDF bytes are not, because every
// encryption draws a random IV and owner password.
func (s *Service) SlipFile(ctx context.Context, q Query, cfg SlipConfig) (File, error) {
	cfg.PIIKey = strings.TrimSpace(cfg.PIIKey)
	if cfg.PIIKey == "" {
		return File{}, ErrNoPIIKey
	}
	q.AllowOpen, q.AllowLegacy = false, false // ENGINE and APPROVED/CLOSED only, whatever the caller set
	var (
		f       File
		src     *SlipSource
		reused  int
		pending []PendingCopy
	)
	// Read and render in one REPEATABLE READ snapshot; no write there, so concurrent downloads/sends of the same run
	// cannot fail it with 40001 (retain_pdf copies are inserted afterwards, T211 review).
	err := s.DB.ScopedTxOpts(ctx, run.SnapshotTx, func(tx *sql.Tx) error {
		f, reused, pending = File{}, 0, nil // the tx may be retried
		var err error
		if src, err = LoadSlipSource(ctx, tx, q, cfg); err != nil {
			return err
		}
		f, reused, pending, err = src.slipFile(ctx, tx, q, cfg.OnlyNIK)
		return err
	})
	if err != nil {
		return File{}, err
	}
	// Keep the fresh copies (best effort, savepoint) and write the audit row in one READ COMMITTED transaction; the
	// bytes are handed out only after the audit row committed.
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		stored := src.StoreCopiesTx(ctx, tx, pending)
		return s.writeAudit(ctx, tx, q, "payslip", f.Rows, map[string]any{keyPeriodStatus: src.d.Status,
			"skipped": f.Skipped, keyNIKFilter: cfg.OnlyNIK != "", "retain_pdf": src.RetainOn(), "salinan": reused, "disimpan": stored})
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// slipFile builds the download; reused counts the PDFs taken from the retain_pdf copy (D-116 (6)), pending are the
// fresh renders to keep.
func (s *SlipSource) slipFile(ctx context.Context, tx *sql.Tx, q Query, only string) (f File, reused int, pending []PendingCopy, err error) {
	if only != "" {
		return s.oneSlip(ctx, tx, q, only)
	}
	return s.slipZip(ctx, tx, q)
}

// oneSlip is the encrypted PDF of a single NIK: unknown NIK = ErrNoRows, no birth date = ErrNoBirthDate (no NIK in the text).
func (s *SlipSource) oneSlip(ctx context.Context, tx *sql.Tx, q Query, nik string) (File, int, []PendingCopy, error) {
	if _, ok := s.idx[nik]; !ok {
		return File{}, 0, nil, fmt.Errorf("%w: NIK tidak ada di run", ErrNoRows)
	}
	name, err := slipPath("", q.YYMM, nik)
	if err != nil {
		return File{}, 0, nil, err
	}
	enc, reused, pending, err := s.renderRetained(ctx, tx, nik, PeriodName(q.YYMM))
	if errors.Is(err, pdf.ErrNoBirthDate) {
		return File{}, 0, nil, ErrNoBirthDate
	}
	if err != nil {
		return File{}, 0, nil, err
	}
	return File{Name: name, Content: enc, Rows: 1}, boolInt(reused), pending, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *SlipSource) slipZip(ctx context.Context, tx *sql.Tx, q Query) (File, int, []PendingCopy, error) {
	period := PeriodName(q.YYMM)
	zf := newZipFiles(s.approvedAt, maxSlipZip)
	f := File{Name: fileNameExt("slip", q, "zip")}
	reused := 0
	var pending []PendingCopy
	for _, nik := range s.NIKs() {
		enc, hit, p, err := s.renderRetained(ctx, tx, nik, period)
		if errors.Is(err, pdf.ErrNoBirthDate) {
			f.Skipped++
			continue
		}
		if err != nil {
			return File{}, 0, nil, err
		}
		reused += boolInt(hit)
		pending = append(pending, p...)
		name, err := slipPath("", q.YYMM, nik)
		if err != nil {
			return File{}, 0, nil, err
		}
		if err := zf.add(name, enc); err != nil {
			return File{}, 0, nil, err
		}
		f.Rows++
	}
	if f.Rows == 0 {
		return File{}, 0, nil, fmt.Errorf("%w: tidak ada slip (tanpa tanggal lahir: %d)", ErrNoRows, f.Skipped)
	}
	var err error
	if f.Content, err = zf.finish(); err != nil {
		return File{}, 0, nil, err
	}
	return f, reused, pending, nil
}

// zipFiles builds the download zip shared by the slip and the PPh documents: store method (the PDFs are already
// encrypted), entries in the order added, mtime fixed by the caller (= approval time), so the layout is deterministic.
// It refuses to grow past limit bytes (ErrTooLarge).
type zipFiles struct {
	buf      bytes.Buffer
	zw       *zip.Writer
	modified time.Time
	limit    int
	total    int
}

func newZipFiles(modified time.Time, limit int) *zipFiles {
	z := &zipFiles{modified: modified, limit: limit}
	z.zw = zip.NewWriter(&z.buf)
	return z
}

func (z *zipFiles) add(name string, content []byte) error {
	if z.total += len(content); z.total > z.limit {
		return ErrTooLarge
	}
	w, err := z.zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: z.modified})
	if err != nil {
		return err
	}
	_, err = w.Write(content)
	return err
}

// finish closes the archive; the container itself (headers included) counts against the limit too.
func (z *zipFiles) finish() ([]byte, error) {
	if err := z.zw.Close(); err != nil {
		return nil, err
	}
	if z.buf.Len() > z.limit {
		return nil, ErrTooLarge
	}
	return z.buf.Bytes(), nil
}

// fileName is <kind>_<division>_<yymm>.xlsx with the division reduced to [A-Za-z0-9_-] (it ends up in a header).
func fileName(kind string, q Query) string { return fileNameExt(kind, q, "xlsx") }

func fileNameExt(kind string, q Query, ext string) string {
	div := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, q.Division)
	return fmt.Sprintf("%s_%s_%d.%s", kind, div, q.YYMM, ext)
}
