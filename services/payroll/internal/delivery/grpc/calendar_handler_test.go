package grpc

import (
	"context"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/calendar"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeCalendar struct {
	calls int
	err   error
	in    calendar.Input
	id    int64
	ip    string
}

func (f *fakeCalendar) ListHolidays(context.Context, int16, int) ([]calendar.Holiday, error) {
	f.calls++
	return []calendar.Holiday{{ID: 1, CompanyID: 1, Date: "2041-01-01", Descr: "x", Status: "HOLIDAY", Year: 2041}}, f.err
}

func (f *fakeCalendar) CreateHoliday(_ context.Context, c int16, in calendar.Input, ip string) (calendar.Holiday, error) {
	f.calls++
	f.in, f.ip = in, ip
	return calendar.Holiday{ID: 2, CompanyID: c, Date: in.Date}, f.err
}

func (f *fakeCalendar) UpdateHoliday(_ context.Context, id int64, in calendar.Input, _ string) (calendar.Holiday, error) {
	f.calls++
	f.id, f.in = id, in
	return calendar.Holiday{ID: id, Date: in.Date}, f.err
}

func (f *fakeCalendar) DeleteHoliday(_ context.Context, id int64, _ string) (calendar.Holiday, error) {
	f.calls++
	f.id = id
	return calendar.Holiday{ID: id}, f.err
}

func (f *fakeCalendar) GetWorkdays(context.Context, int16, int, string) (calendar.Preview, error) {
	f.calls++
	return calendar.Preview{CompanyID: 1, YYMM: 204103, Division: "SOLO", System: 23, Source: calendar.SourceNull, HolidayDates: []string{"2041-03-06"}}, f.err
}

func TestCalendar_Mapped(t *testing.T) {
	for m, want := range map[string]string{"ListHolidays": permCompanyView, "GetWorkdays": permCompanyView,
		"CreateHoliday": permCompanyUpdate, "UpdateHoliday": permCompanyUpdate, "DeleteHoliday": permCompanyUpdate} {
		if got := rpcPermissions["/payroll.v1.PayrollService/"+m]; got != want {
			t.Errorf("%s mapped to %q, want %q", m, got, want)
		}
	}
}

func TestCalendar_PermissionAndValidation(t *testing.T) {
	f := &fakeCalendar{}
	h := (&RunHandler{}).WithCalendar(f)
	view, upd := glCtx(t, permCompanyView), glCtx(t, permCompanyView, permCompanyUpdate)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }

	// Write needs company.update; the service is never reached.
	if _, err := h.CreateHoliday(view, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-01-01"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.UpdateHoliday(view, &payrollv1.UpdateHolidayRequest{Id: 1, Date: "2041-01-01"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("update: %v", err)
	}
	if _, err := h.DeleteHoliday(view, &payrollv1.DeleteHolidayRequest{Id: 1}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("delete: %v", err)
	}
	// Reads need company.view.
	none := glCtx(t)
	if _, err := h.ListHolidays(none, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 2041}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("list: %v", err)
	}
	if _, err := h.GetWorkdays(none, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204103, Division: "SOLO"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("workdays: %v", err)
	}
	// Validation repeats the proto rules (and the real calendar date).
	bad := map[string]func() error{
		"create no company": func() error {
			_, e := h.CreateHoliday(upd, &payrollv1.CreateHolidayRequest{Date: "2041-01-01"})
			return e
		},
		"create bad date": func() error {
			_, e := h.CreateHoliday(upd, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-02-30"})
			return e
		},
		"update no id": func() error {
			_, e := h.UpdateHoliday(upd, &payrollv1.UpdateHolidayRequest{Date: "2041-01-01"})
			return e
		},
		"update bad date": func() error {
			_, e := h.UpdateHoliday(upd, &payrollv1.UpdateHolidayRequest{Id: 1, Date: "x"})
			return e
		},
		"delete no id": func() error { _, e := h.DeleteHoliday(upd, &payrollv1.DeleteHolidayRequest{}); return e },
		"list bad year": func() error {
			_, e := h.ListHolidays(upd, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 1800})
			return e
		},
		"workdays bad yymm": func() error {
			_, e := h.GetWorkdays(upd, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 1, Division: "SOLO"})
			return e
		},
		"workdays no div": func() error {
			_, e := h.GetWorkdays(upd, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204103})
			return e
		},
		"workdays long div": func() error {
			_, e := h.GetWorkdays(upd, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204103, Division: strings.Repeat("x", 31)})
			return e
		},
	}
	for name, call := range bad {
		if c := code(call()); c != apperr.CodeValidation {
			t.Errorf("%s: code %v", name, c)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service called %d times", f.calls)
	}
	if _, err := (&RunHandler{}).ListHolidays(upd, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 2041}); code(err) != apperr.CodeInternal {
		t.Fatalf("not wired: %v", err)
	}
}

func TestCalendar_Mapping(t *testing.T) {
	f := &fakeCalendar{}
	h := (&RunHandler{}).WithCalendar(f)
	ctx := glCtx(t, permCompanyView, permCompanyUpdate)
	c, err := h.CreateHoliday(ctx, &payrollv1.CreateHolidayRequest{CompanyId: 1, Date: "2041-01-01", Descr: "d", Status: "HOLIDAY"})
	if err != nil || c.GetData().GetId() != 2 || f.in != (calendar.Input{Date: "2041-01-01", Descr: "d", Status: "HOLIDAY"}) {
		t.Fatalf("create: %v %+v in=%+v", err, c, f.in)
	}
	l, err := h.ListHolidays(ctx, &payrollv1.ListHolidaysRequest{CompanyId: 1, Year: 2041})
	if err != nil || len(l.GetData()) != 1 || l.GetData()[0].GetYear() != 2041 || l.GetData()[0].GetStatus() != "HOLIDAY" {
		t.Fatalf("list: %v %+v", err, l)
	}
	w, err := h.GetWorkdays(ctx, &payrollv1.GetWorkdaysRequest{CompanyId: 1, Yymm: 204103, Division: "SOLO"})
	if err != nil || w.GetData().GetSource() != "NULL" || w.GetData().GetHasWorkdays() || w.GetData().GetSystemWorkdays() != 23 || len(w.GetData().GetHolidayDates()) != 1 {
		t.Fatalf("workdays: %v %+v", err, w)
	}
	// A service error is passed through the status mapping (PERIOD_CLOSED stays PERIOD_CLOSED).
	f.err = apperr.New(apperr.CodePeriodClosed, "locked", nil)
	if _, err = h.DeleteHoliday(ctx, &payrollv1.DeleteHolidayRequest{Id: 5}); err == nil {
		t.Fatal("want error")
	} else if c, _ := CodeFromError(err); c != apperr.CodePeriodClosed || f.id != 5 {
		t.Fatalf("delete: %v id=%d", err, f.id)
	}
}
