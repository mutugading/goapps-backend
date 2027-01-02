package glsetup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/audit"
)

// guardPeriod refuses an effective period that is not after every APPROVED/CLOSED period of the division.
func guardPeriod(ctx context.Context, tx *sql.Tx, company int16, division string, effective int) error {
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT max(pp_yymm) FROM payroll.pyr_period
WHERE pp_company_id = $1 AND pp_division = $2 AND pp_status IN ('APPROVED', 'CLOSED')`, company, division).Scan(&last); err != nil {
		return fmt.Errorf("read period: %w", err)
	}
	if last.Valid && int64(effective) <= last.Int64 {
		return apperr.New(apperr.CodeBusinessRule, fmt.Sprintf("periode efektif %d harus sesudah periode APPROVED/CLOSED terakhir %d", effective, last.Int64),
			map[string]string{"effective": fmt.Sprint(effective), "last_final": fmt.Sprint(last.Int64)})
	}
	return nil
}

// Propose records a PENDING change after checking it against the current setup. It writes pyr_gl_setup_change and the
// audit row only; pyr_gl_setup is untouched until another user approves.
func (s *Service) Propose(ctx context.Context, p Proposal) (int64, error) {
	return s.ProposeChecked(ctx, p, "", nil)
}

// CheckFunc is an extra rule of a caller (the F2 API, T256), run inside the proposal transaction after the checks of
// Propose; cur is the version active at the effective period (nil = none).
type CheckFunc func(ctx context.Context, tx *sql.Tx, cur *Line) error

// ProposeChecked is Propose with the caller IP in the audit row and an optional extra check in the same transaction.
func (s *Service) ProposeChecked(ctx context.Context, p Proposal, ip string, check CheckFunc) (int64, error) {
	if err := p.Validate(); err != nil {
		return 0, err
	}
	who, err := actor(ctx)
	if err != nil {
		return 0, err
	}
	if err := inScope(ctx, p.CompanyID, p.Key.Division); err != nil {
		return 0, err
	}
	var id int64
	err = s.db.ScopedTx(ctx, func(tx *sql.Tx) error {
		if err := guardPeriod(ctx, tx, p.CompanyID, p.Key.Division, p.Effective); err != nil {
			return err
		}
		if err := checkGroup(ctx, tx, p); err != nil {
			return err
		}
		cur, err := checkTarget(ctx, tx, p)
		if err != nil {
			return err
		}
		if check != nil {
			if err := check(ctx, tx, cur); err != nil {
				return err
			}
		}
		sysid, err := componentSysid(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
INSERT INTO payroll.pyr_gl_setup_change (pgc_company_id, pgc_division, pgc_action, pgc_journal_type, pgc_gl_group, pgc_cost_group,
  pgc_component_sysid, pgc_line_kind, pgc_account_main, pgc_account_sub, pgc_sub_from_employee, pgc_drcr, pgc_description,
  pgc_effective_yymm, pgc_reason, pgc_requested_by)
VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,NULLIF($9,''),NULLIF($10,''),$11,NULLIF($12,''),NULLIF($13,''),$14,$15,$16) RETURNING pgc_id`,
			p.CompanyID, p.Key.Division, p.Action, p.Key.Journal, p.Key.Group, p.Key.CostGroup, sysid, p.Key.Kind,
			p.Account.Main, p.Account.Sub, p.Account.SubFromEmployee, p.Account.DrCr, p.Account.Description, p.Effective, p.Reason, who).Scan(&id); err != nil {
			return fmt.Errorf("insert change: %w", err)
		}
		return s.audit.Write(ctx, tx, audit.Entry{CompanyID: p.CompanyID, Division: p.Key.Division, Action: ActionPropose,
			Entity: entityName, EntityKey: keyText(p.Key), Before: lineAudit(cur), IP: ip,
			After: map[string]any{"change_id": id, "aksi": p.Action, "efektif": p.Effective, "alasan": p.Reason, "baru": accountAudit(p.Account)}})
	})
	return id, err
}

// checkGroup refuses an UPSERT whose gl_group is not mapped in pyr_gl_group_map for the division: a typo would otherwise
// create an orphan setup row that no employee ever resolves to (T247). DISABLE needs no check, checkTarget already requires
// an existing row.
func checkGroup(ctx context.Context, tx *sql.Tx, p Proposal) error {
	if p.Action != ActUpsert {
		return nil
	}
	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM payroll.pyr_gl_group_map
WHERE pggm_company_id = $1 AND pggm_division = $2 AND pggm_gl_group = $3)`, p.CompanyID, p.Key.Division, p.Key.Group).Scan(&known); err != nil {
		return fmt.Errorf("read gl group map: %w", err)
	}
	if !known {
		return invalid("group", fmt.Sprintf("group %q tidak ada di pyr_gl_group_map divisi %s (salah ketik?)", p.Key.Group, p.Key.Division))
	}
	return nil
}

func componentSysid(ctx context.Context, tx *sql.Tx, p Proposal) (any, error) {
	if p.Key.Kind != KindComponent {
		return nil, nil //nolint:nilnil // PAYABLE lines have no component
	}
	var sysid int64
	err := tx.QueryRowContext(ctx, `SELECT pc_sysid FROM payroll.pyr_component WHERE pc_company_id = $1 AND pc_code = $2`,
		p.CompanyID, p.Key.ComponentCode).Scan(&sysid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalid("component", "komponen "+p.Key.ComponentCode+" tidak ada")
	}
	if err != nil {
		return nil, fmt.Errorf("read component: %w", err)
	}
	return sysid, nil
}

// checkTarget validates the proposal against the versions of its key and returns the active version (nil = none).
func checkTarget(ctx context.Context, tx *sql.Tx, p Proposal) (*Line, error) {
	cur, later, err := activeLine(ctx, tx, p.CompanyID, p.Key, p.Effective)
	if err != nil {
		return nil, err
	}
	switch {
	case later:
		return cur, apperr.New(apperr.CodeConflict, "sudah ada versi baris ini dengan periode efektif lebih baru", nil)
	case p.Action == ActDisable && cur == nil:
		return cur, apperr.New(apperr.CodeNotFound, "tidak ada baris setup aktif untuk dinonaktifkan pada periode itu", nil)
	case p.Action == ActDisable && cur.ValidFrom >= p.Effective:
		return cur, apperr.New(apperr.CodeBusinessRule, "periode efektif harus sesudah awal berlaku versi aktif", nil)
	}
	return cur, nil
}

// accountAudit returns the account fields with flat, allowlisted audit keys (internal/infrastructure/audit/mask.go).
func accountAudit(a Account) map[string]any {
	return map[string]any{"akun_main": a.Main, "akun_sub": a.Sub, "drcr": a.DrCr, "deskripsi": a.Description, "sub_dari_karyawan": a.SubFromEmployee}
}

func lineAudit(l *Line) any {
	if l == nil {
		return nil
	}
	return map[string]any{"id": l.ID, "berlaku_dari": l.ValidFrom, "lama": accountAudit(l.Account)}
}
