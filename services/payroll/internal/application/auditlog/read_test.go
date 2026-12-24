package auditlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func code(err error) apperr.Code {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func svc() *Service {
	return &Service{Now: func() time.Time { return time.Date(2027, 3, 10, 12, 0, 0, 0, time.UTC) }}
}

func TestWindow_Default7Days(t *testing.T) {
	from, to, err := svc().Window("", "")
	if err != nil {
		t.Fatal(err)
	}
	if !to.Equal(time.Date(2027, 3, 10, 12, 0, 0, 0, time.UTC)) || to.Sub(from) != 7*24*time.Hour {
		t.Fatalf("window %v..%v", from, to)
	}
	// Only `to` given: 7 days back from it.
	from, to, err = svc().Window("", "2027-02-01T00:00:00Z")
	if err != nil || to.Sub(from) != DefaultRange {
		t.Fatalf("to only: %v %v %v", from, to, err)
	}
}

func TestWindow_Rules(t *testing.T) {
	cases := map[string]struct{ from, to string }{
		"reversed":      {"2027-03-02T00:00:00Z", "2027-03-01T00:00:00Z"},
		"over 93 days":  {"2026-12-01T00:00:00Z", "2027-03-10T00:00:00Z"},
		"bad from":      {"2027-03-01", ""},
		"bad to":        {"", "kemarin"},
		"from > now+93": {"2028-01-01T00:00:00Z", ""},
	}
	for name, c := range cases {
		if _, _, err := svc().Window(c.from, c.to); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Exactly 93 days is accepted.
	if _, _, err := svc().Window("2026-12-07T00:00:00Z", "2027-03-10T00:00:00Z"); err != nil {
		t.Errorf("93 days: %v", err)
	}
}

func TestList_Validation(t *testing.T) {
	s := svc()
	ctx := context.Background()
	for name, f := range map[string]Filter{
		"no company": {},
		"bad limit":  {CompanyID: 1, Limit: 201},
		"bad cursor": {CompanyID: 1, Cursor: "x"},
		"reversed":   {CompanyID: 1, From: "2027-03-02T00:00:00Z", To: "2027-03-01T00:00:00Z"},
		"long actor": {CompanyID: 1, Actor: string(make([]byte, 65))},
	} {
		if _, _, err := s.List(ctx, f); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
}
