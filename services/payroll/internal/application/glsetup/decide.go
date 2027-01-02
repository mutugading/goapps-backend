package glsetup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Approve applies a PENDING change. The approver must differ from the requester (4-eyes).
func (s *Service) Approve(ctx context.Context, company int16, division string, id int64, note string) error {
	return s.decide(ctx, company, strings.ToUpper(division), id, note, true)
}

// Reject closes a PENDING change without applying it. The requester may withdraw their own proposal.
func (s *Service) Reject(ctx context.Context, company int16, division string, id int64, note string) error {
	if strings.TrimSpace(note) == "" {
		return invalid("note", "catatan penolakan wajib")
	}
	return s.decide(ctx, company, strings.ToUpper(division), id, note, false)
}

func (s *Service) decide(ctx context.Context, company int16, division string, id int64, note string, approve bool) error {
	if _, err := actor(ctx); err != nil {
		return err
	}
	if err := inScope(ctx, company, division); err != nil {
		return err
	}
	// 4-eyes, periode final, penerapan versi, dan audit dikerjakan payroll.fn_gl_setup_decide (SECURITY DEFINER, 20261217100100):
	// app tidak punya DML langsung ke pyr_gl_setup, jadi jalan ini satu-satunya.
	return s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT payroll.fn_gl_setup_decide($1, $2, $3)`, id, approve, note); err != nil {
			return mapDecideErr(err, id)
		}
		return nil
	})
}

// mapDecideErr translates the SQLSTATE of fn_gl_setup_decide.
func mapDecideErr(err error, id int64) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return fmt.Errorf("decide change %d: %w", id, err)
	}
	switch pe.Code {
	case "P0002":
		return apperr.New(apperr.CodeNotFound, fmt.Sprintf("pengajuan %d tidak ada (atau di luar scope)", id), nil)
	case "42501":
		return apperr.New(apperr.CodePermissionDenied, "4-eyes: pengaju tidak boleh menyetujui pengajuannya sendiri", nil)
	case "P0001":
		code := apperr.CodeBusinessRule
		if strings.Contains(pe.Message, "sudah ") && strings.Contains(pe.Message, "pengajuan") {
			code = apperr.CodeConflict
		}
		return apperr.New(code, strings.TrimPrefix(pe.Message, "gl setup: "), nil)
	case "22023":
		return apperr.New(apperr.CodeValidation, strings.TrimPrefix(pe.Message, "gl setup: "), nil)
	}
	return fmt.Errorf("decide change %d: %w", id, err)
}
