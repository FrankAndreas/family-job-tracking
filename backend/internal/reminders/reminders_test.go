package reminders_test

// tests/test_reminders.py, and beyond it: Python's tables, restarts, the clock changes, stopping and Resend.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/reminders"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

var zurich = func() *time.Location {
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		panic(err)
	}
	return zone
}()

// local is a local (Zurich) wall-clock time as stored naive UTC.
func local(year int, month time.Month, day, hour, minute int) time.Time {
	return localtime.ToUTC(time.Date(year, month, day, hour, minute, 0, 0, time.UTC), zurich)
}

var (
	morning = local(2026, 10, 15, 6, 0)
	after   = local(2026, 10, 15, 7, 5)
)

type sent = reminders.Mail

type outbox struct {
	mu   sync.Mutex
	sent []sent
	fail bool
	// refused is an address that no mail reaches
	refused string
}

func (o *outbox) send(_ context.Context, mail reminders.Mail) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fail || slices.Contains(mail.To, o.refused) {
		return errors.New("Resend 422: invalid from")
	}
	o.sent = append(o.sent, mail)
	return nil
}

// to are the mails' recipients, those of one mail joined with a comma.
func (o *outbox) to() (out []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, mail := range o.sent {
		out = append(out, strings.Join(mail.To, ","))
	}
	return out
}

func (o *outbox) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.sent)
}

// world is a database, a clock, and a configured service that sends into the outbox.
type world struct {
	*apitest.World
	service *reminders.Service
	out     *outbox
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{World: apitest.New(t), out: &outbox{}}
	w.Clock.Set(after)
	w.service = w.another()
	return w
}

// another is a service as a restarted app makes it: nothing but the database is left.
func (w *world) another() *reminders.Service {
	settings := w.Settings
	settings.ResendAPIKey = "re_test"
	settings.MailFrom = "Bewerbungen <bewerbungen@example.ch>"
	settings.AppURL = "https://bewerbungen.example.ch"
	return &reminders.Service{DB: w.DB, Settings: settings, Now: w.Clock.Now, Send: w.out.send,
		Pause: time.Nanosecond}
}

func (w *world) run(at time.Time, want string) {
	w.T.Helper()
	w.Clock.Set(at)
	got, err := w.service.RunOnce(w.T.Context())
	if err != nil || got != want {
		w.T.Fatalf("at %s: %q %v, want %q", at, got, err, want)
	}
}

func (w *world) settings() (row q.Setting) {
	w.T.Helper()
	err := db.InTx(w.T.Context(), w.DB, func(tx *q.Queries) (err error) {
		row, err = db.Settings(w.T.Context(), tx)
		return err
	})
	if err != nil {
		w.T.Fatal(err)
	}
	return row
}

func at(t time.Time) stored.Time { return stored.Time{Time: t} }

func (w *world) application(company string, daysAgo int, kind string, archived bool) int64 {
	w.T.Helper()
	var id int64
	tag := strings.ToLower(string([]rune(company)[:min(4, len([]rune(company)))]))
	err := w.DB.QueryRow(`INSERT INTO applications (company, position, location, contact_name, contact_email,
		contact_phone, posting_url, channel, notes, mail_tag, archived, created_at)
		VALUES (?, '', '', '', '', '', '', 'email', '', ?, ?, ?) RETURNING id`,
		company, tag, archived, at(after)).Scan(&id)
	if err != nil {
		w.T.Fatal(err)
	}
	w.Exec("INSERT INTO events (application_id, occurred_at, type, note, created_at) VALUES (?, ?, ?, '', ?)",
		id, at(after.AddDate(0, 0, -daysAgo)), kind, at(after))
	return id
}

func (w *world) user(name, email string, wants bool) {
	w.T.Helper()
	var address any
	if email != "" {
		address = email
	}
	w.Exec(`INSERT INTO users (name, is_admin, email, wants_reminders, is_active, email_from_hub, created_at)
		VALUES (?, 0, ?, ?, 1, 0, ?)`, name, address, wants, at(after))
}

func (w *world) suggestion(url string, created time.Time, deadline, status, company string) {
	w.T.Helper()
	var day any
	if deadline != "" {
		day = deadline
	}
	w.Exec(`INSERT INTO suggestions (url, url_key, company, position, location, deadline, note, status, decline_reason,
		source, created_at) VALUES (?, ?, ?, '', '', ?, '', ?, '', 'app', ?)`,
		url, suggestions.NormalizeURL(url), company, day, status, at(created))
}

func (w *world) digest(now time.Time) (digest reminders.Digest) {
	w.T.Helper()
	err := db.InTx(w.T.Context(), w.DB, func(tx *q.Queries) (err error) {
		digest, err = reminders.BuildDigest(w.T.Context(), tx, now, zurich, stored.NullTime{})
		return err
	})
	if err != nil {
		w.T.Fatal(err)
	}
	return digest
}

