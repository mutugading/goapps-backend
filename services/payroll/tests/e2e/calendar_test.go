package e2e

import (
	"context"
	"strconv"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/calendar"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T207 (D-116 (1)(2)): holiday calendar RPCs against PG18 as payroll_app (RLS company scope, guard trigger
// fn_guard_holiday). Own years (2041, 2042) and company so the other tests keep their data.
const (
	permCalView   = "payroll.master.company.view"
	permCalUpdate = "payroll.master.company.update"
	calYYMM       = 204103 // period 2041-02-26 .. 2041-03-25
)

func calHandler() *grpcdelivery.RunHandler {
	w := auditinfra.NewWriter()
	return grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).
		WithCalendar(calendar.NewService(appDB, w).WithRules(run.NewService(appDB, nil, w)))
}

func calCleanup(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_period WHERE pp_company_id = 1 AND pp_yymm = ` + itoa(calYYMM),
			`DELETE FROM payroll.pyr_holiday WHERE phd_date >= '2041-01-01' AND phd_date < '2043-01-01'`,
			`DELETE FROM payroll.pyr_attd_days WHERE pad_company_id = 1 AND pad_yymm IN (204104, 204203)`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_holiday' AND pal_company_id = 1`,
			`DELETE FROM payroll.pyr_user_scope WHERE pus_user_id = 't207-jkt'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id = 1 AND pdr_code = 'JKT'`,
			`DELETE FROM payroll.pyr_rule_set WHERE prs_id IN (2071, 2072)`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v\n%s", err, q)
			}
		}
	})
}

