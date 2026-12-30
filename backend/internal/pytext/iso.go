package pytext

// Python's datetime.fromisoformat, as the API reads an event's time with it.
//
// From the budget's backend-go, c6e67bc.

import (
	"strings"
	"time"
	"unicode/utf8"
)

// ISOTime is what datetime.fromisoformat reads: the time as written (in UTC, whatever its zone), and the zone's offset,
// nil when the text names none.
type ISOTime struct {
	Wall   time.Time
	Offset *time.Duration
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isoDigits is the number of the n digits at s[at:]; false where they aren't.
func isoDigits(s string, at, n int) (int, bool) {
	if at+n > len(s) {
		return 0, false
	}
	value := 0
	for _, c := range []byte(s[at : at+n]) {
		if !isDigit(c) {
			return 0, false
		}
		value = value*10 + int(c-'0')
	}
	return value, true
}

// separator is where the date of an ISO text ends (_find_isoformat_datetime_separator).
func separator(s string) (int, bool) {
	n := utf8.RuneCountInString(s)
	switch {
	case n == 7:
		return len(s), true
	case s[4] == '-' && s[5] == 'W':
		if n < 8 {
			return 0, false
		}
		if n > 8 && len(s) > 8 && s[8] == '-' {
			if n == 9 {
				return 0, false
			}
			if n > 10 && len(s) > 10 && isDigit(s[10]) {
				return 8, true
			}
			return 10, true
		}
		return 8, true
	case s[4] == '-':
		return 10, true
	case s[4] == 'W':
		at := 7
		for at < len(s) && isDigit(s[at]) {
			at++
		}
		switch {
		case at < 9:
			return at, true
		case at%2 == 0:
			return 7, true
		}
		return 8, true
	}
	return 8, true
}

// date is _parse_isoformat_date: "YYYY-MM-DD", "YYYYMMDD" or a week's day ("2026-W41-3").
func isoDate(s string) (found time.Time, only24, ok bool) {
	none := time.Time{}
	year, ok := isoDigits(s, 0, 4)
	if !ok {
		return none, false, false
	}
	at, dash := 4, len(s) > 4 && s[4] == '-'
	if dash {
		at++
	}
	if at < len(s) && s[at] == 'W' {
		week, ok := isoDigits(s, at+1, 2)
		if !ok {
			return none, false, false
		}
		at, day := at+3, 1
		if len(s) > at {
			if (s[at] == '-') != dash {
				return none, false, false
			}
			if dash {
				at++
			}
			if day, ok = isoDigits(s, at, 1); !ok || at+1 != len(s) {
				return none, false, false
			}
		}
		if year < 1 || day < 1 || day > 7 || week < 1 || week > 53 {
			return none, false, false
		}
		// The Monday of week 1 is that of the week with 4 January
		fourth := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC)
		monday := fourth.AddDate(0, 0, -((int(fourth.Weekday()) + 6) % 7))
		found := monday.AddDate(0, 0, (week-1)*7+day-1)
		if y, w := monday.AddDate(0, 0, (week-1)*7).ISOWeek(); y != year || w != week || found.Year() > 9999 ||
			found.Year() < 1 {
			return none, false, false
		}
		return found, false, true
	}
	month, ok := isoDigits(s, at, 2)
	at += 2
	if !ok || at >= len(s) || (s[at] == '-') != dash {
		return none, false, false
	}
	if dash {
		at++
	}
	day, ok := isoDigits(s, at, 2)
	found = time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	// Day 0 is the eve of the 1st: CPython checks the day after it has taken 24:00 for the next day's start
	if !ok || at+2 != len(s) || month < 1 || month > 12 || day > 0 && found.Day() != day {
		return none, false, false
	}
	return found, day == 0 || year == 0, true
}

