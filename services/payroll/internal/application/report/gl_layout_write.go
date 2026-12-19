package report

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// GL export layout edit (D-116 (5), T209). pyr_gl_export_layout stays without INSERT/UPDATE/DELETE for payroll_app; the
// only write path is the SECURITY DEFINER function payroll.fn_update_gl_export_layout (replaces all 13 rows of the
// journal type in one transaction). One audit row with the layout before and after; saving the same layout again is a
// no-op (no write, no audit row). Validation here is the first layer (INVALID_ARGUMENT), the function the second.

const (
	glLayoutEntity    = "pyr_gl_export_layout"
	glLayoutAction    = "UPDATE"
	glLayoutMaxHeader = 60
	glLayoutErrCode   = "22023" // invalid_parameter_value, raised by fn_update_gl_export_layout
)

// ValidateEdit checks an edit: journal_type GAJI (the only one used), exactly the 13 keys once each, header 1..60 chars.
// Unlike Validate (GL_LAYOUT_INVALID of the stored layout) a violation here is a caller mistake: VALIDATION.
func (l GLLayout) ValidateEdit(journalType string) error {
	if journalType != journalGaji {
		return glValidation("journal_type", "journal_type harus GAJI")
	}
	if len(l) != len(glFieldKeys) {
		return glValidation("columns", fmt.Sprintf("layout harus %d kolom, dikirim %d", len(glFieldKeys), len(l)))
	}
	known := make(map[string]bool, len(glFieldKeys))
	for _, k := range glFieldKeys {
		known[k] = false
	}
	for i, c := range l {
		seen, ok := known[c.Key]
		switch {
		case !ok:
			return glValidation("columns", fmt.Sprintf("kolom %d: field_key %q tidak dikenal", i+1, c.Key))
		case seen:
			return glValidation("columns", fmt.Sprintf("kolom %d: field_key %q ganda", i+1, c.Key))
		}
		known[c.Key] = true
		h := strings.TrimSpace(c.Header)
		if n := utf8.RuneCountInString(h); n < 1 || n > glLayoutMaxHeader {
			return glValidation("columns", fmt.Sprintf("kolom %d: header harus 1..%d karakter", i+1, glLayoutMaxHeader))
		}
		if strings.IndexFunc(h, unicode.IsControl) >= 0 {
			return glValidation("columns", fmt.Sprintf("kolom %d: header tidak boleh memuat karakter kontrol", i+1))
		}
		// Formula injection (CSV/xlsx): the header is the first row cell of the file an accountant opens in Excel. None of
		// the 13 default headers starts with one of these, so nothing legitimate is refused.
		if strings.ContainsRune("=+-@", rune(h[0])) {
			return glValidation("columns", fmt.Sprintf("kolom %d: header tidak boleh diawali = + - atau @", i+1))
		}
	}
	return nil
}

// GetGLExportLayout returns the layout of a journal type in position order.
func (s *Service) GetGLExportLayout(ctx context.Context, journalType string) (out GLLayout, err error) {
	if journalType != journalGaji {
		return nil, glValidation("journal_type", "journal_type harus GAJI")
	}
	if _, ok := scope.FromContext(ctx); !ok {
		return nil, scope.ErrNoIdentity
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		var e error
		out, e = loadGLLayout(ctx, tx)
		return e
	})
	return out, err
}

func sameLayout(a, b GLLayout) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// UpdateGLExportLayout replaces the layout of a journal type with cols (list order = position order) and returns the
// stored layout. The caller must hold a scope (the audit row is written under its first company).
func (s *Service) UpdateGLExportLayout(ctx context.Context, journalType string, cols GLLayout, ip string) (out GLLayout, err error) {
	if err = cols.ValidateEdit(journalType); err != nil {
		return nil, err
	}
	id, ok := scope.FromContext(ctx)
	if !ok || id.UserID == "" {
		return nil, ErrNoActor
	}
	// The layout is global (no company column), like the FX rate (T133, D-98 (5)): the audit row goes under the first
	// company of the caller's scope (glAuditCompany), the same rule as UpsertFxRate.
	auditCo, err := glAuditCompany(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(cols))
	heads := make([]string, len(cols))
	for i, c := range cols {
		keys[i], heads[i] = c.Key, strings.TrimSpace(c.Header)
	}
	err = s.DB.ScopedTx(ctx, func(tx *sql.Tx) error {
		// Same lock key as fn_update_gl_export_layout, taken BEFORE reading "before": concurrent saves are serialized, so
		// the no-op check and the audit before/after always see the previous save (the function re-takes it: no-op).
		if _, e := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('payroll.gl_export_layout'), hashtext($1))`, journalType); e != nil {
			return fmt.Errorf("lock gl export layout: %w", e)
		}
		before, e := loadGLLayoutForUpdate(ctx, tx, journalType)
		if e != nil {
			return e
		}
		want := make(GLLayout, len(keys))
		for i := range keys {
			want[i] = GLLayoutCol{Key: keys[i], Header: heads[i]}
		}
		if sameLayout(before, want) {
			out = before
			return nil
		}
		if _, e = tx.ExecContext(ctx, `SELECT payroll.fn_update_gl_export_layout($1, $2::text[], $3::text[])`,
			journalType, textArray(keys), textArray(heads)); e != nil {
			return glLayoutErr(e)
		}
		after, e := loadGLLayout(ctx, tx)
		if e != nil {
			return e
		}
		out = after
		ent := audit.Entry{CompanyID: auditCo, Action: glLayoutAction, Entity: glLayoutEntity, EntityKey: journalType,
			Before: glLayoutAudit(before), After: glLayoutAudit(after), IP: ip}
		if e = s.Audit.Write(ctx, tx, ent); e != nil {
			return fmt.Errorf("audit gl export layout: %w", e)
		}
		return nil
	})
	return out, err
}

// loadGLLayoutForUpdate reads the current layout; an empty or broken table (DBA edit gone wrong) is no reason to refuse
// the repair, so it is returned as is (possibly empty) without validation.
func loadGLLayoutForUpdate(ctx context.Context, tx *sql.Tx, journalType string) (GLLayout, error) {
	rows, err := tx.QueryContext(ctx, glLayoutSQL, journalType)
	if err != nil {
		return nil, fmt.Errorf("read gl layout: %w", err)
	}
	defer closeRows(rows)
	var l GLLayout
	for rows.Next() {
		var c GLLayoutCol
		if err := rows.Scan(&c.Key, &c.Header); err != nil {
			return nil, fmt.Errorf("scan gl layout: %w", err)
		}
		l = append(l, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read gl layout: %w", err)
	}
	return l, nil
}

// glLayoutAudit is the layout as an audit payload (headers are labels, not PII). The keys are specific names because the
// audit allowlist is global (mask.go); generic names such as "position" or "header" are deliberately not allowlisted.
func glLayoutAudit(l GLLayout) []map[string]any {
	out := make([]map[string]any, len(l))
	for i, c := range l {
		out[i] = map[string]any{"layout_pos": i + 1, "layout_key": c.Key, "layout_header": c.Header}
	}
	return out
}

// glLayoutErr maps a validation error raised by the function (22023) to VALIDATION.
func glLayoutErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == glLayoutErrCode {
		return glValidation("columns", pe.Message)
	}
	return fmt.Errorf("update gl export layout: %w", err)
}