func labels(items []reminders.SuggestionItem) []string {
	var out []string
	for _, item := range items {
		out = append(out, item.Label)
	}
	return out
}

func TestBuildDigest(t *testing.T) {
	w := newWorld(t)
	w.application("Migros", 15, "sent", false)
	w.application("Coop", 3, "sent", false)
	w.application("Lidl", 30, "sent", true)
	w.application("Aldi", 30, "rejection", false)
	w.Exec(`INSERT INTO emails (message_id, from_addr, to_addrs, subject, body_text, received_at, dismissed, created_at)
		VALUES ('<x@y>', '', '', '', '', ?, 0, ?)`, at(after), at(after))
	digest := w.digest(after)
	if len(digest.Due) != 1 || digest.Due[0].Company != "Migros" || digest.Due[0].Days != 15 {
		t.Errorf("due %+v", digest.Due)
	}
	if digest.InboxCount != 1 || digest.Empty() {
		t.Errorf("%+v", digest)
	}
}

// The day is the family's: at 23:30 UTC it is the next one in Zurich.
func TestDigestWaitsForTheSnooze(t *testing.T) {
	w := newWorld(t)
	id := w.application("Migros", 15, "sent", false)
	w.Exec("UPDATE applications SET snoozed_until = ? WHERE id = ?", after.AddDate(0, 0, 3).Format(time.DateOnly), id)
	late := time.Date(after.Year(), after.Month(), after.Day(), 23, 30, 0, 0, time.UTC)
	if digest := w.digest(late.AddDate(0, 0, 1)); len(digest.Due) != 0 {
		t.Errorf("the day before: %+v", digest.Due)
	}
	if digest := w.digest(late.AddDate(0, 0, 2)); len(digest.Due) != 1 {
		t.Errorf("on the day: %+v", digest.Due)
	}
}

func TestRenderWithAndWithoutLinks(t *testing.T) {
	w := newWorld(t)
	id := w.application("Migros", 15, "sent", false)
	digest := w.digest(after)
	subject, text, html := reminders.Render(digest, "https://bewerbungen.example.ch/")
	if subject != "Bewerbungen: 1 Nachfrage fällig" {
		t.Errorf("subject %q", subject)
	}
	url := "https://bewerbungen.example.ch/bewerbungen/" + apitest.ID(map[string]any{"id": float64(id)})
	if !strings.Contains(text, url) || !strings.Contains(html, url) ||
		!strings.Contains(text, "15 Tage seit dem letzten Kontakt") {
		t.Errorf("text %q, html %q", text, html)
	}
	if _, plain, _ := reminders.Render(digest, ""); strings.Contains(plain, "http") {
		t.Errorf("without links: %q", plain)
	}
}

func TestRunOnceNotConfigured(t *testing.T) {
	w := newWorld(t)
	w.service.Settings.MailFrom = ""
	w.run(after, "not_configured")
}

func TestRunOnceSendsOncePerDay(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.user("Sohn", "sohn@example.ch", true)
	w.user("Mama", "mama@example.ch", false)
	w.application("Migros", 15, "sent", false)
	w.run(morning, "not_due")
	w.run(after, "sent")
	// Each their own: nobody sees the others' addresses
	if got := w.out.to(); !reflect.DeepEqual(got, []string{"papa@example.ch", "sohn@example.ch"}) {
		t.Fatalf("sent to %q", got)
	}
	first, second := w.out.sent[0], w.out.sent[1]
	if first.From != "Bewerbungen <bewerbungen@example.ch>" || first.Text != second.Text || first.Key == second.Key {
		t.Errorf("sent %+v and %+v", first, second)
	}
	w.run(after.Add(time.Hour), "not_due")
	if w.out.count() != 2 {
		t.Errorf("%d mails", w.out.count())
	}
	row := w.settings()
	if row.LastReminderDate.String != "2026-10-15" || !row.LastReminderSentAt.V.Time.Equal(after) {
		t.Errorf("stored %+v", row)
	}
}

func TestEmptyDigestSendsNothing(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.run(after, "empty")
	if w.out.count() != 0 || w.settings().LastReminderDate.String != "2026-10-15" {
		t.Errorf("%d mails, %+v", w.out.count(), w.settings())
	}
}

func TestNoRecipients(t *testing.T) {
	w := newWorld(t)
	w.application("Migros", 15, "sent", false)
	w.run(after, "no_recipients")
}

func TestFailureIsRecordedAndRetried(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	w.out.fail = true
	w.run(after, "error")
	row := w.settings()
	if !strings.Contains(row.LastReminderError.String, "Resend 422") || row.LastReminderDate.Valid ||
		!row.LastReminderAttemptAt.V.Time.Equal(after) || row.LastReminderSentAt.Valid {
		t.Errorf("stored %+v", row)
	}
	w.out.fail = false
	w.run(after.Add(15*time.Minute), "sent")
	if w.settings().LastReminderError.Valid {
		t.Errorf("the error stays: %+v", w.settings())
	}
}

