package mail

// A date as Python's parsedate_to_datetime reads it.

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	dayNames   = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	monthNames = []string{
		"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec",
		"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november",
		"december",
	}
	// Offsets as they are written: -500 is five hours behind
	zones = map[string]int{
		"UT": 0, "UTC": 0, "GMT": 0, "Z": 0, "AST": -400, "ADT": -300, "EST": -500, "EDT": -400, "CST": -600,
		"CDT": -500, "MST": -700, "MDT": -600, "PST": -800, "PDT": -700,
	}
)

// pyInt is int() of a header's number.
func pyInt(s string) (int, bool) {
	s = strip(s)
	digits := strings.TrimLeft(s, "+-")
	if strings.HasPrefix(digits, "_") || strings.HasSuffix(digits, "_") || strings.Contains(digits, "__") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.ReplaceAll(s, "_", ""))
	return n, err == nil
}

// Date is a Date header's time in UTC; one without a zone stays as written. false: Python takes it for no date. A time
// Python can't turn into UTC (in the first or last hours it can count) fails.
func Date(value string) (time.Time, bool) {
	none := time.Time{}
	data := splitSpace(value)
	if len(data) == 0 {
		return none, false
	}
	if strings.HasSuffix(data[0], ",") || slices.Contains(dayNames, lower(data[0])) {
		data = data[1:]
	} else if i := strings.LastIndex(data[0], ","); i >= 0 {
		data[0] = data[0][i+1:]
	}
	if len(data) == 3 {
		if first := strings.Split(data[0], "-"); len(first) == 3 {
			data = append(first, data[1:]...)
		}
	}
	if len(data) == 4 {
		s := data[3]
		i := strings.Index(s, "+")
		if i == -1 {
			i = strings.Index(s, "-")
		}
		if i > 0 {
			data = append(data[:3], s[:i], s[i:])
		} else {
			data = append(data, "")
		}
	}
	if len(data) < 5 {
		return none, false
	}
	dd, mm, yy, clock, zone := data[0], lower(data[1]), data[2], data[3], data[4]
	if dd == "" || mm == "" || yy == "" {
		return none, false
	}
	if !slices.Contains(monthNames, mm) {
		dd, mm = mm, lower(dd)
		if !slices.Contains(monthNames, mm) {
			return none, false
		}
	}
	month := slices.Index(monthNames, mm) + 1
	if month > 12 {
		month -= 12
	}
	dd = strings.TrimSuffix(dd, ",")
	if strings.Index(yy, ":") > 0 {
		yy, clock = clock, yy
	}
	yy = strings.TrimSuffix(yy, ",")
	if yy == "" {
		return none, false
	}
	if yy[0] < '0' || yy[0] > '9' {
		yy, zone = zone, yy
	}
	clock = strings.TrimSuffix(clock, ",")
	at := strings.Split(clock, ":")
	if len(at) == 1 {
		at = strings.Split(clock, ".")
	}
	if len(at) == 2 {
		at = append(at, "0")
	}
	if len(at) != 3 {
		return none, false
	}
	var n [5]int
	for i, text := range []string{yy, dd, at[0], at[1], at[2]} {
		number, ok := pyInt(text)
		if !ok {
			return none, false
		}
		n[i] = number
	}
	year, day, hour, minute, second := n[0], n[1], n[2], n[3], n[4]
	if year < 100 {
		if year > 68 {
			year += 1900
		} else {
			year += 2000
		}
	}
	zone = strings.ToUpper(zone)
	offset, known := zones[zone]
	// "-0000", and a zone that is no number, say nothing
	aware := known
	if !known {
		offset, aware = pyInt(zone)
		aware = aware && (offset != 0 || !strings.HasPrefix(zone, "-"))
	}
	sign := 1
	if offset < 0 {
		sign, offset = -1, -offset
	}
	if offset > 1_000_000 || year < 1 || year > 9999 || hour < 0 || hour > 23 || minute < 0 || minute > 59 ||
		second < 0 || second > 59 {
		return none, false
	}
	// An offset of a day or more, or a day no month has, is none for Python's datetime
	seconds := sign * (offset/100*3600 + offset%100*60)
	if seconds <= -86400 || seconds >= 86400 {
		return none, false
	}
	written := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	if written.Day() != day || written.Month() != time.Month(month) {
		return none, false
	}
	if !aware {
		return written, true
	}
	utc := written.Add(-time.Duration(seconds) * time.Second)
	if utc.Year() < 1 || utc.Year() > 9999 {
		fail("OverflowError: date value out of range")
	}
	return utc, true
}
