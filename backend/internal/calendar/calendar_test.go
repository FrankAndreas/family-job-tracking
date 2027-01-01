package calendar_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/frankandreas/family-job-tracking/backend/internal/calendar"
)

func at(text string) time.Time {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		panic(err)
	}
	return t
}

func TestFeed(t *testing.T) {
	got := calendar.Feed([]calendar.Appointment{{
		ID: 7, Start: at("2026-11-03T14:30:00+01:00"), Title: "Vorstellungsgespräch: Muster, Söhne; Co", Place: "Bern\\West\r\nEND:VEVENT",
	}, {ID: 8, Start: at("2026-11-04T07:00:00Z"), Title: "Schnupperlehre: Probe"}}, at("2026-11-01T09:00:00Z"))
	want := strings.Join([]string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Family Job Tracking//Termine//DE", "CALSCALE:GREGORIAN",
		"METHOD:PUBLISH", "X-WR-CALNAME:Bewerbungen", "REFRESH-INTERVAL;VALUE=DURATION:PT1H", "X-PUBLISHED-TTL:PT1H",
		"BEGIN:VEVENT", "UID:event-7@family-jobs", "DTSTAMP:20261101T090000Z", "DTSTART:20261103T133000Z",
		"DTEND:20261103T143000Z", `SUMMARY:Vorstellungsgespräch: Muster\, Söhne\; Co`, `LOCATION:Bern\\West\nEND:VEVENT`, "END:VEVENT",
		"BEGIN:VEVENT", "UID:event-8@family-jobs", "DTSTAMP:20261101T090000Z", "DTSTART:20261104T070000Z",
		"DTEND:20261104T080000Z", "SUMMARY:Schnupperlehre: Probe", "END:VEVENT",
		"END:VCALENDAR", "",
	}, "\r\n")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A line has at most 75 bytes (RFC 5545, 3.1), and no character is cut in two.
func TestFeedFoldsLongLines(t *testing.T) {
	title := strings.Repeat("ä€😀x", 40)
	got := calendar.Feed([]calendar.Appointment{{ID: 1, Start: at("2026-11-03T14:30:00Z"), Title: title}}, at("2026-11-01T09:00:00Z"))
	for _, line := range strings.Split(got, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) {
			t.Errorf("%d bytes: %q", len(line), line)
		}
	}
	if !strings.Contains(strings.ReplaceAll(got, "\r\n ", ""), "SUMMARY:"+title+"\r\n") {
		t.Errorf("unfolded, the title is another: %s", got)
	}
}