func TestHoliday_CRUD(t *testing.T) {
	calCleanup(t)
	h := calHandler()
	rw := ctxFor(t, userRW, permCalView, permCalUpdate)
	viewOnly := ctxFor(t, userRW, permCalView)
	none := ctxFor(t, userRW)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	audits := func(action string) string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_holiday' AND pal_company_id = 1 AND pal_action = '`+action+`'`)
	}

	// Permissions: view lists, only update writes.
	if _, err := h.ListHolidays(none, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 2041}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("list without view: %v", err)
	}
	if _, err := h.CreateHoliday(viewOnly, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-01-01"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("create with view only: %v", err)
	}
	if _, err := h.UpdateHoliday(viewOnly, &payrollv1.UpdateHolidayRequest{Id: 1, Date: "2041-01-01"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("update with view only: %v", err)
	}
	if _, err := h.DeleteHoliday(viewOnly, &payrollv1.DeleteHolidayRequest{Id: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("delete with view only: %v", err)
	}

	// Create: status empty is stored as HOLIDAY, year follows the date.
	a, err := h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-01-01", Descr: "Tahun Baru"})
	if err != nil || a.GetData().GetStatus() != "HOLIDAY" || a.GetData().GetYear() != 2041 || a.GetData().GetDate() != "2041-01-01" || a.GetData().GetDescr() != "Tahun Baru" {
		t.Fatalf("create: %v %+v", err, a)
	}
	b, err := h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-12-25", Status: "HOLIDAY"})
	if err != nil || b.GetData().GetDescr() != "" {
		t.Fatalf("create b: %v %+v", err, b)
	}
	if got := audits("CREATE"); got != "2" {
		t.Fatalf("CREATE audit rows = %s", got)
	}
	// Duplicate date in the company = CONFLICT, no extra row or audit.
	if _, err = h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-01-01"}); code(err) != apperr.CodeConflict {
		t.Fatalf("duplicate: %v", err)
	}
	if got := audits("CREATE"); got != "2" {
		t.Fatalf("CREATE audit rows after duplicate = %s", got)
	}
	// Validation beyond the proto shape.
	for name, r := range map[string]*payrollv1.CreateHolidayRequest{
		"bad date":     {CompanyId: 1, Date: "2041-02-30"},
		"long descr":   {CompanyId: 1, Date: "2041-02-01", Descr: strings.Repeat("x", 101)},
		"bad status":   {CompanyId: 1, Date: "2041-02-01", Status: "WORK"},
		"zero company": {Date: "2041-02-01"},
	} {
		if _, err = h.CreateHoliday(rw, r); code(err) != apperr.CodeValidation {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Scope: a company the caller has no scope in.
	if _, err = h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 31999, Date: "2041-02-01"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("create outside scope: %v", err)
	}
	if _, err = h.ListHolidays(rw, &payrollv1.ListHolidaysRequest{CompanyId: 31999, Year: 2041}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("list outside scope: %v", err)
	}

	// List by year, ascending by date.
	if _, err = h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2042-01-01", Descr: "Tahun depan"}); err != nil {
		t.Fatal(err)
	}
	l, err := h.ListHolidays(rw, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 2041})
	if err != nil || len(l.GetData()) != 2 || l.GetData()[0].GetDate() != "2041-01-01" || l.GetData()[1].GetDate() != "2041-12-25" {
		t.Fatalf("list 2041: %v %+v", err, l.GetData())
	}

	// Update: identical content is a no-op (no audit), a change writes one before/after row.
	id := a.GetData().GetId()
	if _, err = h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: id, Date: "2041-01-01", Descr: "Tahun Baru"}); err != nil {
		t.Fatal(err)
	}
	if got := audits("UPDATE"); got != "0" {
		t.Fatalf("identical update wrote %s UPDATE rows", got)
	}
	u, err := h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: id, Date: "2041-01-02", Descr: "Pindah"})
	if err != nil || u.GetData().GetDate() != "2041-01-02" || u.GetData().GetDescr() != "Pindah" {
		t.Fatalf("update: %v %+v", err, u)
	}
	if got := scalar(t, `SELECT (pal_before->>'Date' = '2041-01-01' AND pal_after->>'Date' = '2041-01-02')::text FROM payroll.pyr_audit_log
	  WHERE pal_entity = 'pyr_holiday' AND pal_entity_key = '`+strconv.FormatInt(id, 10)+`' AND pal_action = 'UPDATE'`); got != "true" {
		t.Fatalf("update audit before/after = %s", got)
	}
	// Moving onto a date that exists = CONFLICT; a missing id = NOT_FOUND.
	if _, err = h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: id, Date: "2041-12-25"}); code(err) != apperr.CodeConflict {
		t.Fatalf("update onto existing: %v", err)
	}
	if _, err = h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: 999999999, Date: "2041-02-01"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("update missing: %v", err)
	}

	// Delete returns the row, audits before, and a repeat is NOT_FOUND.
	d, err := h.DeleteHoliday(rw, &payrollv1.DeleteHolidayRequest{Id: b.GetData().GetId()})
	if err != nil || d.GetData().GetDate() != "2041-12-25" {
		t.Fatalf("delete: %v %+v", err, d)
	}
	if got := audits("DELETE"); got != "1" {
		t.Fatalf("DELETE audit rows = %s", got)
	}
	if _, err = h.DeleteHoliday(rw, &payrollv1.DeleteHolidayRequest{Id: b.GetData().GetId()}); code(err) != apperr.CodeNotFound {
		t.Fatalf("delete again: %v", err)
	}
}

