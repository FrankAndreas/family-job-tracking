// Package localtime is Python's timeutil: times are stored and compared as UTC; what the family types and reads is in
// their zone (TZ).
package localtime

import (
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
)

// ToUTC is the instant of a wall time in zone (the date and clock of wall; its own zone is ignored), as Python takes a
// naive datetime (fold=0): a time that comes twice is the first one, and one the clock skips counts with the offset
// from before the change. (time.Date promises neither.)
func ToUTC(wall time.Time, zone *time.Location) time.Time {
	naive := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC)
	offset := func(at time.Time) time.Duration {
		_, seconds := at.In(zone).Zone()
		return time.Duration(seconds) * time.Second
	}
	// The offsets a day before and after: a zone changes at most once between them
	before, after := offset(naive.Add(-24*time.Hour)), offset(naive.Add(24*time.Hour))
	if first := naive.Add(-before); offset(first) == before {
		return first
	}
	if second := naive.Add(-after); offset(second) == after {
		return second
	}
	// Skipped
	return naive.Add(-before)
}

// Day is the date in zone of the instant t (timeutil.local_date).
func Day(t time.Time, zone *time.Location) stored.Date {
	year, month, day := t.In(zone).Date()
	return stored.Date{Time: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// ISO is a time for the API (timeutil.iso): ISO 8601 in UTC with a trailing Z, with six digits of a second only when
// there are microseconds.
func ISO(t time.Time) string {
	t = t.UTC().Truncate(time.Microsecond)
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05Z")
	}
	return t.Format("2006-01-02T15:04:05.000000Z")
}
