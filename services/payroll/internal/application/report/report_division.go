package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Bank report text per division (D-121, T216). pyr_report_division holds, per (company, division), the Mandiri branch,
// the escrow (company) account and the two signers of the BANK cover letter. The BANK export (CLI and API) reads the row
// of the run's division inside its own transaction and fails with ErrBankConfig when it is missing: no fallback to the
// environment or to another division (D-121 (2)). Writes are an upsert with one audit row (before/after) per effective
// change; the same values again are a no-op. RLS scopes the rows per company:division like the division itself.

const (
	rdEntity       = "pyr_report_division"
	rdActCreate    = "CREATE"
	rdActUpdate    = "UPDATE"
	rdMaxText      = 100
	rdMaxEscrow    = 40
	rdMaxDivision  = 30
	pgFKViolation  = "23503"
	rdDivisionFKey = "fk_pyr_report_division_div"
)

// DivisionText is one pyr_report_division row: the bank text of a division.
type DivisionText struct {
	CompanyID     int16
	Division      string
	BankBranch    string
	EscrowAccount string
	Signer1Name   string
	Signer1Title  string
	Signer2Name   string
	Signer2Title  string
	UpdatedBy     string    // last writer (created_by when never updated)
	UpdatedAt     time.Time // last write
}

// sameText reports whether the editable text of r and o is identical.
func (r DivisionText) sameText(o DivisionText) bool {
	return r.BankBranch == o.BankBranch && r.EscrowAccount == o.EscrowAccount && r.Signer1Name == o.Signer1Name &&
		r.Signer1Title == o.Signer1Title && r.Signer2Name == o.Signer2Name && r.Signer2Title == o.Signer2Title
}

// auditPayload is the row as audit before/after. The keys are specific (rd_*) because the audit allowlist is global
// (mask.go): generic names such as "account" or "signer" stay masked for every other entity. The escrow account is the
// company's account, not employee PII (D-121 (1)).
func (r DivisionText) auditPayload() map[string]any {
	return map[string]any{
		"rd_bank_branch": r.BankBranch, "rd_escrow_account": r.EscrowAccount,
		"rd_signer1_name": r.Signer1Name, "rd_signer1_title": r.Signer1Title,
		"rd_signer2_name": r.Signer2Name, "rd_signer2_title": r.Signer2Title,
	}
}

func rdValidation(field, msg string) error {
	return apperr.New(apperr.CodeValidation, msg, map[string]string{"field": field})
}

// normalize trims every text and checks it is present, within its length and free of control characters.
func (r DivisionText) normalize() (DivisionText, error) {
	if r.CompanyID <= 0 {
		return r, rdValidation("company_id", "company_id wajib diisi")
	}
	r.Division = strings.TrimSpace(r.Division)
	if r.Division == "" || utf8.RuneCountInString(r.Division) > rdMaxDivision {
		return r, rdValidation("division", fmt.Sprintf("division wajib diisi (maks %d karakter)", rdMaxDivision))
	}
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{
		{"bank_branch", &r.BankBranch, rdMaxText}, {"escrow_account", &r.EscrowAccount, rdMaxEscrow},
		{"signer1_name", &r.Signer1Name, rdMaxText}, {"signer1_title", &r.Signer1Title, rdMaxText},
		{"signer2_name", &r.Signer2Name, rdMaxText}, {"signer2_title", &r.Signer2Title, rdMaxText},
	} {
		*f.v = strings.TrimSpace(*f.v)
		if n := utf8.RuneCountInString(*f.v); n < 1 || n > f.max {
			return r, rdValidation(f.name, fmt.Sprintf("%s wajib diisi (1..%d karakter)", f.name, f.max))
		}
		if strings.IndexFunc(*f.v, unicode.IsControl) >= 0 {
			return r, rdValidation(f.name, f.name+" tidak boleh memuat karakter kontrol")
		}
	}
	return r, nil
}

const rdCols = `prd_company_id, prd_division, prd_bank_branch, prd_escrow_account, prd_signer1_name, prd_signer1_title,
  prd_signer2_name, prd_signer2_title, COALESCE(updated_by, created_by), COALESCE(updated_at, created_at)`

const (
	rdSelectOne       = `SELECT ` + rdCols + ` FROM payroll.pyr_report_division WHERE prd_company_id = $1 AND prd_division = $2`
	rdSelectOneLocked = rdSelectOne + ` FOR UPDATE OF pyr_report_division`
)

func scanReportDivision(row interface{ Scan(...any) error }) (r DivisionText, err error) {
	err = row.Scan(&r.CompanyID, &r.Division, &r.BankBranch, &r.EscrowAccount, &r.Signer1Name, &r.Signer1Title,
		&r.Signer2Name, &r.Signer2Title, &r.UpdatedBy, &r.UpdatedAt)
	return r, err
}

// getReportDivision reads the row of (company, division) as the caller sees it (RLS); ok is false when there is none.
func getReportDivision(ctx context.Context, tx *sql.Tx, companyID int16, division string, forUpdate bool) (r DivisionText, ok bool, err error) {
	q := rdSelectOne
	if forUpdate {
		q = rdSelectOneLocked
	}
	r, err = scanReportDivision(tx.QueryRowContext(ctx, q, companyID, division))
	if errors.Is(err, sql.ErrNoRows) {
		return DivisionText{}, false, nil
	}
	if err != nil {
		return DivisionText{}, false, fmt.Errorf("read report division: %w", err)
	}
	return r, true, nil
}

