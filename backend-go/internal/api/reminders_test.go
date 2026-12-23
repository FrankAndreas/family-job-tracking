package api_test

// The reminder through the app: the database is free while Resend is asked, and no secret gets out.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

func TestNoDatabaseWhileSending(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	w := apitest.New(t, configureResend(func(context.Context, string, []string, string, string, string) error {
		close(entered)
		<-release
		return nil
	}))
	me := w.Client(w.Login(admin))
	me.Patch("/api/me", map[string]any{"email": "papa@example.ch"}).Want(200)
	tested := make(chan int, 1)
	go func() { tested <- me.Post("/api/integrations/reminders/test", nil).Status }()
	<-entered
	answered := make(chan int, 1)
	go func() {
		me.Get("/api/integrations")
		me.Patch("/api/settings", map[string]any{"followup_days": 3})
		answered <- me.Get("/api/export").Status
	}()
	select {
	case status := <-answered:
		if status != 200 {
			t.Error(status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the app waits for Resend")
	}
	close(release)
	if status := <-tested; status != 204 {
		t.Error(status)
	}
}

// The test reminder's result is kept when the client is gone.
func TestATestReminderOutlivesItsClient(t *testing.T) {
	ctx, hangUp := context.WithCancel(context.Background())
	w := apitest.New(t, configureResend(func(sending context.Context, _ string, _ []string, _, _, _ string) error {
		hangUp()
		time.Sleep(20 * time.Millisecond)
		return sending.Err()
	}))
	headers := w.Login(admin)
	w.Client(headers).Patch("/api/me", map[string]any{"email": "papa@example.ch"}).Want(200)
	request := httptest.NewRequest("POST", "/api/integrations/reminders/test", nil).WithContext(ctx)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	answer := httptest.NewRecorder()
	w.Handler.ServeHTTP(answer, request)
	if answer.Code != 204 {
		t.Errorf("%d %s", answer.Code, answer.Body)
	}
	wantRows(t, w, "settings WHERE last_reminder_sent_at IS NOT NULL AND last_reminder_error IS NULL", 1)
}

func TestNoSecretsInLogs(t *testing.T) {
	const key, secret = "re_very_secret_key", "very-secret-inbound"
	// Resend that repeats the key back
	resend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, "you sent "+r.Header.Get("Authorization"))
	}))
	defer resend.Close()
	log := logged(t)
	// The real sender, against the server above
	w := apitest.New(t, func(d *api.Deps) {
		d.Settings.ResendAPIKey, d.Settings.MailFrom, d.Settings.InboundSecret = key, "jobs@example.ch", secret
		d.Reminders = &reminders.Service{URL: resend.URL}
	})
	me := w.Client(w.Login(admin))
	me.Patch("/api/me", map[string]any{"email": "papa@example.ch", "wants_reminders": true}).Want(200)
	w.CreateApplication(w.Login(admin), "Migros", nil)
	w.Exec(`INSERT INTO suggestions (url, url_key, company, position, location, note, status, decline_reason, source,
		created_at) VALUES ('https://jobs.ch/a', 'https://jobs.ch/a', '', '', '', '', 'open', '', 'app',
		'2026-10-01 10:00:00.000000')`)
	w.Clock.Set(time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
	me.Post("/api/integrations/reminders/test", nil).Want(502)
	if result, err := w.Reminders().RunOnce(t.Context()); result != "error" || err != nil {
		t.Fatal(result, err)
	}
	answers := [][]byte{
		me.Post("/api/integrations/reminders/test", nil).Want(502).Body,
		me.Get("/api/integrations").Want(200).Body,
		me.Get("/api/export").Want(200).Body,
		w.Client(apitest.Headers{"X-Inbound-Secret": "wrong"}).Post("/api/inbound", apitest.Raw("x")).Want(401).Body,
	}
	if !strings.Contains(log.String(), "Resend 403: you sent Bearer ***") {
		t.Errorf("logged %q", log)
	}
	for _, text := range append(answers, log.Bytes()) {
		if strings.Contains(string(text), key) || strings.Contains(string(text), secret) {
			t.Errorf("a secret in %q", text)
		}
	}
}