// One address that fails keeps nobody else from their mail, and only that one is tried again, also after a restart and
// when there is more to tell by then.
func TestOnlyTheFailedRecipientIsRetried(t *testing.T) {
	w := newWorld(t)
	w.user("Mama", "mama@example.ch", true)
	w.user("Papa", "papa@example.ch", true)
	w.user("Sohn", "sohn@example.ch", true)
	w.suggestion("https://jobs.ch/1", morning, "", "open", "Migros")
	w.out.refused = "papa@example.ch"
	w.run(after, "error")
	if got := w.out.to(); !reflect.DeepEqual(got, []string{"mama@example.ch", "sohn@example.ch"}) {
		t.Fatalf("sent to %q", got)
	}
	if row := w.settings(); row.LastReminderDate.Valid || row.LastReminderError.String != "An Papa: Resend 422: invalid from" {
		t.Errorf("stored %+v", row)
	}
	w.suggestion("https://jobs.ch/2", after.Add(time.Minute), "", "open", "Coop")
	w.service = w.another()
	w.run(after.Add(15*time.Minute), "error")
	if w.out.count() != 2 {
		t.Fatalf("sent again to %q", w.out.to())
	}
	// The next day the others hear only of what is new to them, Papa of all
	next := after.AddDate(0, 0, 1)
	w.run(next, "error")
	if got := w.out.sent[2:]; len(got) != 2 || strings.Contains(got[0].Text, "Migros") || !strings.Contains(got[0].Text, "Coop") {
		t.Fatalf("the next day %+v", got)
	}
	w.out.refused = ""
	w.run(next.Add(15*time.Minute), "sent")
	last := w.out.sent[w.out.count()-1]
	if w.out.count() != 5 || last.To[0] != "papa@example.ch" || !strings.Contains(last.Text, "Migros") || !strings.Contains(last.Text, "Coop") {
		t.Errorf("then %q, last %+v", w.out.to(), last)
	}
	if row := w.settings(); row.LastReminderDate.String != "2026-10-16" || row.LastReminderError.Valid {
		t.Errorf("stored %+v", row)
	}
}

// The one whose mail failed doesn't want it any more: the day is done, and its error gone.
func TestTheFailedRecipientLeaves(t *testing.T) {
	w := newWorld(t)
	w.user("Mama", "mama@example.ch", true)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	w.out.refused = "papa@example.ch"
	w.run(after, "error")
	w.Exec("UPDATE users SET wants_reminders = 0 WHERE name = 'Papa'")
	w.run(after.Add(15*time.Minute), "empty")
	row := w.settings()
	if w.out.count() != 1 || row.LastReminderDate.String != "2026-10-15" || row.LastReminderError.Valid ||
		!row.LastReminderSentAt.V.Time.Equal(after) {
		t.Errorf("%d mails, stored %+v", w.out.count(), row)
	}
}

// Stopping between two mails: the first counts, the second goes out after the start.
func TestStoppingBetweenTwoMails(t *testing.T) {
	w, h := due(t)
	w.user("Sohn", "sohn@example.ch", true)
	done := make(chan error, 1)
	go func() {
		_, err := w.service.RunOnce(context.Background())
		done <- err
	}()
	wait(t, h.entered)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.service.Shutdown(context.Background())
	}()
	time.Sleep(50 * time.Millisecond)
	close(h.release)
	wait(t, stopped)
	if err := wait(t, done); err == nil {
		t.Error("no error")
	}
	if row := w.settings(); row.LastReminderDate.Valid || row.LastReminderError.Valid {
		t.Errorf("stored %+v", row)
	}
	w.service = w.another()
	w.run(after.Add(time.Minute), "sent")
	if got := w.out.to(); !reflect.DeepEqual(got, []string{"sohn@example.ch"}) {
		t.Errorf("after the start sent to %q", got)
	}
}

