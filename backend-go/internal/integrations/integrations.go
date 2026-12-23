// Package integrations is integrations.py: whether incoming mails and reminders work, and what is missing for them.
package integrations

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

// InboundDetails is what incoming mails are set up with, and what came.
type InboundDetails struct {
	Address        *string `json:"address" nullable:"true"`
	LastReceivedAt *string `json:"last_received_at" nullable:"true"`
	LastError      *string `json:"last_error" nullable:"true"`
}

// Inbound is the state of the incoming mails.
type Inbound struct {
	State    string         `json:"state" enum:"not_configured,waiting,ok,error"`
	Details  InboundDetails `json:"details"`
	Warnings []string       `json:"warnings"`
}

// ReminderDetails is what the reminders are set up with, and what went out.
type ReminderDetails struct {
	MailFrom      *string  `json:"mail_from" nullable:"true"`
	Recipients    []string `json:"recipients"`
	NextRun       *string  `json:"next_run" nullable:"true"`
	LastAttemptAt *string  `json:"last_attempt_at" nullable:"true"`
	LastSentAt    *string  `json:"last_sent_at" nullable:"true"`
	LastError     *string  `json:"last_error" nullable:"true"`
}

// Reminders is the state of the reminders.
type Reminders struct {
	State    string          `json:"state" enum:"not_configured,ok,error"`
	Details  ReminderDetails `json:"details"`
	Warnings []string        `json:"warnings"`
}

// Status is both.
type Status struct {
	Inbound   Inbound   `json:"inbound"`
	Reminders Reminders `json:"reminders"`
}

func text(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func orNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func iso(value stored.NullTime) *string {
	if !value.Valid {
		return nil
	}
	found := localtime.ISO(value.V.Time)
	return &found
}

func inbound(ctx context.Context, tx *q.Queries, settings config.Settings, row q.Setting) (Inbound, error) {
	out := Inbound{State: "waiting", Warnings: []string{}, Details: InboundDetails{
		Address: orNil(row.InboundAddress), LastReceivedAt: iso(row.LastInboundAt), LastError: text(row.LastInboundError),
	}}
	switch {
	case settings.InboundSecret == "":
		out.State = "not_configured"
	case row.LastInboundError.String != "":
		out.State = "error"
	case row.LastInboundAt.Valid:
		out.State = "ok"
	}
	if row.InboundAddress == "" {
		out.Warnings = append(out.Warnings, "Die Eingangsadresse ist in den Einstellungen nicht gesetzt.")
	}
	// Only the people the family hub lists; with the hub sharing addresses, they are entered (and confirmed) there
	active, err := tx.ActiveUsers(ctx)
	if err != nil {
		return out, err
	}
	var without []string
	for _, user := range active {
		if !user.Email.Valid {
			without = append(without, user.Name)
		}
	}
	if len(without) > 0 {
		where := "unter Einstellungen → Mein Konto speichern"
		if slices.ContainsFunc(active, func(u q.User) bool { return u.EmailFromHub }) {
			where = "im Familien-Hub unter Einstellungen → Personen eintragen und bestätigen"
		}
		out.Warnings = append(out.Warnings, "Ohne E-Mail-Adresse: "+strings.Join(without, ", ")+
			". Ihre Mails an die App zählen als erhalten statt gesendet ("+where+").")
	}
	return out, nil
}

func reminderStatus(ctx context.Context, tx *q.Queries, settings config.Settings, row q.Setting, now time.Time) (Reminders, error) {
	configured := settings.RemindersConfigured()
	out := Reminders{State: "ok", Warnings: []string{}, Details: ReminderDetails{
		MailFrom: orNil(settings.MailFrom), LastAttemptAt: iso(row.LastReminderAttemptAt),
		LastSentAt: iso(row.LastReminderSentAt), LastError: text(row.LastReminderError),
	}}
	switch {
	case !configured:
		out.State = "not_configured"
	case row.LastReminderError.String != "":
		out.State = "error"
	}
	to, err := reminders.Recipients(ctx, tx)
	if err != nil {
		return out, err
	}
	out.Details.Recipients = to
	if configured && settings.AppURL == "" {
		out.Warnings = append(out.Warnings, "APP_URL fehlt: die Erinnerungen enthalten keine Links.")
	}
	if configured && len(to) == 0 {
		out.Warnings = append(out.Warnings, "Niemand hat Erinnerungen eingeschaltet.")
	}
	if configured {
		next, err := reminders.NextRun(row, now, settings.Zone)
		if err != nil {
			return out, err
		}
		at := localtime.ISO(next)
		out.Details.NextRun = &at
	}
	return out, nil
}

// Read is integrations.status at the moment now.
func Read(ctx context.Context, tx *q.Queries, settings config.Settings, now time.Time) (out Status, err error) {
	row, err := db.Settings(ctx, tx)
	if err != nil {
		return out, err
	}
	if out.Inbound, err = inbound(ctx, tx, settings, row); err != nil {
		return out, err
	}
	out.Reminders, err = reminderStatus(ctx, tx, settings, row, now)
	return out, err
}
