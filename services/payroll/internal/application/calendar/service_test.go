package calendar

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func TestInputNormalize(t *testing.T) {
	long := make([]byte, 101)
	for i := range long {
		long[i] = 'x'
	}
	tests := []struct {
		name     string
		in       Input
		wantStat string
		wantYear int
		wantErr  bool
	}{
		{"empty status becomes HOLIDAY", Input{Date: "2041-01-01"}, "HOLIDAY", 2041, false},
		{"explicit HOLIDAY", Input{Date: "2042-12-31", Status: "HOLIDAY"}, "HOLIDAY", 2042, false},
		{"bad shape", Input{Date: "01-01-2041"}, "", 0, true},
		{"impossible day", Input{Date: "2041-02-30"}, "", 0, true},
		{"descr 100 ok", Input{Date: "2041-01-01", Descr: string(long[:100])}, "HOLIDAY", 2041, false},
		{"descr 101", Input{Date: "2041-01-01", Descr: string(long)}, "", 0, true},
		{"other status", Input{Date: "2041-01-01", Status: "WORK"}, "", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, year, err := tc.in.normalize()
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				var ae *apperr.Error
				if !errors.As(err, &ae) || ae.Code != apperr.CodeValidation {
					t.Fatalf("err = %v, want VALIDATION", err)
				}
				return
			}
			if got.Status != tc.wantStat || year != tc.wantYear {
				t.Fatalf("status=%q year=%d", got.Status, year)
			}
		})
	}
}

func TestWriteErr(t *testing.T) {
	code := func(err error) apperr.Code {
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return ae.Code
		}
		return ""
	}
	guard := &pgconn.PgError{Code: "P0001", Message: "Libur terkunci", Where: "PL/pgSQL function payroll.fn_guard_holiday() line 12 at RAISE"}
	if got := code(writeErr(guard)); got != apperr.CodePeriodClosed {
		t.Errorf("guard = %q", got)
	}
	// Another trigger's RAISE EXCEPTION is not a closed period.
	other := &pgconn.PgError{Code: "P0001", Message: "x", Where: "PL/pgSQL function payroll.fn_other() line 1 at RAISE"}
	if got := code(writeErr(other)); got != "" {
		t.Errorf("other P0001 mapped to %q", got)
	}
	dup := &pgconn.PgError{Code: "23505", ConstraintName: "uq_pyr_holiday_company_date"}
	if got := code(writeErr(dup)); got != apperr.CodeConflict {
		t.Errorf("duplicate = %q", got)
	}
	if got := code(writeErr(errors.New("boom"))); got != "" {
		t.Errorf("plain error mapped to %q", got)
	}
}

func TestDefaultPeriod(t *testing.T) {
	from, to, ok := DefaultPeriod(204103)
	if !ok || from.Format(time.DateOnly) != "2041-02-26" || to.Format(time.DateOnly) != "2041-03-25" {
		t.Fatalf("204103: %v %v %v", from, to, ok)
	}
	from, to, ok = DefaultPeriod(204101) // December -> January crosses the year
	if !ok || from.Format(time.DateOnly) != "2040-12-26" || to.Format(time.DateOnly) != "2041-01-25" {
		t.Fatalf("204101: %v %v %v", from, to, ok)
	}
	for _, bad := range []int{0, 204100, 204113, 100001} {
		if _, _, ok = DefaultPeriod(bad); ok {
			t.Errorf("DefaultPeriod(%d) accepted", bad)
		}
	}
}

func TestParseDates(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []string
		wantErr bool
	}{
		{"empty", "", nil, false},
		{"one", "2031-03-20", []string{"2031-03-20"}, false},
		{"several", "2031-03-20,2031-03-23", []string{"2031-03-20", "2031-03-23"}, false},
		{"bad date", "2031-02-30", nil, true},
		{"trailing comma", "2031-03-20,", nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDates(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i, d := range got {
				if d.Format("2006-01-02") != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestInputNormalizeRunesAndYear(t *testing.T) {
	// 100 multi-byte characters are within the 100 character limit (varchar(100) counts characters, not bytes).
	if _, _, err := (Input{Date: "2041-01-01", Descr: strings.Repeat("é", 100)}).normalize(); err != nil {
		t.Fatalf("100 runes: %v", err)
	}
	if _, _, err := (Input{Date: "2041-01-01", Descr: strings.Repeat("é", 101)}).normalize(); err == nil {
		t.Fatal("101 runes accepted")
	}
	if _, _, err := (Input{Date: "1899-12-31"}).normalize(); err == nil {
		t.Fatal("year 1899 accepted")
	}
	if _, _, err := (Input{Date: "0000-01-01"}).normalize(); err == nil {
		t.Fatal("year 0 accepted")
	}
}