func TestNextRun(t *testing.T) {
	w := newWorld(t)
	row := w.settings()
	next := func(now time.Time) time.Time {
		t.Helper()
		found, err := reminders.NextRun(row, now, zurich)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	// Due today and not done: now
	if got := next(morning); !got.Equal(local(2026, 10, 15, 7, 0)) {
		t.Errorf("morning %s", got)
	}
	row.LastReminderDate.String, row.LastReminderDate.Valid = "2026-10-15", true
	if got := next(after); !got.Equal(local(2026, 10, 16, 7, 0)) {
		t.Errorf("after %s", got)
	}
}

func TestSendTestRequiresEmail(t *testing.T) {
	w := newWorld(t)
	admin := &auth.User{ID: 1, Name: "Admin"}
	var refused *reminders.Refused
	if err := w.service.SendTest(t.Context(), admin); !errors.As(err, &refused) {
		t.Fatalf("without an address: %v", err)
	}
	address := "papa@example.ch"
	admin.Email = &address
	if err := w.service.SendTest(t.Context(), admin); err != nil {
		t.Fatal(err)
	}
	first := w.out.sent[0]
	if !strings.HasPrefix(first.Subject, "[Test] ") || !reflect.DeepEqual(first.To, []string{address}) {
		t.Errorf("sent %+v", first)
	}
	// Each test goes out, so it has no key; and it counts as a try, not as a reminder
	row := w.settings()
	if first.Key != "" || !row.LastReminderAttemptAt.V.Time.Equal(after) || row.LastReminderSentAt.Valid || row.LastReminderDate.Valid {
		t.Errorf("key %q, stored %+v", first.Key, row)
	}
}

// What is new since the last daily reminder stays new after a test.
func TestATestLeavesSuggestionsNew(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.suggestion("https://example.com/1", morning, "", "open", "Migros")
	address := "papa@example.ch"
	if err := w.service.SendTest(t.Context(), &auth.User{Email: &address}); err != nil {
		t.Fatal(err)
	}
	w.run(after, "sent")
	if got := w.out.sent[1].Text; !strings.Contains(got, "Migros") {
		t.Errorf("the daily reminder says %q", got)
	}
}

// A reminder that went out but couldn't be stored isn't sent again; its result is stored as soon as that works.
func TestAnUnsavedReminderIsNotSentAgain(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	w.Exec(`CREATE TRIGGER full BEFORE UPDATE ON settings BEGIN SELECT RAISE(FAIL, 'disk full'); END`)
	for i := range 3 {
		w.Clock.Set(after.Add(time.Duration(i) * reminders.CheckInterval))
		if _, err := w.service.RunOnce(t.Context()); err == nil {
			t.Fatal("no error")
		}
	}
	w.Exec("DROP TRIGGER full")
	w.run(after.Add(time.Hour), "not_due")
	row := w.settings()
	if w.out.count() != 1 || row.LastReminderDate.String != "2026-10-15" || !row.LastReminderSentAt.V.Time.Equal(after) {
		t.Errorf("sent %d times, stored %+v", w.out.count(), row)
	}
	w.run(after.AddDate(0, 0, 1), "sent")
}

// The same reminder of the same day has the same key, also after a restart: Resend sends it once.
func TestADailyReminderHasItsKey(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	again := func(at time.Time) string {
		w.Exec("UPDATE settings SET last_reminder_date = NULL")
		w.Exec("UPDATE users SET last_reminder_sent_at = NULL")
		w.service = w.another()
		w.run(at, "sent")
		return w.out.sent[w.out.count()-1].Key
	}
	first := again(after)
	if first == "" || len(first) > 256 || again(after.Add(time.Hour)) != first {
		t.Errorf("keys of one day: %q", w.out.sent)
	}
	if again(after.AddDate(0, 0, 1)) == first {
		t.Error("the next day has the same key")
	}
	w.application("Coop", 20, "sent", false)
	if again(after) == first {
		t.Error("another text has the same key")
	}
}

type captured struct {
	url     string
	method  string
	headers http.Header
	body    map[string]any
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResendSendPostsJson(t *testing.T) {
	var got captured
	service := &reminders.Service{Transport: transport(func(r *http.Request) (*http.Response, error) {
		got = captured{url: r.URL.String(), method: r.Method, headers: r.Header.Clone()}
		if err := json.NewDecoder(r.Body).Decode(&got.body); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id": "1"}`))}, nil
	})}
	service.Settings.ResendAPIKey = "re_test"
	err := service.Resend(t.Context(), reminders.Mail{From: "a@example.ch", To: []string{"b@example.ch"},
		Subject: "Betreff", Text: "Text", HTML: "<p>Text</p>", Key: "daily-reminder/1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.url != "https://api.resend.com/emails" || got.method != "POST" {
		t.Errorf("%s %s", got.method, got.url)
	}
	for name, want := range map[string]string{"Authorization": "Bearer re_test", "Content-Type": "application/json",
		"Idempotency-Key": "daily-reminder/1", "User-Agent": "family-job-tracking", "Accept-Encoding": "identity"} {
		if got.headers.Get(name) != want {
			t.Errorf("%s: %q", name, got.headers.Get(name))
		}
	}
	want := map[string]any{"from": "a@example.ch", "to": []any{"b@example.ch"}, "subject": "Betreff", "text": "Text",
		"html": "<p>Text</p>"}
	if !reflect.DeepEqual(got.body, want) {
		t.Errorf("body %v", got.body)
	}
}

// Resend's refusals, with a local server in its place.
func TestResendRefusals(t *testing.T) {
	var redirected bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/long":
			w.WriteHeader(422)
			io.WriteString(w, strings.Repeat("ü", 400))
		case "/broken":
			w.WriteHeader(500)
			io.WriteString(w, "a\xff\xfe\xc3b\xed\xa0\x80\xf0\x9f")
		case "/echo":
			w.WriteHeader(401)
			io.WriteString(w, "bad key "+r.Header.Get("Authorization"))
		case "/moved":
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		case "/elsewhere":
			redirected = true
		case "/endless":
			w.WriteHeader(200)
			for range 10000 {
				if _, err := io.WriteString(w, strings.Repeat("x", 1000)); err != nil {
					return
				}
			}
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
	}))
	defer server.Close()
	send := func(url string) string {
		service := &reminders.Service{URL: url, Timeout: 200 * time.Millisecond}
		service.Settings.ResendAPIKey = "re_very_secret"
		if err := service.Resend(t.Context(), reminders.Mail{From: "a@example.ch", To: []string{"b@example.ch"}, Subject: "s", Text: "t", HTML: "h"}); err != nil {
			return err.Error()
		}
		return ""
	}
	for path, want := range map[string]string{
		"/long":    "Resend 422: " + strings.Repeat("ü", 300),
		"/broken":  "Resend 500: a\ufffd\ufffd\ufffdb\ufffd\ufffd\ufffd\ufffd",
		"/echo":    "Resend 401: bad key Bearer ***",
		"/moved":   "Resend 307: ",
		"/endless": "",
		"/":        "",
	} {
		if got := send(server.URL + path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if redirected {
		t.Error("a redirect was followed")
	}
	for _, url := range []string{server.URL + "/slow", "http://127.0.0.1:1/emails"} {
		got := send(url)
		if !strings.HasPrefix(got, "Resend nicht erreichbar: ") || strings.Contains(got, "re_very_secret") {
			t.Errorf("%s: %q", url, got)
		}
	}
}

// A key that is no header value is in no error text.
func TestAKeyThatCannotBeSentIsNotNamed(t *testing.T) {
	service := &reminders.Service{URL: "http://127.0.0.1:1/emails"}
	service.Settings.ResendAPIKey = "re_very\nsecret"
	err := service.Resend(t.Context(), reminders.Mail{From: "a@example.ch", Subject: "s", Text: "t", HTML: "h"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("%v", err)
	}
}

func TestDigestListsNewAndSoonDueSuggestions(t *testing.T) {
	w := newWorld(t)
	w.settings()
	w.Exec("UPDATE settings SET last_reminder_sent_at = ?", at(after.AddDate(0, 0, -1)))
	w.suggestion("https://jobs.ch/new", after.Add(-2*time.Hour), "", "open", "Neu AG")
	w.suggestion("https://jobs.ch/old-soon", after.AddDate(0, 0, -5), "2026-10-20", "open", "")
	w.suggestion("https://jobs.ch/new-soon", after.Add(-time.Hour), "2026-10-16", "open", "Morgen AG")
	w.suggestion("https://jobs.ch/new-later", after.Add(-time.Hour), "2026-10-30", "open", "Später AG")
	w.suggestion("https://jobs.ch/old-later", after.AddDate(0, 0, -5), "2026-10-30", "open", "")
	w.suggestion("https://jobs.ch/old-passed", after.AddDate(0, 0, -5), "2026-10-14", "open", "")
	w.suggestion("https://jobs.ch/declined", after.Add(-2*time.Hour), "", "declined", "")
	digest := w.digest(after)
	if !reflect.DeepEqual(labels(digest.NewSuggestions), []string{"Neu AG", "Später AG"}) ||
		!reflect.DeepEqual(labels(digest.DeadlineSoon), []string{"Morgen AG", "jobs.ch"}) ||
		digest.DeadlineSoon[1].Deadline.Format("2006-01-02") != "2026-10-20" || digest.Empty() {
		t.Errorf("%+v", digest)
	}
}

func TestAllOpenSuggestionsAreNewBeforeTheFirstReminder(t *testing.T) {
	w := newWorld(t)
	w.suggestion("https://jobs.ch/a", after.AddDate(0, 0, -30), "", "open", "")
	if got := w.digest(after).NewSuggestions; len(got) != 1 {
		t.Errorf("%+v", got)
	}
}

func TestOldSuggestionsWithoutNearDeadlineSendNothing(t *testing.T) {
	w := newWorld(t)
	w.settings()
	w.Exec("UPDATE settings SET last_reminder_sent_at = ?", at(after.AddDate(0, 0, -1)))
	w.suggestion("https://jobs.ch/a", after.AddDate(0, 0, -5), "", "open", "")
	if digest := w.digest(after); !digest.Empty() {
		t.Errorf("%+v", digest)
	}
}

func TestRenderSuggestionsAndSubjectPriority(t *testing.T) {
	deadline := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	soon := reminders.SuggestionItem{ID: 1, Label: "Migros – Koch", Deadline: &deadline}
	fresh := reminders.SuggestionItem{ID: 2, Label: "jobs.ch"}
	subject, text, html := reminders.Render(reminders.Digest{InboxCount: 1,
		NewSuggestions: []reminders.SuggestionItem{fresh}, DeadlineSoon: []reminders.SuggestionItem{soon}},
		"https://app.example.ch")
	if subject != "Bewerbungen: Frist läuft ab" || !strings.Contains(text, "Migros – Koch (Frist 20.10.2026)") ||
		!strings.Contains(text, "jobs.ch") || !strings.Contains(text, "https://app.example.ch/vorschlaege") ||
		!strings.Contains(html, "Vorschläge") {
		t.Errorf("%q %q %q", subject, text, html)
	}
	subject, _, _ = reminders.Render(reminders.Digest{InboxCount: 1,
		NewSuggestions: []reminders.SuggestionItem{fresh, fresh}}, "")
	if subject != "Bewerbungen: 2 neue Vorschläge" {
		t.Error(subject)
	}
	subject, _, _ = reminders.Render(reminders.Digest{NewSuggestions: []reminders.SuggestionItem{fresh}}, "")
	if subject != "Bewerbungen: 1 neuer Vorschlag" {
		t.Error(subject)
	}
}

// Python's tables (scripts/python-values.py)

func table(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type itemCase struct {
	ID       int64   `json:"id"`
	Label    string  `json:"label"`
	Deadline *string `json:"deadline"`
}

type digestCase struct {
	Due []struct {
		ID                int64
		Company, Position string
		Days              int
	}
	InboxCount          int64      `json:"inbox_count"`
	New                 []itemCase `json:"new"`
	Soon                []itemCase `json:"soon"`
	AppURL              string     `json:"app_url"`
	Subject, Text, HTML string
	Now                 string
	Since               *string
	Days                int
}

func wantMail(t *testing.T, i int, digest reminders.Digest, c digestCase) {
	t.Helper()
	subject, text, html := reminders.Render(digest, c.AppURL)
	if subject != c.Subject || text != c.Text || html != c.HTML {
		t.Errorf("case %d:\n%q\n%q\n%q\nwant\n%q\n%q\n%q", i, subject, text, html, c.Subject, c.Text, c.HTML)
	}
}

func items(t *testing.T, cases []itemCase) []reminders.SuggestionItem {
	t.Helper()
	var out []reminders.SuggestionItem
	for _, c := range cases {
		item := reminders.SuggestionItem{ID: c.ID, Label: c.Label}
		if c.Deadline != nil {
			day, err := time.Parse("2006-01-02", *c.Deadline)
			if err != nil {
				t.Fatal(err)
			}
			item.Deadline = &day
		}
		out = append(out, item)
	}
	return out
}

func TestRenderIsPythons(t *testing.T) {
	var cases struct{ Render []digestCase }
	table(t, "render.json", &cases)
	if len(cases.Render) < 12 {
		t.Fatalf("%d cases", len(cases.Render))
	}
	for i, c := range cases.Render {
		digest := reminders.Digest{InboxCount: c.InboxCount, NewSuggestions: items(t, c.New),
			DeadlineSoon: items(t, c.Soon)}
		for _, d := range c.Due {
			digest.Due = append(digest.Due, reminders.DueItem{ID: d.ID, Company: d.Company, Position: d.Position, Days: d.Days})
		}
		wantMail(t, i, digest, c)
	}
}

func parseNaive(t *testing.T, text string) time.Time {
	t.Helper()
	found, err := time.Parse("2006-01-02T15:04:05.999999", text)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestDigestsAreTheOnesPythonBuilds(t *testing.T) {
	var cases struct {
		Digests    []digestCase
		Recipients []string
	}
	table(t, "digests.json", &cases)
	var export struct{ World []string }
	raw, err := os.ReadFile("../export/testdata/export.json")
	if err == nil {
		err = json.Unmarshal(raw, &export)
	}
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t)
	// The start makes the settings row, which the statements bring themselves
	w.Exec("DELETE FROM settings")
	for _, statement := range export.World {
		w.Exec(statement)
	}
	for i, c := range cases.Digests {
		var since any
		if c.Since != nil {
			since = at(parseNaive(t, *c.Since))
		}
		w.Exec("UPDATE settings SET last_reminder_sent_at = ?, followup_days = ?", since, c.Days)
		wantMail(t, i, w.digest(parseNaive(t, c.Now)), c)
	}
	var found []string
	err = db.InTx(t.Context(), w.DB, func(tx *q.Queries) (err error) {
		found, err = reminders.Recipients(t.Context(), tx)
		return err
	})
	if err != nil || !reflect.DeepEqual(found, cases.Recipients) {
		t.Errorf("recipients %v %v, want %v", found, err, cases.Recipients)
	}
}

func TestScheduleIsPythons(t *testing.T) {
	var cases struct{ Schedule [][]any }
	table(t, "schedule.json", &cases)
	for _, c := range cases.Schedule {
		row := q.Setting{ReminderTime: c[1].(string)}
		if last, ok := c[2].(string); ok {
			row.LastReminderDate.String, row.LastReminderDate.Valid = last, true
		}
		now := parseNaive(t, c[0].(string))
		due, err := reminders.IsDue(row, now, zurich)
		next, err2 := reminders.NextRun(row, now, zurich)
		if err != nil || err2 != nil || due != c[3].(bool) || !next.Equal(parseNaive(t, c[4].(string))) {
			t.Errorf("%v: due %v next %s %v %v", c, due, next, err, err2)
		}
	}
}

// Sent, restarted: not sent again. Failed, restarted: sent.
func TestRestartAtReminderTime(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	w.run(local(2026, 10, 15, 7, 0), "sent")
	w.service = w.another()
	w.run(local(2026, 10, 15, 7, 0), "not_due")
	w.run(local(2026, 10, 15, 23, 59), "not_due")
	w.out.fail = true
	w.run(local(2026, 10, 16, 7, 0), "error")
	w.service, w.out.fail = w.another(), false
	w.run(local(2026, 10, 16, 7, 1), "sent")
	if w.out.count() != 2 {
		t.Errorf("%d mails", w.out.count())
	}
}

// Around midnight and both clock changes: once a day, whatever the clock does.
func TestReminderDays(t *testing.T) {
	utc := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
	}
	type step struct {
		at   time.Time
		want string
	}
	for name, c := range map[string]struct {
		reminder string
		steps    []step
	}{
		"07:00 in spring": {"07:00", []step{{utc(3, 29, 4, 59), "not_due"}, {utc(3, 29, 5, 0), "sent"},
			{utc(3, 29, 5, 15), "not_due"}}},
		"07:00 in autumn": {"07:00", []step{{utc(10, 25, 5, 59), "not_due"}, {utc(10, 25, 6, 0), "sent"},
			{utc(10, 25, 6, 15), "not_due"}}},
		// 02:30 doesn't exist: the clock jumps from 01:59 to 03:00
		"02:30 skipped": {"02:30", []step{{utc(3, 29, 0, 59), "not_due"}, {utc(3, 29, 1, 0), "sent"},
			{utc(3, 29, 1, 30), "not_due"}}},
		// 02:30 comes twice: the first one sends, the second doesn't
		"02:30 twice": {"02:30", []step{{utc(10, 25, 0, 29), "not_due"}, {utc(10, 25, 0, 30), "sent"},
			{utc(10, 25, 1, 0), "not_due"}, {utc(10, 25, 1, 30), "not_due"}}},
		"23:59": {"23:59", []step{{utc(10, 15, 21, 58), "not_due"}, {utc(10, 15, 21, 59), "sent"},
			{utc(10, 15, 22, 1), "not_due"}, {utc(10, 16, 21, 59), "sent"}}},
		"00:01": {"00:01", []step{{utc(10, 15, 22, 0), "not_due"}, {utc(10, 15, 22, 1), "sent"},
			{utc(10, 16, 21, 59), "not_due"}, {utc(10, 16, 22, 1), "sent"}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.user("Papa", "papa@example.ch", true)
			w.application("Migros", 400, "sent", false)
			w.settings()
			w.Exec("UPDATE settings SET reminder_time = ?", c.reminder)
			for _, step := range c.steps {
				w.run(step.at, step.want)
			}
		})
	}
}

// hold is a sender that waits until it is released, or its context ends.
type hold struct {
	entered, release chan struct{}
}

func newHold() hold { return hold{make(chan struct{}, 10), make(chan struct{})} }

func (h hold) send(ctx context.Context, _ reminders.Mail) error {
	h.entered <- struct{}{}
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return errors.New("Resend nicht erreichbar: " + ctx.Err().Error())
	}
}

func wait[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing after 5 seconds")
		panic("unreachable")
	}
}

func due(t *testing.T) (*world, hold) {
	t.Helper()
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	h := newHold()
	w.service.Send = h.send
	return w, h
}

// A test reminder and the daily run never send at once, and settings saved meanwhile stay.
func TestOneSendAtATime(t *testing.T) {
	w, h := due(t)
	address := "papa@example.ch"
	tested := make(chan error, 1)
	ctx, hangUp := context.WithCancel(t.Context())
	go func() { tested <- w.service.SendTest(ctx, &auth.User{Email: &address}) }()
	wait(t, h.entered)
	// A client that hangs up cancels nothing
	hangUp()
	daily := make(chan string, 1)
	go func() {
		result, _ := w.service.RunOnce(t.Context())
		daily <- result
	}()
	select {
	case <-h.entered:
		t.Fatal("two at once")
	case <-time.After(50 * time.Millisecond):
	}
	w.Exec("UPDATE settings SET followup_days = 3, reminder_time = '06:00', inbound_address = 'neu@example.ch'")
	h.release <- struct{}{}
	if err := wait(t, tested); err != nil {
		t.Fatal(err)
	}
	wait(t, h.entered)
	w.Exec("UPDATE settings SET followup_days = 4")
	h.release <- struct{}{}
	if got := wait(t, daily); got != "sent" {
		t.Fatal(got)
	}
	row := w.settings()
	if row.FollowupDays != 4 || row.ReminderTime != "06:00" || row.InboundAddress != "neu@example.ch" ||
		row.LastReminderDate.String != "2026-10-15" || !row.LastReminderSentAt.Valid {
		t.Errorf("%+v", row)
	}
}

// Two checks at once send one mail: the second decides again after the first.
func TestTheDailyRunDecidesAfterItGotTheLock(t *testing.T) {
	w, h := due(t)
	results := make(chan string, 2)
	for range 2 {
		go func() {
			result, _ := w.service.RunOnce(t.Context())
			results <- result
		}()
	}
	wait(t, h.entered)
	time.Sleep(20 * time.Millisecond)
	close(h.release)
	got := []string{wait(t, results), wait(t, results)}
	if !(got[0] == "sent" && got[1] == "not_due" || got[0] == "not_due" && got[1] == "sent") {
		t.Errorf("%v", got)
	}
}

// Stopping: a mail on its way gets the time there is, and its result is stored.
func TestStoppingWaitsForTheMail(t *testing.T) {
	w, h := due(t)
	ctx, stop := context.WithCancel(t.Context())
	looped := make(chan struct{})
	go func() {
		defer close(looped)
		w.service.Loop(ctx)
	}()
	wait(t, h.entered)
	stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		w.service.Shutdown(grace)
	}()
	select {
	case <-stopped:
		t.Fatal("stopped while a mail was on its way")
	case <-time.After(50 * time.Millisecond):
	}
	h.release <- struct{}{}
	wait(t, stopped)
	wait(t, looped)
	if row := w.settings(); row.LastReminderDate.String != "2026-10-15" || row.LastReminderError.Valid {
		t.Errorf("%+v", row)
	}
	// Nothing new is sent after it
	address := "papa@example.ch"
	if err := w.service.SendTest(t.Context(), &auth.User{Email: &address}); err == nil {
		t.Error("sent while stopping")
	}
}

