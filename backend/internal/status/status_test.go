package status_test

// tests/test_status.py.

import (
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/status"
)

var now = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func ev(kind string, daysAgo int) status.Event {
	return status.Event{Type: kind, OccurredAt: now.Add(-time.Duration(daysAgo) * day)}
}

func events(e ...status.Event) []status.Event { return e }

func wantStatus(t *testing.T, want string, e ...status.Event) {
	t.Helper()
	if got := status.Derive(e); got != want {
		t.Errorf("Derive(%v) = %q, want %q", e, got, want)
	}
}

func TestNoEventsIsDraft(t *testing.T) {
	wantStatus(t, "draft")
	wantStatus(t, "draft", ev("note", 1))
}

func TestSentIsOpen(t *testing.T) {
	wantStatus(t, "open", ev("sent", 3), ev("followed_up", 1))
}

func TestAnyContactIsInContact(t *testing.T) {
	for _, contact := range []string{"reply_received", "mail_received", "call", "interview", "trial"} {
		wantStatus(t, "in_contact", ev("sent", 5), ev(contact, 2))
	}
}

func TestLatestClosingEventWins(t *testing.T) {
	wantStatus(t, "closed_rejection", ev("sent", 9), ev("rejection", 5))
	wantStatus(t, "closed_offer", ev("rejection", 5), ev("offer", 1))
	wantStatus(t, "closed_withdrawn", ev("offer", 5), ev("withdrawn", 1), ev("interview", 0))
}

func TestDueAfterFollowupDays(t *testing.T) {
	if !status.IsDue("open", false, events(ev("sent", 11)), 10, now) {
		t.Error("11 days: not due")
	}
	if status.IsDue("open", false, events(ev("sent", 9)), 10, now) {
		t.Error("9 days: due")
	}
	// More than followup_days, not as many
	if status.IsDue("open", false, events(ev("sent", 10)), 10, now) {
		t.Error("10 days: due")
	}
}

func TestNotDueWhenArchivedClosedOrDraft(t *testing.T) {
	sent := events(ev("sent", 30))
	if status.IsDue("open", true, sent, 10, now) || status.IsDue("closed_offer", false, sent, 10, now) ||
		status.IsDue("draft", false, nil, 10, now) {
		t.Error("due")
	}
}

func TestSnoozedUntilTheDay(t *testing.T) {
	today := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		until time.Time
		want  bool
	}{{time.Time{}, false}, {today.Add(-day), false}, {today, false}, {today.Add(day), true}} {
		if got := status.Snoozed(c.until, today); got != c.want {
			t.Errorf("until %v: %v", c.until, got)
		}
	}
}

func TestLatestAndDaysSince(t *testing.T) {
	last, ok := status.Latest(events(ev("sent", 5), ev("followed_up", 2)))
	if !ok || last.Type != "followed_up" {
		t.Errorf("latest %v %v", last, ok)
	}
	if _, ok := status.Latest(nil); ok {
		t.Error("a latest of none")
	}
	if got := status.DaysSince(now.Add(-2*day-3*time.Hour), now); got != 2 {
		t.Errorf("days %d", got)
	}
	// Python's max(0, ...) of an event still to come
	if got := status.DaysSince(now.Add(3*day), now); got != 0 {
		t.Errorf("days of the future %d", got)
	}
}

func TestNoPositionAndFilledCloseLikeARejection(t *testing.T) {
	for _, closing := range []string{"no_position", "position_filled"} {
		e := events(ev("sent", 9), ev(closing, 2))
		wantStatus(t, "closed_rejection", e...)
		if got, ok := status.Closing(e); !ok || got.Type != closing {
			t.Errorf("closing %v %v", got, ok)
		}
		if status.IsDue("closed_rejection", false, e, 1, now) {
			t.Error("due")
		}
	}
}

func TestClosingEventIsTheLatestClosingOne(t *testing.T) {
	if _, ok := status.Closing(events(ev("sent", 5))); ok {
		t.Error("a closing event of none")
	}
	if got, _ := status.Closing(events(ev("rejection", 5), ev("offer", 1), ev("note", 0))); got.Type != "offer" {
		t.Errorf("closing %v", got)
	}
}

// Python's max keeps the first of equal times.
func TestOfEqualTimesTheFirstCounts(t *testing.T) {
	e := events(ev("offer", 1), ev("rejection", 1))
	wantStatus(t, "closed_offer", e...)
	if last, _ := status.Latest(e); last.Type != "offer" {
		t.Errorf("latest %v", last)
	}
}

// A date typed wrong can be further back than a time.Duration reaches (292 years); Python counts its days all the same.
func TestDaysSinceADateFarBack(t *testing.T) {
	now := time.Date(2026, 10, 15, 5, 5, 0, 0, time.UTC)
	when := time.Date(999, 5, 1, 23, 30, 0, 0, time.UTC)
	if got := status.DaysSince(when, now); got != 375270 {
		t.Errorf("%d days", got)
	}
}
