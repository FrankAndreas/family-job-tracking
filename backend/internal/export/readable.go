// The files for reading: an overview, the timeline, the suggestions and the documents, with German words.

package export

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/files"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/status"
)

// German labels; keep in sync with frontend/src/labels.ts
var (
	statusLabels = map[string]string{
		"draft": "Entwurf", "open": "Offen", "in_contact": "In Kontakt", "closed_offer": "Zusage",
		"closed_rejection": "Absage", "closed_withdrawn": "Zurückgezogen",
	}
	eventLabels = map[string]string{
		"sent": "Bewerbung gesendet", "followed_up": "Nachgefragt", "reply_received": "Antwort erhalten",
		"mail_sent": "Mail gesendet", "mail_received": "Mail erhalten", "call": "Telefonat",
		"interview": "Vorstellungsgespräch", "trial": "Schnupperlehre/Probetag", "offer": "Zusage", "rejection": "Absage",
		"no_position": "Keine Lehrstelle angeboten", "position_filled": "Bereits vergeben",
		"withdrawn": "Zurückgezogen", "note": "Notiz",
	}
	// The status label of a rejection names its kind
	rejectionLabels = map[string]string{
		"rejection": "Absage", "no_position": "Keine Lehrstelle", "position_filled": "Vergeben",
	}
	channelLabels = map[string]string{
		"email": "E-Mail", "portal": "Portal", "post": "Post", "in_person": "Persönlich", "other": "Andere",
	}
	suggestionLabels = map[string]string{"open": "Offen", "applied": "Beworben", "declined": "Nicht interessiert"}
)

// label is the label of value, or value itself where there is none.
func label(labels map[string]string, value string) string {
	if found, ok := labels[value]; ok {
		return found
	}
	return value
}

func yesNo(value bool) string {
	if value {
		return "Ja"
	}
	return "Nein"
}

// records are the rows the readable files are made of.
type records struct {
	followupDays int64
	applications []q.Application
	events       []q.Event
	emails       map[int64]q.Email
	ofEvent      map[int64][]q.Attachment
	ofEmail      map[int64][]q.Attachment
	users        map[int64]string
	suggestions  []q.Suggestion
	documents    []q.Document
}

func readRecords(ctx context.Context, tx *q.Queries) (r records, err error) {
	settings, err := db.Settings(ctx, tx)
	if err != nil {
		return r, err
	}
	r.followupDays = settings.FollowupDays
	if r.applications, err = tx.AllApplications(ctx); err != nil {
		return r, err
	}
	if r.events, err = tx.AllEvents(ctx); err != nil {
		return r, err
	}
	emails, err := tx.AllEmails(ctx)
	if err != nil {
		return r, err
	}
	attachments, err := tx.AllAttachments(ctx)
	if err != nil {
		return r, err
	}
	users, err := tx.AllUsers(ctx)
	if err != nil {
		return r, err
	}
	if r.suggestions, err = tx.AllSuggestions(ctx); err != nil {
		return r, err
	}
	if r.documents, err = tx.AllDocuments(ctx); err != nil {
		return r, err
	}
	r.emails, r.users = map[int64]q.Email{}, map[int64]string{}
	r.ofEvent, r.ofEmail = map[int64][]q.Attachment{}, map[int64][]q.Attachment{}
	for _, e := range emails {
		r.emails[e.ID] = e
	}
	for _, u := range users {
		r.users[u.ID] = u.Name
	}
	for _, a := range attachments {
		if a.EventID.Valid {
			r.ofEvent[a.EventID.Int64] = append(r.ofEvent[a.EventID.Int64], a)
		}
		if a.EmailID.Valid {
			r.ofEmail[a.EmailID.Int64] = append(r.ofEmail[a.EmailID.Int64], a)
		}
	}
	// By company as SQLite compares, then by id
	slices.SortStableFunc(r.applications, func(a, b q.Application) int { return strings.Compare(a.Company, b.Company) })
	return r, nil
}

// date is the local day as strftime("%d.%m.%Y") writes it.
func (e *Exporter) date(t time.Time) string {
	t = t.In(e.Zone)
	return fmt.Sprintf("%02d.%02d.%04d", t.Day(), t.Month(), t.Year())
}

func (e *Exporter) dateTime(t time.Time) string {
	return e.date(t) + " " + t.In(e.Zone).Format("15:04")
}

// day is a stored date, which has no time zone.
func day(value stored.NullDate) string {
	if !value.Valid {
		return ""
	}
	t := value.V.Time
	return fmt.Sprintf("%02d.%02d.%04d", t.Day(), t.Month(), t.Year())
}

