// What the mail says (build_digest and render) and who gets it.

package reminders

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend/internal/status"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

// DueItem is an application to follow up.
type DueItem struct {
	ID                int64
	Company, Position string
	Days              int
}

// SuggestionItem is a suggestion in the mail.
type SuggestionItem struct {
	ID    int64
	Label string
	// Deadline is a date, at midnight UTC
	Deadline *time.Time
}

// Digest is what a reminder is about.
type Digest struct {
	Due            []DueItem
	InboxCount     int64
	NewSuggestions []SuggestionItem
	DeadlineSoon   []SuggestionItem
}

// Empty says there is nothing to tell.
func (d Digest) Empty() bool {
	return len(d.Due) == 0 && d.InboxCount == 0 && len(d.NewSuggestions) == 0 && len(d.DeadlineSoon) == 0
}

// suggestionLists are the open suggestions whose deadline is near, and of the others those made since the last reminder.
func suggestionLists(ctx context.Context, tx *q.Queries, since sql.Null[time.Time], today time.Time) (fresh, soon []SuggestionItem, err error) {
	open, err := tx.OpenSuggestions(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range open {
		item := SuggestionItem{ID: s.ID, Label: suggestions.Label(s.Company, s.Position, s.Url)}
		if s.Deadline.Valid {
			item.Deadline = &s.Deadline.V.Time
		}
		switch {
		case item.Deadline != nil && suggestions.DeadlineSoon(*item.Deadline, today):
			soon = append(soon, item)
		case !since.Valid || s.CreatedAt.After(since.V):
			fresh = append(fresh, item)
		}
	}
	slices.SortStableFunc(soon, func(a, b SuggestionItem) int { return a.Deadline.Compare(*b.Deadline) })
	return fresh, soon, nil
}

// BuildDigest is build_digest at the moment now, for someone who got their last reminder at last (not valid: the time
// of the last one to everybody counts).
func BuildDigest(ctx context.Context, tx *q.Queries, now time.Time, zone *time.Location, last stored.NullTime) (digest Digest, err error) {
	settings, err := db.Settings(ctx, tx)
	if err != nil {
		return digest, err
	}
	applications, err := tx.AllApplications(ctx)
	if err != nil {
		return digest, err
	}
	all, err := tx.AllEvents(ctx)
	if err != nil {
		return digest, err
	}
	events := map[int64][]status.Event{}
	for _, e := range all {
		events[e.ApplicationID] = append(events[e.ApplicationID], status.Event{Type: e.Type, OccurredAt: e.OccurredAt.Time})
	}
	today := localtime.Day(now, zone).Time
	for _, a := range applications {
		line := events[a.ID]
		quiet := a.Archived || status.Snoozed(a.SnoozedUntil.V.Time, today)
		if !status.IsDue(status.Derive(line), quiet, line, int(settings.FollowupDays), now) {
			continue
		}
		latest, _ := status.Latest(line)
		digest.Due = append(digest.Due, DueItem{a.ID, a.Company, a.Position, status.DaysSince(latest.OccurredAt, now)})
	}
	slices.SortStableFunc(digest.Due, func(a, b DueItem) int { return cmp.Compare(b.Days, a.Days) })
	if digest.InboxCount, err = tx.CountInboxEmails(ctx); err != nil {
		return digest, err
	}
	if !last.Valid {
		last = settings.LastReminderSentAt
	}
	since := sql.Null[time.Time]{V: last.V.Time, Valid: last.Valid}
	digest.NewSuggestions, digest.DeadlineSoon, err = suggestionLists(ctx, tx, since, today)
	return digest, err
}

// Recipients are the addresses of those who want reminders, by name. Someone the family hub no longer lists gets none.
func Recipients(ctx context.Context, tx *q.Queries) ([]string, error) {
	rows, err := tx.ReminderRecipients(ctx)
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Email.String)
	}
	return out, err
}