// LoadReportDivision reads the bank text of (company, division) inside the export transaction. A missing row is
// ErrBankConfig with a message telling the operator where to fill it in (D-121 (2)); the table CHECKs keep a stored row
// complete, so a present row is always usable.
func LoadReportDivision(ctx context.Context, tx *sql.Tx, companyID int16, division string) (DivisionText, error) {
	r, ok, err := getReportDivision(ctx, tx, companyID, division, false)
	if err != nil {
		return r, err
	}
	if !ok {
		return r, fmt.Errorf("%w: teks laporan bank divisi %s (company %d) belum diisi; isi di master company, bagian Laporan bank per divisi",
			ErrBankConfig, division, companyID)
	}
	return r, nil
}

// rdInCompany requires a scope on any division of the company.
func rdInCompany(ctx context.Context, companyID int16) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, "")
}

// rdInDivision requires company:division in the caller's scope.
func rdInDivision(ctx context.Context, companyID int16, division string) error {
	id, ok := scope.FromContext(ctx)
	if !ok {
		return scope.ErrNoIdentity
	}
	for _, sc := range id.Scopes {
		if sc.CompanyID() == companyID && sc.Division() == division {
			return nil
		}
	}
	return apperr.DivisionForbidden(companyID, division)
}

// ListReportDivisions returns the rows of the company for the divisions in the caller's scope (RLS), by division.
func (s *Service) ListReportDivisions(ctx context.Context, companyID int16) (out []DivisionText, err error) {
	if companyID <= 0 {
		return nil, rdValidation("company_id", "company_id wajib diisi")
	}
	if err = rdInCompany(ctx, companyID); err != nil {
		return nil, err
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		rows, e := tx.QueryContext(ctx, `SELECT `+rdCols+` FROM payroll.pyr_report_division WHERE prd_company_id = $1 ORDER BY prd_division`, companyID)
		if e != nil {
			return fmt.Errorf("list report divisions: %w", e)
		}
		defer closeRows(rows)
		for rows.Next() {
			r, e := scanReportDivision(rows)
			if e != nil {
				return fmt.Errorf("scan report division: %w", e)
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// UpsertReportDivision creates or replaces the row of (in.CompanyID, in.Division). The same text again is a no-op (no
// write, no audit row). The caller needs company:division in scope; a division unknown to the company is NOT_FOUND.
func (s *Service) UpsertReportDivision(ctx context.Context, in DivisionText, ip string) (out DivisionText, err error) {
	if in, err = in.normalize(); err != nil {
		return out, err
	}
	id, ok := scope.FromContext(ctx)
	if !ok || id.UserID == "" {
		return out, ErrNoActor
	}
	if err = rdInDivision(ctx, in.CompanyID, in.Division); err != nil {
		return out, err
	}
	key := strconv.Itoa(int(in.CompanyID)) + ":" + in.Division
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		// Serializes concurrent upserts of the same key, so the no-op check and the audit before/after see the previous save.
		if _, e := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.report_division'), hashtext($1))`, key); e != nil {
			return fmt.Errorf("lock report division: %w", e)
		}
		before, existed, e := getReportDivision(ctx, tx, in.CompanyID, in.Division, true)
		if e != nil {
			return e
		}
		if existed && before.sameText(in) {
			out = before
			return nil
		}
		action, q := rdActCreate, `INSERT INTO payroll.pyr_report_division (prd_company_id, prd_division, prd_bank_branch,
  prd_escrow_account, prd_signer1_name, prd_signer1_title, prd_signer2_name, prd_signer2_title, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+rdCols
		if existed {
			action, q = rdActUpdate, `UPDATE payroll.pyr_report_division SET prd_bank_branch = $3, prd_escrow_account = $4,
  prd_signer1_name = $5, prd_signer1_title = $6, prd_signer2_name = $7, prd_signer2_title = $8, updated_by = $9, updated_at = now()
WHERE prd_company_id = $1 AND prd_division = $2 RETURNING `+rdCols
		}
		after, e := scanReportDivision(tx.QueryRowContext(ctx, q, in.CompanyID, in.Division, in.BankBranch, in.EscrowAccount,
			in.Signer1Name, in.Signer1Title, in.Signer2Name, in.Signer2Title, id.UserID))
		if e != nil {
			return rdWriteErr(e, in)
		}
		out = after
		ent := audit.Entry{CompanyID: in.CompanyID, Division: in.Division, Action: action, Entity: rdEntity, EntityKey: key,
			After: after.auditPayload(), IP: ip}
		if existed {
			ent.Before = before.auditPayload()
		}
		if e = s.Audit.Write(ctx, tx, ent); e != nil {
			return fmt.Errorf("audit report division: %w", e)
		}
		return nil
	})
	return out, err
}

// rdWriteErr maps a division unknown to the company (FK) to NOT_FOUND.
func rdWriteErr(err error, in DivisionText) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == pgFKViolation && pe.ConstraintName == rdDivisionFKey {
		return apperr.New(apperr.CodeNotFound, "divisi tidak dikenal di company ini",
			map[string]string{"company_id": strconv.Itoa(int(in.CompanyID)), "division": in.Division})
	}
	return fmt.Errorf("write report division: %w", err)
}