func (e *Exporter) overview(r records) string {
	header := []string{
		"Firma", "Stelle", "Ort", "Status", "Kanal", "Beworben am", "Letztes Ereignis", "Letzter Kontakt",
		"Nachfassen ab", "Ereignisse", "Kontaktperson", "Kontakt E-Mail", "Kontakt Telefon", "Inserat",
		"Archiviert", "Notizen", "Grund",
	}
	byApplication := map[int64][]q.Event{}
	for _, ev := range r.events {
		byApplication[ev.ApplicationID] = append(byApplication[ev.ApplicationID], ev)
	}
	var rows [][]string
	for _, a := range r.applications {
		events := byApplication[a.ID]
		line := make([]status.Event, len(events))
		var sent time.Time
		for i, ev := range events {
			line[i] = status.Event{Type: ev.Type, OccurredAt: ev.OccurredAt.Time}
			if ev.Type == "sent" && (sent.IsZero() || ev.OccurredAt.Before(sent)) {
				sent = ev.OccurredAt.Time
			}
		}
		found := status.Derive(line)
		name := label(statusLabels, found)
		closing, closed := status.Closing(line)
		if found == "closed_rejection" && closed {
			name = label(rejectionLabels, closing.Type)
		}
		var appliedOn, lastEvent, lastContact, followUp, reason string
		if !sent.IsZero() {
			appliedOn = e.date(sent)
		}
		if last, ok := status.Latest(line); ok {
			lastEvent, lastContact = label(eventLabels, last.Type), e.date(last.OccurredAt)
			if !a.Archived && slices.Contains(status.Active, found) {
				from := last.OccurredAt.AddDate(0, 0, int(r.followupDays))
				followUp = e.date(from)
				if status.Snoozed(a.SnoozedUntil.V.Time, localtime.Day(from, e.Zone).Time) {
					followUp = day(a.SnoozedUntil)
				}
			}
		}
		if closed {
			// The note of that very event: of equal times the first, as status.Closing takes it
			reason = events[slices.Index(line, closing)].Note
		}
		rows = append(rows, []string{
			a.Company, a.Position, a.Location, name, label(channelLabels, a.Channel), appliedOn, lastEvent, lastContact,
			followUp, strconv.Itoa(len(events)), a.ContactName, a.ContactEmail, a.ContactPhone, a.PostingUrl,
			yesNo(a.Archived), a.Notes, reason,
		})
	}
	return CSV(header, rows)
}

func (e *Exporter) timeline(r records) string {
	header := []string{"Datum", "Firma", "Stelle", "Ereignis", "Notiz", "Erfasst von", "Mail-Betreff", "Anhänge"}
	applications := map[int64]q.Application{}
	for _, a := range r.applications {
		applications[a.ID] = a
	}
	events := slices.Clone(r.events)
	slices.SortFunc(events, func(a, b q.Event) int {
		return cmp.Or(a.OccurredAt.Compare(b.OccurredAt.Time), cmp.Compare(a.ID, b.ID))
	})
	var rows [][]string
	for _, ev := range events {
		a, ok := applications[ev.ApplicationID]
		if !ok {
			continue
		}
		var creator, subject string
		if ev.CreatedBy.Valid {
			creator = r.users[ev.CreatedBy.Int64]
		}
		attached := slices.Clone(r.ofEvent[ev.ID])
		if ev.EmailID.Valid {
			if mail, ok := r.emails[ev.EmailID.Int64]; ok {
				subject = mail.Subject
				attached = append(attached, r.ofEmail[mail.ID]...)
			}
		}
		names := make([]string, len(attached))
		for i, file := range attached {
			names[i] = file.Filename
		}
		rows = append(rows, []string{
			e.dateTime(ev.OccurredAt.Time), a.Company, a.Position, label(eventLabels, ev.Type), ev.Note, creator, subject,
			strings.Join(names, ", "),
		})
	}
	return CSV(header, rows)
}

func (e *Exporter) suggestions(r records) string {
	header := []string{
		"Status", "Firma", "Stelle", "Ort", "Frist", "Link", "Notiz", "Vorgeschlagen von", "Vorgeschlagen am",
		"Entschieden von", "Entschieden am", "Grund",
	}
	var rows [][]string
	for _, s := range r.suggestions {
		var creator, decider, decided string
		if s.CreatedBy.Valid {
			creator = r.users[s.CreatedBy.Int64]
		}
		if s.DecidedBy.Valid {
			decider = r.users[s.DecidedBy.Int64]
		}
		if s.DecidedAt.Valid {
			decided = e.dateTime(s.DecidedAt.V.Time)
		}
		rows = append(rows, []string{
			label(suggestionLabels, s.Status), s.Company, s.Position, s.Location, day(s.Deadline), s.Url, s.Note, creator,
			e.dateTime(s.CreatedAt.Time), decider, decided, s.DeclineReason,
		})
	}
	return CSV(header, rows)
}

func (e *Exporter) documents(r records) string {
	header := []string{
		"Kategorie", "Titel", "Datum", "Datei", "Grösse (KB)", "Im Dossier", "Veraltet", "Hochgeladen von",
		"Hochgeladen am", "Pfad",
	}
	rank := func(category string) int {
		if i := slices.Index(files.Categories, category); i >= 0 {
			return i
		}
		return 99
	}
	documents := slices.Clone(r.documents)
	slices.SortFunc(documents, func(a, b q.Document) int {
		return cmp.Or(cmp.Compare(rank(a.Category), rank(b.Category)), cmp.Compare(a.Position, b.Position),
			cmp.Compare(a.ID, b.ID))
	})
	var rows [][]string
	for _, d := range documents {
		creator := ""
		if d.CreatedBy.Valid {
			creator = r.users[d.CreatedBy.Int64]
		}
		rows = append(rows, []string{
			label(files.CategoryLabels, d.Category), d.Title, day(d.IssuedOn), d.Filename,
			strconv.FormatInt(KiloBytes(d.Size), 10), yesNo(d.InDossier), yesNo(d.Outdated), creator,
			e.dateTime(d.CreatedAt.Time), "files/" + d.Path,
		})
	}
	return CSV(header, rows)
}