// Another company's calendar is invisible: RLS hides its rows, so update/delete of its id are NOT_FOUND.
func TestHoliday_OtherCompanyHidden(t *testing.T) {
	calCleanup(t)
	co := scalar(t, `INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('T207', 'T207 other') RETURNING pco_company_id::text`)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM payroll.pyr_holiday WHERE phd_company_id = ` + co, `DELETE FROM payroll.pyr_company WHERE pco_company_id = ` + co} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	id := scalar(t, `INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES (`+co+`, '2041-04-04', 'Lain', 2041) RETURNING phd_id::text`)
	hid, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	h := calHandler()
	rw := ctxFor(t, userRW, permCalView, permCalUpdate)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	if _, err = h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: hid, Date: "2041-04-05"}); code(err) != apperr.CodeNotFound {
		t.Fatalf("update other company: %v", err)
	}
	if _, err = h.DeleteHoliday(rw, &payrollv1.DeleteHolidayRequest{Id: hid}); code(err) != apperr.CodeNotFound {
		t.Fatalf("delete other company: %v", err)
	}
	if got := scalar(t, `SELECT phd_date::text FROM payroll.pyr_holiday WHERE phd_id = `+id); got != "2041-04-04" {
		t.Fatalf("other company row changed: %s", got)
	}
}

// D-116 (2): a mutation that touches a date inside an APPROVED/CLOSED period of the company is PERIOD_CLOSED, whatever
// the caller's division (the guard looks at every division of the company), for create, update (old and new date)
// and delete; an OPEN period does not lock.
func TestHoliday_PeriodGuard(t *testing.T) {
	calCleanup(t)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status) VALUES (1, 204103, 'SOLO', '2041-02-26', '2041-03-25', 'OPEN')`,
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES (1, '2041-03-06', 'Dalam periode', 2041), (1, '2041-05-01', 'Luar periode', 2041)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := calHandler()
	rw := ctxFor(t, userRW, permCalView, permCalUpdate)
	jkt := ctxFor(t, userJkt, permCalView, permCalUpdate)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	inID := scalar(t, `SELECT phd_id::text FROM payroll.pyr_holiday WHERE phd_date = '2041-03-06'`)
	outID := scalar(t, `SELECT phd_id::text FROM payroll.pyr_holiday WHERE phd_date = '2041-05-01'`)
	atoi := func(s string) int64 {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// OPEN: editable.
	if _, err := h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-03-10", Descr: "Boleh"}); err != nil {
		t.Fatalf("create in OPEN period: %v", err)
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status = 'APPROVED' WHERE pp_company_id = 1 AND pp_yymm = 204103`); err != nil {
		t.Fatal(err)
	}
	before := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_holiday' AND pal_company_id = 1`)
	for _, ctx := range []context.Context{rw, jkt} { // jkt has no SOLO scope: the guard still sees the SOLO period
		if _, err := h.CreateHoliday(ctx, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-03-11"}); code(err) != apperr.CodePeriodClosed {
			t.Fatalf("create in APPROVED period: %v", err)
		}
		if _, err := h.UpdateHoliday(ctx, &payrollv1.UpdateHolidayRequest{Id: atoi(inID), Date: "2041-03-06", Descr: "Ubah"}); code(err) != apperr.CodePeriodClosed {
			t.Fatalf("update descr in APPROVED period: %v", err)
		}
		if _, err := h.UpdateHoliday(ctx, &payrollv1.UpdateHolidayRequest{Id: atoi(inID), Date: "2041-06-06"}); code(err) != apperr.CodePeriodClosed {
			t.Fatalf("move out of APPROVED period: %v", err)
		}
		if _, err := h.UpdateHoliday(ctx, &payrollv1.UpdateHolidayRequest{Id: atoi(outID), Date: "2041-03-12"}); code(err) != apperr.CodePeriodClosed {
			t.Fatalf("move into APPROVED period: %v", err)
		}
		if _, err := h.DeleteHoliday(ctx, &payrollv1.DeleteHolidayRequest{Id: atoi(inID)}); code(err) != apperr.CodePeriodClosed {
			t.Fatalf("delete in APPROVED period: %v", err)
		}
	}
	// CLOSED locks the same way; a date outside the period stays editable.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_yymm = 204103`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CreateHoliday(rw, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-03-13"}); code(err) != apperr.CodePeriodClosed {
		t.Fatalf("create in CLOSED period: %v", err)
	}
	if _, err := h.UpdateHoliday(rw, &payrollv1.UpdateHolidayRequest{Id: atoi(outID), Date: "2041-05-02", Descr: "Geser"}); err != nil {
		t.Fatalf("update outside the period: %v", err)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_holiday' AND pal_company_id = 1`); got != itoaPlus(before, 1) {
		t.Fatalf("refused mutations wrote audit rows: before=%s after=%s", before, got)
	}
	if got := scalar(t, `SELECT string_agg(phd_date::text || ':' || coalesce(phd_descr,''), ',' ORDER BY phd_date) FROM payroll.pyr_holiday WHERE phd_date BETWEEN '2041-03-01' AND '2041-03-31'`); got != "2041-03-06:Dalam periode,2041-03-10:Boleh" {
		t.Fatalf("calendar after refusals = %s", got)
	}
}

