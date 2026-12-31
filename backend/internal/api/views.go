// views.py: what the API answers of applications, events, e-mails and attachments, read from the database. Everything
// here reads with the transaction of the request.

package api

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/status"
)

// AttachmentOut is a stored file of an event or an e-mail.
type AttachmentOut struct {
	ID          int64  `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Path        string `json:"path"`
}

// EmailOut is an e-mail as answered.
type EmailOut struct {
	ID            int64           `json:"id"`
	MessageID     string          `json:"message_id"`
	FromAddr      string          `json:"from_addr"`
	ToAddrs       string          `json:"to_addrs"`
	Subject       string          `json:"subject"`
	BodyText      string          `json:"body_text"`
	ReceivedAt    string          `json:"received_at"`
	ApplicationID *int64          `json:"application_id" nullable:"true"`
	ParseError    *string         `json:"parse_error" nullable:"true"`
	Attachments   []AttachmentOut `json:"attachments"`
}

// EventOut is an entry of a timeline.
type EventOut struct {
	ID            int64           `json:"id"`
	OccurredAt    string          `json:"occurred_at"`
	Type          string          `json:"type"`
	Note          string          `json:"note"`
	CreatedByName *string         `json:"created_by_name" nullable:"true"`
	Email         *EmailOut       `json:"email"`
	Attachments   []AttachmentOut `json:"attachments"`
}

// SummaryOut is an application in a list.
type SummaryOut struct {
	ID       int64  `json:"id"`
	Company  string `json:"company"`
	Position string `json:"position"`
	Location string `json:"location"`
	Status   string `json:"status"`
	// Which closing event, e.g. "position_filled" for a closed_rejection, and its note as the reason
	ClosedBy   *string `json:"closed_by" nullable:"true"`
	ClosedNote *string `json:"closed_note" nullable:"true"`
	Archived   bool    `json:"archived"`
	Due        bool    `json:"due"`
	// SnoozedUntil is the day before which it is never due
	SnoozedUntil  *string `json:"snoozed_until" nullable:"true"`
	LastEventType *string `json:"last_event_type" nullable:"true"`
	LastEventAt   *string `json:"last_event_at" nullable:"true"`
	DaysSinceLast *int    `json:"days_since_last" nullable:"true"`
	MailTag       string  `json:"mail_tag"`
}

// DetailOut is one application with its timeline.
type DetailOut struct {
	SummaryOut
	ContactName   string     `json:"contact_name"`
	ContactEmail  string     `json:"contact_email"`
	ContactPhone  string     `json:"contact_phone"`
	PostingURL    string     `json:"posting_url"`
	Channel       string     `json:"channel"`
	Notes         string     `json:"notes"`
	CreatedAt     string     `json:"created_at"`
	CreatedByName *string    `json:"created_by_name" nullable:"true"`
	MailAddress   *string    `json:"mail_address" nullable:"true"`
	Events        []EventOut `json:"events"`
}

func textOrNil(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	return &value.String
}

func creatorName(ctx context.Context, tx *q.Queries, id sql.NullInt64) (*string, error) {
	if !id.Valid {
		return nil, nil
	}
	user, err := tx.UserByID(ctx, id.Int64)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &user.Name, err
}

func attachmentOut(a q.Attachment) AttachmentOut {
	return AttachmentOut{ID: a.ID, Filename: a.Filename, ContentType: a.ContentType, Size: a.Size, Path: a.Path}
}

func attachmentsOut(rows []q.Attachment) []AttachmentOut {
	out := make([]AttachmentOut, 0, len(rows))
	for _, row := range rows {
		out = append(out, attachmentOut(row))
	}
	return out
}

func emailOut(ctx context.Context, tx *q.Queries, e q.Email) (EmailOut, error) {
	attachments, err := tx.AttachmentsOfEmail(ctx, sql.NullInt64{Int64: e.ID, Valid: true})
	out := EmailOut{ID: e.ID, MessageID: e.MessageID, FromAddr: e.FromAddr, ToAddrs: e.ToAddrs, Subject: e.Subject,
		BodyText: e.BodyText, ReceivedAt: localtime.ISO(e.ReceivedAt.Time), ParseError: textOrNil(e.ParseError),
		Attachments: attachmentsOut(attachments)}
	if e.ApplicationID.Valid {
		out.ApplicationID = &e.ApplicationID.Int64
	}
	return out, err
}

func eventOut(ctx context.Context, tx *q.Queries, ev q.Event) (out EventOut, err error) {
	out = EventOut{ID: ev.ID, OccurredAt: localtime.ISO(ev.OccurredAt.Time), Type: ev.Type, Note: ev.Note}
	if out.CreatedByName, err = creatorName(ctx, tx, ev.CreatedBy); err != nil {
		return out, err
	}
	if ev.EmailID.Valid {
		email, err := tx.EmailByID(ctx, ev.EmailID.Int64)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if err == nil {
			found, err := emailOut(ctx, tx, email)
			if err != nil {
				return out, err
			}
			out.Email = &found
		}
	}
	attachments, err := tx.AttachmentsOfEvent(ctx, sql.NullInt64{Int64: ev.ID, Valid: true})
	out.Attachments = attachmentsOut(attachments)
	return out, err
}

// mailAddress is the application's own address, e.g. bewerbungen+a7k2@example.ch, once the inbound address is set.
func mailAddress(inbound, tag string) *string {
	local, domain, ok := strings.Cut(inbound, "@")
	if !ok {
		return nil
	}
	address := local + "+" + tag + "@" + domain
	return &address
}

func timeline(events []q.Event) []status.Event {
	out := make([]status.Event, len(events))
	for i, e := range events {
		out[i] = status.Event{Type: e.Type, OccurredAt: e.OccurredAt.Time}
	}
	return out
}

// summary is views.summary; events are the application's, in the database's order.
func summary(a q.Application, events []q.Event, followupDays int64, now time.Time, zone *time.Location) SummaryOut {
	line := timeline(events)
	out := SummaryOut{ID: a.ID, Company: a.Company, Position: a.Position, Location: a.Location,
		Status: status.Derive(line), Archived: a.Archived, MailTag: a.MailTag}
	quiet := a.Archived || status.Snoozed(a.SnoozedUntil.V.Time, localtime.Day(now, zone).Time)
	out.Due = status.IsDue(out.Status, quiet, line, int(followupDays), now)
	if a.SnoozedUntil.Valid {
		until := a.SnoozedUntil.V.Format(time.DateOnly)
		out.SnoozedUntil = &until
	}
	if closing, ok := status.Closing(line); ok {
		out.ClosedBy = &closing.Type
		// The note of that very event: of equal times the first, as status.Closing takes it
		for i, e := range line {
			if e == closing {
				if note := events[i].Note; note != "" {
					out.ClosedNote = &note
				}
				break
			}
		}
	}
	if last, ok := status.Latest(line); ok {
		at, days := localtime.ISO(last.OccurredAt), status.DaysSince(last.OccurredAt, now)
		out.LastEventType, out.LastEventAt, out.DaysSinceLast = &last.Type, &at, &days
	}
	return out
}

// detail is views.detail of the application.
func detail(ctx context.Context, tx *q.Queries, a q.Application, now time.Time, zone *time.Location) (out DetailOut, err error) {
	settings, err := getSettings(ctx, tx)
	if err != nil {
		return out, err
	}
	events, err := tx.EventsOfApplication(ctx, a.ID)
	if err != nil {
		return out, err
	}
	out = DetailOut{SummaryOut: summary(a, events, settings.FollowupDays, now, zone), ContactName: a.ContactName,
		ContactEmail: a.ContactEmail, ContactPhone: a.ContactPhone, PostingURL: a.PostingUrl, Channel: a.Channel,
		Notes: a.Notes, CreatedAt: localtime.ISO(a.CreatedAt.Time),
		MailAddress: mailAddress(settings.InboundAddress, a.MailTag), Events: []EventOut{}}
	if out.CreatedByName, err = creatorName(ctx, tx, a.CreatedBy); err != nil {
		return out, err
	}
	// Newest first, of equal times the later entry
	slices.SortFunc(events, func(a, b q.Event) int {
		if c := b.OccurredAt.Compare(a.OccurredAt.Time); c != 0 {
			return c
		}
		return int(b.ID - a.ID)
	})
	for _, event := range events {
		found, err := eventOut(ctx, tx, event)
		if err != nil {
			return out, err
		}
		out.Events = append(out.Events, found)
	}
	return out, nil
}

// summaries are all applications for the lists, in the database's order.
func summaries(ctx context.Context, tx *q.Queries, followupDays int64, now time.Time, zone *time.Location) ([]SummaryOut, error) {
	applications, err := tx.AllApplications(ctx)
	if err != nil {
		return nil, err
	}
	events, err := tx.AllEvents(ctx)
	if err != nil {
		return nil, err
	}
	byApplication := map[int64][]q.Event{}
	for _, e := range events {
		byApplication[e.ApplicationID] = append(byApplication[e.ApplicationID], e)
	}
	out := make([]SummaryOut, 0, len(applications))
	for _, a := range applications {
		out = append(out, summary(a, byApplication[a.ID], followupDays, now, zone))
	}
	return out, nil
}