func plural(count int64, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

// escape is Python's html.escape, with quotes.
var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace

// date is strftime("%d.%m.%Y"), with four digits of a year.
func date(t time.Time) string {
	return fmt.Sprintf("%02d.%02d.%04d", t.Day(), t.Month(), t.Year())
}

// Render is the subject, the plain text and the HTML of the reminder, in German.
func Render(digest Digest, appURL string) (subject, text, html string) {
	base := strings.TrimRight(appURL, "/")
	link := func(path string) string {
		if base == "" {
			return ""
		}
		return base + path
	}
	dueCount, newCount, inbox := int64(len(digest.Due)), int64(len(digest.NewSuggestions)), digest.InboxCount
	count := func(n int64, one, many string) string {
		return "Bewerbungen: " + strconv.FormatInt(n, 10) + " " + plural(n, one, many)
	}
	switch {
	case dueCount > 0:
		subject = count(dueCount, "Nachfrage", "Nachfragen") + " fällig"
	case len(digest.DeadlineSoon) > 0:
		subject = "Bewerbungen: Frist läuft ab"
	case newCount > 0:
		subject = count(newCount, "neuer Vorschlag", "neue Vorschläge")
	case inbox != 0:
		subject = count(inbox, "Mail", "Mails") + " im Posteingang"
	default:
		subject = "Bewerbungen: nichts fällig"
	}

	var lines []string
	var parts strings.Builder
	if len(digest.Due) > 0 {
		lines = append(lines, "Nachfragen fällig:")
		parts.WriteString("<h2>Nachfragen fällig</h2><ul>")
		for _, item := range digest.Due {
			title := item.Company
			if item.Position != "" {
				title += " – " + item.Position
			}
			age := fmt.Sprintf("%d %s seit dem letzten Kontakt", item.Days, plural(int64(item.Days), "Tag", "Tage"))
			url := link("/bewerbungen/" + strconv.FormatInt(item.ID, 10))
			line := "- " + title + " (" + age + ")"
			label := escape(title)
			if url != "" {
				line += ": " + url
				label = `<a href="` + escape(url) + `">` + label + "</a>"
			}
			lines = append(lines, line)
			parts.WriteString("<li>" + label + " (" + age + ")</li>")
		}
		lines = append(lines, "")
		parts.WriteString("</ul>")
	}
	if len(digest.NewSuggestions) > 0 || len(digest.DeadlineSoon) > 0 {
		lines = append(lines, "Vorschläge:")
		parts.WriteString("<h2>Vorschläge</h2>")
		for _, section := range []struct {
			heading string
			items   []SuggestionItem
		}{{"Frist läuft bald ab", digest.DeadlineSoon}, {"Neu", digest.NewSuggestions}} {
			if len(section.items) == 0 {
				continue
			}
			lines = append(lines, section.heading+":")
			parts.WriteString("<p>" + section.heading + ":</p><ul>")
			for _, item := range section.items {
				deadline := ""
				if item.Deadline != nil {
					deadline = " (Frist " + date(*item.Deadline) + ")"
				}
				lines = append(lines, "- "+item.Label+deadline)
				parts.WriteString("<li>" + escape(item.Label) + deadline + "</li>")
			}
			parts.WriteString("</ul>")
		}
		if url := link("/vorschlaege"); url != "" {
			lines = append(lines, "Zu den Vorschlägen: "+url)
			parts.WriteString(`<p><a href="` + escape(url) + `">Zu den Vorschlägen</a></p>`)
		}
		lines = append(lines, "")
	}
	if inbox != 0 {
		message := fmt.Sprintf("%d %s im Posteingang auf die Zuordnung.", inbox, plural(inbox, "Mail wartet", "Mails warten"))
		line, anchor := message, ""
		if url := link("/posteingang"); url != "" {
			line += " " + url
			anchor = ` <a href="` + escape(url) + `">Zum Posteingang</a>`
		}
		lines = append(lines, line)
		parts.WriteString("<p>" + escape(message) + anchor + "</p>")
	}
	if digest.Empty() {
		lines = append(lines, "Zurzeit ist nichts fällig.")
		parts.WriteString("<p>Zurzeit ist nichts fällig.</p>")
	}
	return subject, pytext.Strip(strings.Join(lines, "\n")) + "\n", parts.String()
}
