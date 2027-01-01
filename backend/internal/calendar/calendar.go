// Package calendar writes appointments as an iCalendar feed (RFC 5545), which calendar apps subscribe to.
package calendar

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Appointment is one entry of the feed. The app knows no end: the entry takes an hour.
type Appointment struct {
	ID    int64
	Start time.Time
	Title string
	Place string
}

const length = time.Hour

// Feed is the calendar with these appointments, made at now.
func Feed(appointments []Appointment, now time.Time) string {
	var out strings.Builder
	line := func(text string) { fold(&out, text) }
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//Family Job Tracking//Termine//DE")
	line("CALSCALE:GREGORIAN")
	line("METHOD:PUBLISH")
	line("X-WR-CALNAME:Bewerbungen")
	// How often to ask again; a calendar app may take longer
	line("REFRESH-INTERVAL;VALUE=DURATION:PT1H")
	line("X-PUBLISHED-TTL:PT1H")
	for _, a := range appointments {
		line("BEGIN:VEVENT")
		line(fmt.Sprintf("UID:event-%d@family-jobs", a.ID))
		line("DTSTAMP:" + utc(now))
		line("DTSTART:" + utc(a.Start))
		line("DTEND:" + utc(a.Start.Add(length)))
		line("SUMMARY:" + escape(a.Title))
		if a.Place != "" {
			line("LOCATION:" + escape(a.Place))
		}
		line("END:VEVENT")
	}
	line("END:VCALENDAR")
	return out.String()
}

func utc(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

var escapes = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`)

// escape is a text as a value: typed text can't end its line and begin another. Control characters have no place there.
func escape(text string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, escapes.Replace(text))
}

// maxLine is the most bytes of a line, without its end.
const maxLine = 75

// fold writes a line, a long one in several: each further one begins with a space.
func fold(out *strings.Builder, text string) {
	room := maxLine
	for len(text) > room {
		cut := room
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		out.WriteString(text[:cut] + "\r\n ")
		text, room = text[cut:], maxLine-1
	}
	out.WriteString(text + "\r\n")
}