// clock is CPython's parse_hh_mm_ss_ff: "HH[:MM[:SS[.ffffff]]]", with or without colons. left says that something
// stands behind what was read, which counts only in a text without a zone.
func clock(s string) (out [4]int, left, ok bool) {
	at, colons := 0, false
	for part := range 3 {
		if out[part], ok = isoDigits(s, at, 2); !ok {
			return out, false, false
		}
		at += 2
		if at >= len(s) {
			return out, false, true
		}
		next := s[at]
		if part == 0 {
			colons = next == ':'
		}
		at++
		switch {
		case at >= len(s):
			return out, next != 0, true
		case colons && next == ':':
			if part == 2 {
				return out, false, false
			}
		case next == '.' || next == ',':
			if part < 2 {
				return out, false, false
			}
			return fraction(s, at, out)
		case !colons:
			at--
		default:
			return out, false, false
		}
	}
	return fraction(s, at, out)
}

// fraction reads the microseconds: up to six digits, and drops those behind them.
func fraction(s string, at int, out [4]int) ([4]int, bool, bool) {
	digits := min(len(s)-at, 6)
	n, ok := isoDigits(s, at, digits)
	if !ok {
		return out, false, false
	}
	for range 6 - digits {
		n *= 10
	}
	out[3] = n
	for at += digits; at < len(s) && isDigit(s[at]); at++ {
	}
	return out, at < len(s) && s[at] != 0, true
}

// DateFromISO is date.fromisoformat: false where it raises ValueError.
func DateFromISO(s string) (time.Time, bool) {
	// CPython takes texts of these lengths only
	if len(s) != 7 && len(s) != 8 && len(s) != 10 {
		return time.Time{}, false
	}
	day, only24, ok := isoDate(s)
	// only24: day 0 or year 0, which only a time of 24:00 can make a date of
	return day, ok && !only24
}

// FromISO is datetime.fromisoformat: false where it raises ValueError.
func FromISO(s string) (ISOTime, bool) {
	none := ISOTime{}
	if utf8.RuneCountInString(s) < 7 || len(s) < 7 {
		return none, false
	}
	end, ok := separator(s)
	if !ok || end > len(s) {
		return none, false
	}
	day, only24, ok := isoDate(s[:end])
	if !ok || only24 && end == len(s) {
		return none, false
	}
	if end == len(s) {
		return ISOTime{Wall: day}, true
	}
	// Any one character parts the date from the time, which has to follow
	_, size := utf8.DecodeRuneInString(s[end:])
	rest := s[end+size:]
	if rest == "" {
		return none, false
	}
	zoneAt := strings.IndexAny(rest, "Z+-")
	text := rest
	if zoneAt >= 0 {
		text = rest[:zoneAt]
	}
	at, left, ok := clock(text)
	ok = ok && (zoneAt >= 0 || !left)
	if !ok || at[1] > 59 || at[2] > 59 || at[0] > 24 || only24 && at[0] != 24 {
		return none, false
	}
	if at[0] == 24 {
		if at[1] != 0 || at[2] != 0 || at[3] != 0 {
			return none, false
		}
		day, at[0] = day.AddDate(0, 0, 1), 0
		if day.Year() < 1 || day.Year() > 9999 {
			return none, false
		}
	}
	out := ISOTime{Wall: day.Add(time.Duration(at[0])*time.Hour + time.Duration(at[1])*time.Minute +
		time.Duration(at[2])*time.Second + time.Duration(at[3])*time.Microsecond)}
	if zoneAt < 0 {
		return out, true
	}
	zone := rest[zoneAt+1:]
	var offset time.Duration
	switch {
	case rest[zoneAt] == 'Z':
		if zone != "" && zone[0] != 0 {
			return none, false
		}
	default:
		z, left, ok := clock(zone)
		if !ok || left {
			return none, false
		}
		offset = time.Duration(z[0])*time.Hour + time.Duration(z[1])*time.Minute + time.Duration(z[2])*time.Second
		// A zone of 0 seconds is UTC, whatever its microseconds
		if offset != 0 {
			offset += time.Duration(z[3]) * time.Microsecond
		}
		if offset >= 24*time.Hour {
			return none, false
		}
		if rest[zoneAt] == '-' {
			offset = -offset
		}
	}
	out.Offset = &offset
	return out, true
}
