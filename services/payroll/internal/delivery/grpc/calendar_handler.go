package grpc

import (
	"context"
	"time"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/calendar"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Company holiday calendar RPCs (D-116 (1)(2), T207): ListHolidays/GetWorkdays need payroll.master.company.view,
// CreateHoliday/UpdateHoliday/DeleteHoliday need payroll.master.company.update (both seeded by IAM, no migration). The
// permission is mapped for the interceptor and checked again here. Order: permission → validation → service (scope, RLS,
// guard trigger → PERIOD_CLOSED). No nominals, so no salary.amount.view.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for m, p := range map[string]string{
		"ListHolidays": permCompanyView, "GetWorkdays": permCompanyView,
		"CreateHoliday": permCompanyUpdate, "UpdateHoliday": permCompanyUpdate, "DeleteHoliday": permCompanyUpdate,
	} {
		rpcPermissions[svc+m] = p
	}
}

// CalendarService is the application side of the calendar RPCs (calendar.Service).
type CalendarService interface {
	ListHolidays(ctx context.Context, companyID int16, year int) ([]calendar.Holiday, error)
	CreateHoliday(ctx context.Context, companyID int16, in calendar.Input, ip string) (calendar.Holiday, error)
	UpdateHoliday(ctx context.Context, id int64, in calendar.Input, ip string) (calendar.Holiday, error)
	DeleteHoliday(ctx context.Context, id int64, ip string) (calendar.Holiday, error)
	GetWorkdays(ctx context.Context, companyID int16, yymm int, division string) (calendar.Preview, error)
}

// WithCalendar wires the calendar RPCs; without it they answer INTERNAL "not configured".
func (h *RunHandler) WithCalendar(c CalendarService) *RunHandler {
	h.cal = c
	return h
}

// requireCalendar checks that the service is wired and the caller holds perm.
func (h *RunHandler) requireCalendar(ctx context.Context, perm string) error {
	if h.cal == nil {
		return apperr.New(apperr.CodeInternal, "calendar is not configured", nil)
	}
	if !HasPermission(ctx, perm) {
		return apperr.New(apperr.CodePermissionDenied, "permission denied: requires "+perm, nil)
	}
	return nil
}

func holidayPB(h calendar.Holiday) *payrollv1.Holiday {
	return &payrollv1.Holiday{Id: h.ID, CompanyId: int32(h.CompanyID), Date: h.Date, Descr: h.Descr, Status: h.Status, Year: int32(h.Year)} //nolint:gosec // year is 4 digits
}

func badCalendarCompany(id int32) error {
	if id <= 0 || id > 32767 {
		return apperr.New(apperr.CodeValidation, "company_id wajib diisi", map[string]string{keyField: keyCompanyID})
	}
	return nil
}

// validCalendarDate checks YYYY-MM-DD and returns it as a validation error otherwise (the proto pattern only checks the shape).
func validCalendarDate(v string) error {
	if d, err := time.Parse(time.DateOnly, v); err != nil || d.Year() < 1900 {
		return distBad("date")
	}
	return nil
}

// ListHolidays lists the holidays of a company in a year.
func (h *RunHandler) ListHolidays(ctx context.Context, r *payrollv1.ListHolidaysRequest) (*payrollv1.ListHolidaysResponse, error) {
	if err := h.requireCalendar(ctx, permCompanyView); err != nil {
		return nil, fail(ctx, err)
	}
	if err := badCalendarCompany(r.GetCompanyId()); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetYear() < 1900 || r.GetYear() > 9999 {
		return nil, fail(ctx, distBad("year"))
	}
	out, err := h.cal.ListHolidays(ctx, i16(r.GetCompanyId()), int(r.GetYear()))
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	resp := &payrollv1.ListHolidaysResponse{Base: ok("OK")}
	for _, x := range out {
		resp.Data = append(resp.Data, holidayPB(x))
	}
	return resp, nil
}

