// Package calendar holds the pure calendar arithmetic of the payroll (D-116 (2)): the system work days of a
// period, computed at run time from the period dates and the company holiday calendar (pyr_holiday).
package calendar

import "time"

// Workdays counts the days in [from, to] (dates only, both inclusive) that are neither a Sunday nor a holiday.
// A holiday on a Sunday is not subtracted twice, duplicate holidays count once and holidays outside the range
// are ignored. from after to yields 0.
func Workdays(from, to time.Time, holidays []time.Time) int {
	start, end := dateOf(from), dateOf(to)
	if end.Before(start) {
		return 0
	}
	off := make(map[time.Time]struct{}, len(holidays))
	for _, h := range holidays {
		d := dateOf(h)
		if d.Before(start) || d.After(end) || d.Weekday() == time.Sunday {
			continue
		}
		off[d] = struct{}{}
	}
	n := 0
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Sunday {
			n++
		}
	}
	return n - len(off)
}

// dateOf drops the clock and the zone: a date column read as midnight UTC or local midnight is the same day.
func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