func itoaPlus(s string, n int) string {
	v, err := strconv.Atoi(s)
	if err != nil {
		return s
	}
	return strconv.Itoa(v + n)
}

// D-116 (2)(3): the preview. Period 2041-02-26..2041-03-25 has 24 non-Sunday days; holidays on a Wednesday (6 Mar) and a
// Sunday (10 Mar) take 1 off (the Sunday one is not subtracted twice). Rule v1 outside JAKARTA without a pyr_attd_days row
// yields NULL, JAKARTA the calendar, a pyr_attd_days row always wins, and rule v2 gives the calendar for every division.
func TestWorkdays_Preview(t *testing.T) {
	calCleanup(t)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_rule_set (prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status) VALUES
		   (2071,'T207 v1',204101,true,'ACTIVE'), (2072,'T207 v2',204201,false,'ACTIVE')`,
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES (1,'2041-03-06','Rabu',2041), (1,'2041-03-10','Minggu',2041), (1,'2041-04-02','Luar',2041)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := calHandler()
	both := ctxFor(t, userBoth, permCalView)
	rw := ctxFor(t, userRW, permCalView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	get := func(ctx context.Context, yymm int32, div string) (*payrollv1.Workdays, error) {
		r, err := h.GetWorkdays(ctx, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: yymm, Division: div})
		return r.GetData(), err
	}

	// v1, SOLO, no row: NULL, but the system count is still shown.
	w, err := get(both, calYYMM, "SOLO")
	if err != nil || w.GetSource() != "NULL" || w.GetHasWorkdays() || w.GetWorkdays() != 0 || w.GetSystemWorkdays() != 23 ||
		w.GetDateFrom() != "2041-02-26" || w.GetDateTo() != "2041-03-25" || strings.Join(w.GetHolidayDates(), ",") != "2041-03-06,2041-03-10" {
		t.Fatalf("v1 SOLO: %v %+v", err, w)
	}
	// v1, JAKARTA, no row: the calendar.
	w, err = get(both, calYYMM, "JAKARTA")
	if err != nil || w.GetSource() != "CALENDAR" || !w.GetHasWorkdays() || w.GetWorkdays() != 23 || w.GetSystemWorkdays() != 23 {
		t.Fatalf("v1 JAKARTA: %v %+v", err, w)
	}
	// A pyr_attd_days row wins over the calendar, in both divisions (2041-03-26..04-25: 31 days, 4 Sundays, minus the
	// holiday of 2 Apr = 26).
	if _, err = ownDB.Exec(`INSERT INTO payroll.pyr_attd_days (pad_company_id, pad_yymm, pad_division, pad_days) VALUES (1, 204104, 'SOLO', 21), (1, 204104, 'JAKARTA', 22)`); err != nil {
		t.Fatal(err)
	}
	for div, want := range map[string]int32{"SOLO": 21, "JAKARTA": 22} {
		w, err = get(both, 204104, div)
		if err != nil || w.GetSource() != "ATTD_DAYS" || w.GetWorkdays() != want || w.GetAttdDays() != want || !w.GetHasWorkdays() || w.GetSystemWorkdays() != 26 {
			t.Fatalf("attd %s: %v %+v", div, err, w)
		}
	}
	// v2: the calendar for every division, even SOLO without a row.
	w, err = get(rw, 204203, "SOLO")
	if err != nil || w.GetSource() != "CALENDAR" || !w.GetHasWorkdays() || w.GetWorkdays() != w.GetSystemWorkdays() || w.GetWorkdays() == 0 {
		t.Fatalf("v2 SOLO: %v %+v", err, w)
	}
	// The preview follows the period row when there is one.
	if _, err = ownDB.Exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status) VALUES (1, 204103, 'SOLO', '2041-03-01', '2041-03-31', 'OPEN')`); err != nil {
		t.Fatal(err)
	}
	w, err = get(rw, calYYMM, "SOLO")
	if err != nil || w.GetDateFrom() != "2041-03-01" || w.GetDateTo() != "2041-03-31" || w.GetSystemWorkdays() != 25 {
		t.Fatalf("period row: %v %+v", err, w)
	}
	// Scope and permission.
	if _, err = get(rw, calYYMM, "JAKARTA"); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("outside division scope: %v", err)
	}
	if _, err = h.GetWorkdays(ctxFor(t, userRW), &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: calYYMM, Division: "SOLO"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("without view: %v", err)
	}
	if _, err = get(rw, 204113, "SOLO"); code(err) != apperr.CodeValidation {
		t.Fatalf("month 13: %v", err)
	}
}