// CreateHoliday adds a holiday; a date in an APPROVED/CLOSED period is PERIOD_CLOSED, a duplicate date CONFLICT.
func (h *RunHandler) CreateHoliday(ctx context.Context, r *payrollv1.CreateHolidayRequest) (*payrollv1.CreateHolidayResponse, error) {
	if err := h.requireCalendar(ctx, permCompanyUpdate); err != nil {
		return nil, fail(ctx, err)
	}
	if err := badCalendarCompany(r.GetCompanyId()); err != nil {
		return nil, fail(ctx, err)
	}
	if err := validCalendarDate(r.GetDate()); err != nil {
		return nil, fail(ctx, err)
	}
	out, err := h.cal.CreateHoliday(ctx, i16(r.GetCompanyId()), calendar.Input{Date: r.GetDate(), Descr: r.GetDescr(), Status: r.GetStatus()}, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.CreateHolidayResponse{Base: ok("hari libur ditambah"), Data: holidayPB(out)}, nil
}

// UpdateHoliday replaces date, descr and status of a holiday.
func (h *RunHandler) UpdateHoliday(ctx context.Context, r *payrollv1.UpdateHolidayRequest) (*payrollv1.UpdateHolidayResponse, error) {
	if err := h.requireCalendar(ctx, permCompanyUpdate); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetId() <= 0 {
		return nil, fail(ctx, distBad("id"))
	}
	if err := validCalendarDate(r.GetDate()); err != nil {
		return nil, fail(ctx, err)
	}
	out, err := h.cal.UpdateHoliday(ctx, r.GetId(), calendar.Input{Date: r.GetDate(), Descr: r.GetDescr(), Status: r.GetStatus()}, caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.UpdateHolidayResponse{Base: ok("hari libur diubah"), Data: holidayPB(out)}, nil
}

// DeleteHoliday deletes a holiday and returns the deleted row.
func (h *RunHandler) DeleteHoliday(ctx context.Context, r *payrollv1.DeleteHolidayRequest) (*payrollv1.DeleteHolidayResponse, error) {
	if err := h.requireCalendar(ctx, permCompanyUpdate); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetId() <= 0 {
		return nil, fail(ctx, distBad("id"))
	}
	out, err := h.cal.DeleteHoliday(ctx, r.GetId(), caller(ctx).IP)
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.DeleteHolidayResponse{Base: ok("hari libur dihapus"), Data: holidayPB(out)}, nil
}

// GetWorkdays previews the work days a run of (company, yymm, division) would use and where they come from.
func (h *RunHandler) GetWorkdays(ctx context.Context, r *payrollv1.GetWorkdaysRequest) (*payrollv1.GetWorkdaysResponse, error) {
	if err := h.requireCalendar(ctx, permCompanyView); err != nil {
		return nil, fail(ctx, err)
	}
	if err := badCalendarCompany(r.GetCompanyId()); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetYymm() < 190001 || r.GetYymm() > 999912 {
		return nil, fail(ctx, distBad("yymm"))
	}
	if r.GetDivision() == "" || len(r.GetDivision()) > 30 {
		return nil, fail(ctx, distBad(keyDivision))
	}
	w, err := h.cal.GetWorkdays(ctx, i16(r.GetCompanyId()), int(r.GetYymm()), r.GetDivision())
	if err != nil {
		return nil, glWriteFail(ctx, err)
	}
	return &payrollv1.GetWorkdaysResponse{Base: ok("OK"), Data: &payrollv1.Workdays{
		CompanyId: int32(w.CompanyID), Yymm: int32(w.YYMM), Division: w.Division, DateFrom: w.DateFrom, DateTo: w.DateTo, //nolint:gosec // bounded
		SystemWorkdays: int32(w.System), Workdays: int32(w.Workdays), HasWorkdays: w.HasWorkdays, Source: w.Source, //nolint:gosec // days of a month
		AttdDays: int32(w.AttdDays), HolidayDates: w.HolidayDates}}, nil //nolint:gosec // days of a month
}
