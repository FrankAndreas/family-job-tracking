// Package status is status.py: an application's status from its timeline; it is never stored.
package status

import "time"

// Statuses are all there are, and Active those that may be followed up.
var (
	Statuses = []string{"draft", "open", "in_contact", "closed_offer", "closed_rejection", "closed_withdrawn"}
	Active   = []string{"open", "in_contact"}
)

// "No apprenticeship offered" and "already filled" end an application like a rejection; Closing tells them apart.
var closing = map[string]string{
	"offer":           "closed_offer",
	"rejection":       "closed_rejection",
	"no_position":     "closed_rejection",
	"position_filled": "closed_rejection",
	"withdrawn":       "closed_withdrawn",
}

var contact = map[string]bool{"reply_received": true, "mail_received": true, "call": true, "interview": true, "trial": true}

// Event is what the status needs of a timeline's entry. The rules take the events in the order of the database: of
// equal times the first counts, as with Python's max.
type Event struct {
	Type       string
	OccurredAt time.Time
}

// Latest is the last thing that happened; false of an empty timeline.
func Latest(events []Event) (Event, bool) {
	return latest(events, func(Event) bool { return true })
}

// Closing is the latest event that closed the application (offer, rejection and its kinds, withdrawn), if any.
func Closing(events []Event) (Event, bool) {
	return latest(events, func(e Event) bool { return closing[e.Type] != "" })
}

func latest(events []Event, counts func(Event) bool) (found Event, ok bool) {
	for _, e := range events {
		if counts(e) && (!ok || e.OccurredAt.After(found.OccurredAt)) {
			found, ok = e, true
		}
	}
	return found, ok
}

// Derive is the status of an application with these events.
func Derive(events []Event) string {
	if e, ok := Closing(events); ok {
		return closing[e.Type]
	}
	found := "draft"
	for _, e := range events {
		if contact[e.Type] {
			return "in_contact"
		}
		if e.Type == "sent" {
			found = "open"
		}
	}
	return found
}

// A day in microseconds, the finest a stored time has. Not a time.Duration: that ends after 292 years, and a date
// somebody typed wrong (0202 for 2020) is further back.
const day = int64(24 * time.Hour / time.Microsecond)

// DaysSince is the number of whole days from when to now, never below 0.
func DaysSince(when, now time.Time) int {
	return int(max(0, (now.UnixMicro()-when.UnixMicro())/day))
}

// Snoozed says whether the family wants to wait with following up until a day that is still to come; the zero time is
// none. Both are dates at midnight UTC, today the family's.
func Snoozed(until, today time.Time) bool { return today.Before(until) }

// IsDue says whether to follow up: still active, and nothing has happened for more than followupDays. quiet is an
// application that is archived or snoozed.
func IsDue(status string, quiet bool, events []Event, followupDays int, now time.Time) bool {
	if quiet || status != Active[0] && status != Active[1] {
		return false
	}
	last, ok := Latest(events)
	return ok && now.UnixMicro()-last.OccurredAt.UnixMicro() > int64(followupDays)*day
}