// A division written with the IAM code JKT is JAKARTA for the preview (engine.IsJakarta, shared with the loader): the
// calendar, not NULL. A December -> January period (2040-12-26..2041-01-25, rule v1 effective 204101) with holidays
// exactly on the boundary days: the ones on 26 Dec and 25 Jan count, the ones just outside (25 Dec, 26 Jan) do not.
// Without any ACTIVE rule set effective for the period the preview fails like a run would (RULE_INCOMPLETE).
func TestWorkdays_PreviewJKTBoundaryNoRuleSet(t *testing.T) {
	calCleanup(t)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_division_ref VALUES (1,'JKT','Jakarta (IAM code)') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_user_scope (pus_user_id, pus_company_id, pus_division) VALUES ('t207-jkt',1,'JKT'),('t207-jkt',1,'SOLO')`,
		`INSERT INTO payroll.pyr_rule_set (prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status) VALUES (2071,'T207 v1',204101,true,'ACTIVE')`,
		`INSERT INTO payroll.pyr_holiday (phd_company_id, phd_date, phd_descr, phd_year) VALUES
		   (1,'2040-12-25','Sebelum',2040), (1,'2040-12-26','Batas awal',2040), (1,'2041-01-25','Batas akhir',2041), (1,'2041-01-26','Sesudah',2041)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	h := calHandler()
	ctx := ctxFor(t, "t207-jkt", permCalView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }

	r, err := h.GetWorkdays(ctx, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204101, Division: "JKT"})
	w := r.GetData()
	if err != nil || w.GetSource() != "CALENDAR" || !w.GetHasWorkdays() || w.GetWorkdays() != 25 || w.GetSystemWorkdays() != 25 ||
		w.GetDateFrom() != "2040-12-26" || w.GetDateTo() != "2041-01-25" || strings.Join(w.GetHolidayDates(), ",") != "2040-12-26,2041-01-25" {
		t.Fatalf("JKT Dec-Jan: %v %+v", err, w)
	}
	// SOLO under the same v1 rule set and no row stays NULL (the JKT code is the only difference).
	r, err = h.GetWorkdays(ctx, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204101, Division: "SOLO"})
	if err != nil || r.GetData().GetSource() != "NULL" || r.GetData().GetSystemWorkdays() != 25 {
		t.Fatalf("SOLO Dec-Jan: %v %+v", err, r.GetData())
	}
	// No ACTIVE rule set effective that early (the earliest is 200001): RULE_INCOMPLETE, not a v1 guess.
	if _, err = h.GetWorkdays(ctx, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 190001, Division: "SOLO"}); code(err) != apperr.CodeRuleIncomplete {
		t.Fatalf("no rule set: %v", err)
	}
}
