package postgres_test

// Shade-wide auto-relink (mb-spin-auto-relink T2): runs inside FgGoldenSuite (shared fixtures).

import (
	"github.com/mutugading/goapps-backend/services/finance/internal/application/mbsourceautofill"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbsource"
	"github.com/mutugading/goapps-backend/services/finance/internal/infrastructure/postgres"
)

// TestRelinkShades_D1 covers: manual pick overwritten (D1), empty product filled, locked and
// other-shade products untouched, NONE keeps the value, deactivated FG spin -> shade fallback.
func (s *FgGoldenSuite) TestRelinkShades_D1() {
	f := s.fgFixture()
	p := fgGoldenPrefix
	none := s.product("NONE", "DTY", p+"nm", false)
	for _, pid := range []int64{f.manual, f.lock, none, f.mel} {
		_, err := s.db.ExecContext(s.ctx, `INSERT INTO cost_product_parameter (cpp_product_sys_id, cpp_param_id, cpp_value_text,
			cpp_filled_by, cpp_created_by) VALUES ($1, $2, 'MANUAL-PICK', 'user', 'user')`, pid, s.paramID(mbsource.ParamSPCode))
		s.Require().NoError(err)
	}
	store := postgres.NewMBSourceAutoFillStore(s.db)
	ls := s.linkService().WithShadeRelink(store, nil)

	out, err := ls.RelinkShades(s.ctx, []string{" " + p + "s1 ", p + "NM"}, "relinker")
	s.Require().NoError(err)
	// S1: POY, DTY, MELB, MANUAL (LOCK excluded); NM: NONE.
	s.Require().Equal(mbsourceautofill.RelinkOutcome{Considered: 5, Relinked: 4, None: 1}, out)
	for _, pid := range []int64{f.manual, f.dty, f.poy} {
		txt, sid, by := s.mbCode(pid)
		s.Require().Equal(p+"FG-POY", txt, "product %d", pid)
		s.Require().Equal(f.fgPoy, sid.UUID)
		s.Require().Equal(mbsource.FilledByAutoRelink, by)
	}
	for _, pid := range []int64{f.lock, none, f.mel} {
		txt, _, by := s.mbCode(pid)
		s.Require().Equal("MANUAL-PICK", txt, "product %d untouched", pid)
		s.Require().Equal("user", by)
	}

	again, err := ls.RelinkShades(s.ctx, []string{p + "S1"}, "relinker")
	s.Require().NoError(err)
	s.Require().Equal(4, again.Unchanged, "idempotent")

	_, err = s.db.ExecContext(s.ctx, `UPDATE mst_mb_spin SET mbs_is_active = FALSE WHERE mbs_id = $1`, f.fgPoy)
	s.Require().NoError(err)
	_, err = ls.RelinkShades(s.ctx, []string{p + "S1"}, "relinker")
	s.Require().NoError(err)
	txt, sid, _ := s.mbCode(f.dty)
	s.Require().Equal(p+"LEGACY", txt, "inactive FG spin -> shade-only fallback")
	s.Require().Equal(f.legacy, sid.UUID)

	shades, err := store.HeadSpinShades(s.ctx, s.headID)
	s.Require().NoError(err)
	s.Require().Contains(shades, mbsource.NormalizeShade(p+"S1"))
}