// The time is over: the send is cancelled, stays "not sent", and is tried again after the start.
func TestStoppingCancelsAMailThatTakesTooLong(t *testing.T) {
	w, h := due(t)
	result := make(chan string, 1)
	go func() {
		found, _ := w.service.RunOnce(context.Background())
		result <- found
	}()
	wait(t, h.entered)
	over, cancel := context.WithCancel(context.Background())
	cancel()
	w.service.Shutdown(over)
	// Stored by the time Shutdown returns: the database is closed next
	row := w.settings()
	if row.LastReminderDate.Valid || !row.LastReminderAttemptAt.Valid ||
		!strings.Contains(row.LastReminderError.String, "canceled") {
		t.Errorf("%+v", row)
	}
	if got := wait(t, result); got != "error" {
		t.Error(got)
	}
	w.service = w.another()
	w.run(after.Add(time.Minute), "sent")
}

// What is stored of an error is 500 characters, not bytes.
func TestAStoredErrorIsCutByCharacters(t *testing.T) {
	w, _ := due(t)
	w.service.Send = func(context.Context, reminders.Mail) error {
		return errors.New(strings.Repeat("ü", 600))
	}
	w.run(after, "error")
	if got := w.settings().LastReminderError.String; got != "An Papa: "+strings.Repeat("ü", 491) {
		t.Errorf("%d bytes", len(got))
	}
}

// A time shortly before midnight is met: the check before it waits only until then.
func TestAReminderShortlyBeforeMidnight(t *testing.T) {
	w := newWorld(t)
	w.user("Papa", "papa@example.ch", true)
	w.application("Migros", 15, "sent", false)
	w.Exec("UPDATE settings SET reminder_time = '23:55'")
	w.run(local(2026, 10, 15, 23, 52), "not_due")
	wait, err := w.service.UntilNext(t.Context())
	if err != nil || wait <= 3*time.Minute || wait > 4*time.Minute {
		t.Fatalf("waits %v, %v", wait, err)
	}
	w.run(w.Clock.Now().Add(wait), "sent")
	if wait, err = w.service.UntilNext(t.Context()); err != nil || wait != reminders.CheckInterval {
		t.Errorf("then waits %v, %v", wait, err)
	}
	w.out.fail = true
	w.run(local(2026, 10, 16, 23, 56), "error")
	if wait, err = w.service.UntilNext(t.Context()); err != nil || wait != reminders.CheckInterval {
		t.Errorf("after a failure waits %v, %v", wait, err)
	}
}
