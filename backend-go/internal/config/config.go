// Package config reads the backend's settings from the environment, once at the start: what config.py, database.py and
// the modules using config.env read where they use it. The hub's settings are the hub client's to read.
//
// From the budget's backend-go, c6e67bc.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// Defaults of the settings that have one.
const (
	DefaultDatabaseURL = "sqlite:///./data/jobs.db"
	DefaultDataDir     = "./data"
	DefaultZone        = "Europe/Zurich"
)

// Settings are the backend's settings. An empty string: not set.
type Settings struct {
	// DatabaseURL is DATABASE_URL as it is (database.py).
	DatabaseURL string
	// DataDir is the data folder (DATA_DIR).
	DataDir string
	// InboundSecret is the secret of the mail worker; empty: incoming mails are off.
	InboundSecret string
	// ResendAPIKey and MailFrom send the reminders; either empty: they are off.
	ResendAPIKey string
	MailFrom     string
	// AppURL is the app's address, for links in reminders.
	AppURL string
	// Zone is the family's time zone (TZ).
	Zone *time.Location
}

// FilesDir is where attachments, documents and raw e-mails are, below the data folder.
func (s Settings) FilesDir() string { return filepath.Join(s.DataDir, "files") }

// RemindersConfigured is reminders.is_configured.
func (s Settings) RemindersConfigured() bool { return s.ResendAPIKey != "" && s.MailFrom != "" }

// FromEnv reads the settings through lookup (os.LookupEnv). The error names the variable that stops the start:
// DATABASE_URL or TZ.
func FromEnv(lookup func(string) (string, bool)) (Settings, error) {
	// config.env: unset or empty is the default, and the result is stripped
	env := func(name, def string) string {
		v, _ := lookup(name)
		if v == "" {
			v = def
		}
		return pytext.Strip(v)
	}
	url := DatabaseURL(lookup)
	if err := checkURL(url); err != nil {
		return Settings{}, err
	}
	// ZoneInfo refuses "" and "Local", which Go takes for UTC and the machine's zone
	name := env("TZ", DefaultZone)
	zone, err := time.LoadLocation(name)
	if err != nil || name == "" || name == "Local" {
		return Settings{}, fmt.Errorf("TZ names no time zone: %q (like Europe/Zurich)", name)
	}
	return Settings{
		DatabaseURL:   url,
		DataDir:       env("DATA_DIR", DefaultDataDir),
		InboundSecret: env("INBOUND_SECRET", ""),
		ResendAPIKey:  env("RESEND_API_KEY", ""),
		MailFrom:      env("MAIL_FROM", ""),
		AppURL:        env("APP_URL", ""),
		Zone:          zone,
	}, nil
}

// DatabaseURL is DATABASE_URL, or its default when it is unset; set and empty it stays empty and stops what uses it, as
// in database.py. The commands for a backup need only this one, and work whatever is wrong with the other settings.
func DatabaseURL(lookup func(string) (string, bool)) string {
	if v, set := lookup("DATABASE_URL"); set {
		return v
	}
	return DefaultDatabaseURL
}

// checkURL wants the URL of a file. The error never repeats the URL: another database's may have a password.
func checkURL(url string) error {
	file, ok := strings.CutPrefix(url, "sqlite:///")
	if !ok || file == "" || file == ":memory:" {
		if scheme, _, found := strings.Cut(url, "://"); found && scheme != "sqlite" {
			return fmt.Errorf("DATABASE_URL must be the sqlite:/// URL of a file, not this %s:// one", scheme)
		}
		return errors.New("DATABASE_URL must be the sqlite:/// URL of a file, like sqlite:////app/data/jobs.db")
	}
	return nil
}

// Hub is the family hub's client as LogSummary needs it: it owns the addresses and the app's key (HUB_URL,
// HUB_PUBLIC_URL, HUB_APP_KEY), which the settings don't repeat.
type Hub interface {
	HubURL() string
	PublicURL() string
	AppKey() string
}

// LogSummary logs main.py's three start lines. Never a secret.
func (s Settings) LogSummary(hub Hub) {
	slog.Info(fmt.Sprintf("Family hub: %s (logins at %s, app key %s)", hub.HubURL(), hub.PublicURL(), hub.AppKey()))
	mails := "not configured (INBOUND_SECRET empty)"
	if s.InboundSecret != "" {
		mails = "configured"
	}
	slog.Info("Inbound e-mail: " + mails)
	reminders := "not configured (RESEND_API_KEY or MAIL_FROM empty)"
	if s.RemindersConfigured() {
		reminders = "configured"
	}
	slog.Info("Reminder e-mails: " + reminders)
}
