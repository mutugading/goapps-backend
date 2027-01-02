package calendar

import (
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func days(ss ...string) []time.Time {
	out := make([]time.Time, len(ss))
	for i, s := range ss {
		out[i] = day(s)
	}
	return out
}

func TestWorkdays(t *testing.T) {
	jkt := time.FixedZone("WIB", 7*3600)
	tests := []struct {
		name     string
		from, to time.Time
		holidays []time.Time
		want     int
	}{
		// 2026-02-26 (Thu) .. 2026-03-25 (Wed): 28 days, Sundays 1, 8, 15, 22 Mar = 4.
		{"period 26-25 no holiday", day("2026-02-26"), day("2026-03-25"), nil, 24},
		{"holiday on weekday", day("2026-02-26"), day("2026-03-25"), days("2026-03-20"), 23},
		{"holiday on Sunday not counted twice", day("2026-02-26"), day("2026-03-25"), days("2026-03-22"), 24},
		{"duplicate holiday counted once", day("2026-02-26"), day("2026-03-25"), days("2026-03-20", "2026-03-20", "2026-03-19"), 22},
		{"holidays outside the period ignored", day("2026-02-26"), day("2026-03-25"), days("2026-02-25", "2026-03-26", "2025-03-20"), 24},
		// 2025-12-26 (Fri) .. 2026-01-25 (Sun): 31 days, Sundays 28 Dec, 4, 11, 18, 25 Jan = 5.
		{"across the year end", day("2025-12-26"), day("2026-01-25"), nil, 26},
		{"across the year end with holidays", day("2025-12-26"), day("2026-01-25"), days("2026-01-01", "2025-12-31", "2026-01-25"), 24},
		{"bounds inclusive", day("2026-03-20"), day("2026-03-20"), days("2026-03-20"), 0},
		{"single Sunday", day("2026-03-22"), day("2026-03-22"), nil, 0},
		{"from after to", day("2026-03-25"), day("2026-02-26"), nil, 0},
		{"clock and zone ignored", time.Date(2026, 2, 26, 23, 0, 0, 0, jkt), time.Date(2026, 3, 25, 1, 0, 0, 0, jkt),
			[]time.Time{time.Date(2026, 3, 20, 0, 0, 0, 0, jkt)}, 23},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Workdays(tc.from, tc.to, tc.holidays); got != tc.want {
				t.Errorf("Workdays = %d, want %d", got, tc.want)
			}
		})
	}
}
