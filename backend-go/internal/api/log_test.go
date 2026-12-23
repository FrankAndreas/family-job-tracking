package api_test

// What gets logged names no file, path, link or address: those can name the family's applications and contacts.

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

var sentForm = url.Values{"type": {"sent"}, "occurred_at": {"2026-10-01T10:00:00"}}

func wantNotLogged(t *testing.T, log string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(log, secret) {
			t.Errorf("the log says %q: %s", secret, log)
		}
	}
}

func TestLogOfAnEventWhoseFileCannotBeSavedNamesNoFile(t *testing.T) {
	log := logged(t)
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	// A file where the company's folder belongs
	if err := os.MkdirAll(w.FilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.FilesDir, "migros"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	me.PostForm(appPath(app)+"/events", sentForm, pdfFile("Zeugnis.pdf", "x")).Want(500)
	if !strings.Contains(log.String(), "level=ERROR") {
		t.Errorf("not logged: %q", log)
	}
	wantNotLogged(t, log.String(), "migros", "Zeugnis", w.FilesDir)
}

func TestLogOfAFileThatIsLeftNamesNoFile(t *testing.T) {
	log := logged(t)
	var folder string
	// The clock is read after the files are saved: from then on nothing can be removed from their folder
	w := apitest.New(t, func(d *api.Deps) {
		d.Now = func() time.Time {
			if found, _ := filepath.Glob(filepath.Join(folder, "*Zeugnis*")); len(found) > 0 {
				_ = os.Chmod(folder, 0o555)
			}
			return time.Now()
		}
	})
	me := w.Client(w.Login(admin))
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	folder = filepath.Join(w.FilesDir, "migros")
	if os.Geteuid() == 0 {
		t.Skip("root writes into every folder")
	}
	t.Cleanup(func() { _ = os.Chmod(folder, fs.ModePerm) })
	failOn(w, "INSERT", "events")
	me.PostForm(appPath(app)+"/events", sentForm, pdfFile("Zeugnis.pdf", "x")).Want(500)
	if !strings.Contains(log.String(), "is left") {
		t.Fatalf("not logged: %q", log)
	}
	wantNotLogged(t, log.String(), "migros", "Zeugnis", w.FilesDir)
}

func TestLogOfARefusedReminderNamesNoAddress(t *testing.T) {
	resend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		io.WriteString(w, "Invalid `to` field: Papa <papa.muster@example.ch>")
	}))
	defer resend.Close()
	log := logged(t)
	w := apitest.New(t, func(d *api.Deps) {
		d.Settings.ResendAPIKey, d.Settings.MailFrom = "invented-key", "jobs@example.ch"
		d.Reminders = &reminders.Service{URL: resend.URL}
	})
	me := w.Client(w.Login(admin))
	me.Patch("/api/me", map[string]any{"email": "papa.muster@example.ch", "wants_reminders": true}).Want(200)
	w.Exec(`INSERT INTO suggestions (url, url_key, company, position, location, note, status, decline_reason, source,
		created_at) VALUES ('https://jobs.example/a', 'https://jobs.example/a', '', '', '', '', 'open', '', 'app',
		'2026-10-01 10:00:00.000000')`)
	w.Clock.Set(time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
	if result, err := w.Reminders().RunOnce(t.Context()); result != "error" || err != nil {
		t.Fatal(result, err)
	}
	if !strings.Contains(log.String(), "Resend 422") {
		t.Errorf("not logged: %q", log)
	}
	wantNotLogged(t, log.String(), "papa.muster", "@example.ch")
}
