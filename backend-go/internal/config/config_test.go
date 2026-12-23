// From the budget's backend-go, c6e67bc.
package config_test

import (
	"strings"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
)

// lookup is os.LookupEnv over these variables only.
func lookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

// from reads the settings from these variables only.
func from(t *testing.T, env map[string]string) config.Settings {
	t.Helper()
	found, err := config.FromEnv(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// Compose sets most variables empty: that means the default, as unset does.
func TestEmptySettingsAreTheDefaults(t *testing.T) {
	empty := map[string]string{"DATA_DIR": "", "TZ": "", "INBOUND_SECRET": "", "RESEND_API_KEY": "", "MAIL_FROM": "", "APP_URL": ""}
	for _, env := range []map[string]string{nil, empty} {
		s := from(t, env)
		if s.DatabaseURL != "sqlite:///./data/jobs.db" || s.DataDir != "./data" || s.InboundSecret != "" ||
			s.ResendAPIKey != "" || s.MailFrom != "" || s.AppURL != "" || s.Zone.String() != "Europe/Zurich" {
			t.Errorf("settings = %+v", s)
		}
		if s.FilesDir() != "data/files" || s.RemindersConfigured() {
			t.Errorf("files %q, reminders %v", s.FilesDir(), s.RemindersConfigured())
		}
	}
}

// config.env strips what it reads.
func TestSettingsFromTheEnvironment(t *testing.T) {
	s := from(t, map[string]string{
		"DATABASE_URL": "sqlite:////app/data/b.db", "DATA_DIR": " /app/data\n", "INBOUND_SECRET": " s3 ",
		"RESEND_API_KEY": "\tre_x ", "MAIL_FROM": " Jobs <jobs@example.ch> ", "APP_URL": " https://jobs.example.ch/ ",
		"TZ": " Europe/London ",
	})
	if s.DatabaseURL != "sqlite:////app/data/b.db" || s.DataDir != "/app/data" || s.InboundSecret != "s3" ||
		s.ResendAPIKey != "re_x" || s.MailFrom != "Jobs <jobs@example.ch>" || s.AppURL != "https://jobs.example.ch/" ||
		s.Zone.String() != "Europe/London" || s.FilesDir() != "/app/data/files" || !s.RemindersConfigured() {
		t.Errorf("settings = %+v", s)
	}
}

// reminders.is_configured: both, and not only space.
func TestRemindersNeedTheKeyAndTheSender(t *testing.T) {
	for _, env := range []map[string]string{
		{"RESEND_API_KEY": "re_x"}, {"MAIL_FROM": "jobs@example.ch"}, {"RESEND_API_KEY": " ", "MAIL_FROM": "jobs@example.ch"},
	} {
		if from(t, env).RemindersConfigured() {
			t.Errorf("%v: configured", env)
		}
	}
}

// database.py takes DATABASE_URL as it is: set and empty, or another database's, stops the start. Its password is in no
// error.
func TestAURLThatIsNotSQLiteIsAnError(t *testing.T) {
	for _, url := range []string{"", "postgresql://user:hunter2@host/db", "sqlite://", "sqlite:///", "sqlite:///:memory:", "  ", "jobs.db"} {
		_, err := config.FromEnv(lookup(map[string]string{"DATABASE_URL": url}))
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("DATABASE_URL=%q: %v", url, err)
		}
	}
}

// zoneinfo.ZoneInfo refuses these; Go would take "" as UTC and "Local" as the machine's.
func TestAZoneThatIsNoneIsAnError(t *testing.T) {
	for _, zone := range []string{"Mars/Olympus", "  ", "Local", "../etc/passwd"} {
		_, err := config.FromEnv(lookup(map[string]string{"TZ": zone}))
		if err == nil || !strings.Contains(err.Error(), "TZ") {
			t.Errorf("TZ=%q: %v", zone, err)
		}
	}
}

func TestDatabaseURLAloneForTheCommands(t *testing.T) {
	if got := config.DatabaseURL(lookup(map[string]string{"DATABASE_URL": "sqlite:////x/y.db", "TZ": "no"})); got != "sqlite:////x/y.db" {
		t.Errorf("DatabaseURL = %q", got)
	}
	if got := config.DatabaseURL(lookup(nil)); got != "sqlite:///./data/jobs.db" {
		t.Errorf("DatabaseURL = %q", got)
	}
}
