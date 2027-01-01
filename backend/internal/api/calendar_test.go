package api_test

// The calendar feed: interviews and trial days for the phone's calendar, behind a secret link instead of a login.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
)

const myCalendar = "/api/me/calendar"

// feedPath makes a new link for the person and gives its path.
func feedPath(t *testing.T, c *apitest.Client) string {
	t.Helper()
	path, _ := c.Post(myCalendar, nil).Want(200).JSON()["path"].(string)
	if !regexp.MustCompile(`^/api/calendar/[A-Za-z0-9_-]{43}\.ics$`).MatchString(path) {
		t.Fatalf("the link's path is %q", path)
	}
	return path
}

func TestCalendarLinkIsMadeReplacedAndTakenAway(t *testing.T) {
	w := apitest.New(t)
	me, nobody := w.Client(w.Login(admin)), w.Client()
	if got := me.Get(myCalendar).Want(200).JSON(); got["path"] != nil {
		t.Errorf("a link nobody asked for: %v", got)
	}
	first := feedPath(t, me)
	if got := me.Get(myCalendar).Want(200).JSON(); got["path"] != first {
		t.Errorf("%v, want %s", got, first)
	}
	answer := nobody.Get(first).Want(200)
	if kind := answer.Header.Get("Content-Type"); kind != "text/calendar; charset=utf-8" {
		t.Errorf("Content-Type %q", kind)
	}
	if kept := answer.Header.Get("Cache-Control"); kept != "private, no-store" {
		t.Errorf("Cache-Control %q", kept)
	}
	second := feedPath(t, me)
	nobody.Get(first).Want(404)
	nobody.Get(second).Want(200)
	if got := me.Delete(myCalendar).Want(200).JSON(); got["path"] != nil {
		t.Errorf("after taking it away: %v", got)
	}
	nobody.Get(second).Want(404)
}

func TestCalendarNeedsARealLink(t *testing.T) {
	w := apitest.New(t)
	me, nobody := w.Client(w.Login(admin)), w.Client()
	path := feedPath(t, me)
	for _, wrong := range []string{
		"/api/calendar/.ics", "/api/calendar/x.ics", strings.TrimSuffix(path, ".ics"), strings.ToUpper(path[:20]) + path[20:],
		"/api/calendar/" + strings.Repeat("a", 43) + ".ics", "/api/calendar/%25.ics",
	} {
		if wrong != path {
			nobody.Get(wrong).Want(404)
		}
	}
	nobody.Get(myCalendar).Want(401)
	nobody.Post(myCalendar, nil).Want(401)
	nobody.Delete(myCalendar).Want(401)
}

// Each person has a link of their own; nobody else is told it, not even an admin.
func TestCalendarLinkIsPersonal(t *testing.T) {
	w := apitest.New(t)
	w.CreateUser("Sohn", false, nil)
	me, son := w.Client(w.Login(admin)), w.Client(w.Login("Sohn"))
	mine, his := feedPath(t, me), feedPath(t, son)
	if mine == his {
		t.Fatal("one link for two")
	}
	token := strings.TrimSuffix(strings.TrimPrefix(his, "/api/calendar/"), ".ics")
	for _, path := range []string{"/api/users", "/api/me", myCalendar} {
		if strings.Contains(string(me.Get(path).Want(200).Body), token) {
			t.Errorf("%s tells the admin the son's link", path)
		}
	}
	// Somebody the hub no longer lists has no calendar either
	w.Exec("UPDATE users SET is_active = 0 WHERE name = 'Sohn'")
	w.Client().Get(his).Want(404)
	w.Client().Get(mine).Want(200)
}

// From outside the page's address is the one the phone can use everywhere.
func TestCalendarSaysWhetherItIsAskedFromOutside(t *testing.T) {
	w := apitest.New(t)
	if got := w.Client(w.Login(admin)).Get(myCalendar).Want(200).JSON(); got["outside"] != false {
		t.Errorf("at home: %v", got)
	}
	// A calendar app behind the tunnel has no login at all
	path := feedPath(t, w.Client(w.Login(admin)))
	w.Client(apitest.Headers{"Cf-Connecting-Ip": "203.0.113.5"}).Get(path).Want(200)
}

func TestCalendarShowsTheAppointments(t *testing.T) {
	w := apitest.New(t)
	login := w.Login(admin)
	me := w.Client(login)
	feed := feedPath(t, me)
	shown := func() string { return string(w.Client().Get(feed).Want(200).Body) }

	muster := w.CreateApplication(login, "Muster AG", map[string]any{"location": "Bern", "notes": "geheim", "contact_name": "Frau Beispiel"})
	talk := w.AddEvent(login, muster["id"], apitest.Event{Type: "interview", OccurredAt: "2026-11-03T14:30:00+01:00", Note: "Zeugnis mitnehmen"})
	w.AddEvent(login, muster["id"], apitest.Event{Type: "trial", OccurredAt: "2026-11-10T07:00:00+01:00"})
	w.AddEvent(login, muster["id"], apitest.Event{Type: "call", OccurredAt: "2026-11-02T09:00:00+01:00"})
	got := shown()
	for _, want := range []string{"SUMMARY:Vorstellungsgespräch: Muster AG\r\nLOCATION:Bern\r\n", "DTSTART:20261103T133000Z",
		"SUMMARY:Schnupperlehre/Probetag: Muster AG", "DTSTART:20261110T060000Z"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
	if n := strings.Count(got, "BEGIN:VEVENT"); n != 2 {
		t.Errorf("%d entries", n)
	}
	for _, private := range []string{"geheim", "Zeugnis", "Beispiel"} {
		if strings.Contains(got, private) {
			t.Errorf("%q is in the feed", private)
		}
	}

	// Moved
	me.Patch("/api/events/"+apitest.ID(talk), map[string]any{"occurred_at": "2026-11-04T10:00:00+01:00"}).Want(200)
	if got = shown(); !strings.Contains(got, "DTSTART:20261104T090000Z") || strings.Contains(got, "20261103T133000Z") {
		t.Errorf("after moving it\n%s", got)
	}
	// A rejection cancels what would come after it; what was before stays
	rejection := w.AddEvent(login, muster["id"], apitest.Event{Type: "rejection", OccurredAt: "2026-11-05T09:00:00+01:00"})
	if got = shown(); strings.Contains(got, "Probetag") || !strings.Contains(got, "Vorstellungsgespräch") {
		t.Errorf("after the rejection\n%s", got)
	}
	// An offer doesn't
	me.Patch("/api/events/"+apitest.ID(rejection), map[string]any{"type": "offer"}).Want(200)
	if got = shown(); !strings.Contains(got, "Probetag") {
		t.Errorf("after the offer\n%s", got)
	}
	me.Patch(appPath(muster), map[string]any{"archived": true}).Want(200)
	if got = shown(); strings.Contains(got, "BEGIN:VEVENT") {
		t.Errorf("an archived application's\n%s", got)
	}
}
