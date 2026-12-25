// applications_api.py: the entries of an application's timeline.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// maxUploadBytes is the limit of an uploaded file (a variable for the tests).
var maxUploadBytes int64 = 25 * 1024 * 1024

// eventTypes is models.EventType.
var eventTypes = []string{"sent", "followed_up", "reply_received", "mail_sent", "mail_received", "call", "interview",
	"trial", "offer", "rejection", "no_position", "position_filled", "withdrawn", "note"}

// EventPatch changes an entry: fields left out or sent as null stay unchanged.
type EventPatch struct {
	Type       eventTypePatch       `json:"type,omitempty" required:"false"`
	OccurredAt timePatch            `json:"occurred_at,omitempty" required:"false"`
	Note       textPatch[unlimited] `json:"note,omitempty" required:"false"`
}

type eventOutput struct{ Body EventOut }

// EventPath is the entry of the path.
type EventPath struct {
	EventID int64 `path:"event_id"`
}

func storedEvent(ctx context.Context, tx *q.Queries, id int64) (q.Event, error) {
	row, err := tx.EventByID(ctx, id)
	return orNotFound(row, err, "Ereignis nicht gefunden")
}

// toUTC is timeutil.to_utc: a time without a zone is the family's. A time beyond the years Python has is a fault, as
// there.
func (s *server) toUTC(value pytext.ISOTime) (time.Time, error) {
	var at time.Time
	if value.Offset == nil {
		at = localtime.ToUTC(value.Wall, s.Settings.Zone).UTC()
	} else {
		at = value.Wall.Add(-*value.Offset)
	}
	for _, year := range []int{at.Year(), at.In(s.Settings.Zone).Year()} {
		if year < 1 || year > 9999 {
			return at, fmt.Errorf("events: the year %d is out of range", year)
		}
	}
	return at, nil
}

// eventForm is what create_event takes of its form.
type eventForm struct {
	kind, at, note string
	files          []formValue
}

// readEventForm checks the form's fields as FastAPI does, all at once: a text left empty counts as not sent, and an
// empty file input as no file.
func readEventForm(form *uploadForm) (out eventForm, err error) {
	var wrong []apierr.ValidationItem
	fail := func(kind, message string, loc ...any) {
		wrong = append(wrong, apierr.ValidationItem{Type: kind, Loc: append([]any{"body"}, loc...), Msg: message})
	}
	text := func(name string, required bool) string {
		value, sent := form.last(name)
		switch {
		case !sent || !value.isFile && value.text == "" || value.emptyFileInput():
			if required {
				fail("missing", "Field required", name)
			}
		case value.isFile:
			fail("string_type", "Input should be a valid string", name)
		}
		return value.text
	}
	// The order of create_event's parameters
	out.kind = text("type", true)
	if out.kind != "" && !slices.Contains(eventTypes, out.kind) {
		fail("enum", "Input should be a type of an event", "type")
	}
	out.at, out.note = text("occurred_at", true), text("note", false)
	for _, value := range form.values["files"] {
		if value.emptyFileInput() {
			continue
		}
		if !value.isFile {
			fail("value_error", "Value error, Expected UploadFile, received: <class 'str'>", "files", len(out.files))
		}
		out.files = append(out.files, value)
	}
	if len(wrong) > 0 {
		return out, &apierr.Error{Status: http.StatusUnprocessableEntity, Detail: wrong}
	}
	return out, nil
}

// storedUpload is a file written for a new event, before its row.
type storedUpload struct {
	name, path, contentType string
	size                    int64
}

// saveUploads stores the files in the company's folder. Every size is checked first, so nothing is half-saved; on an
// error the files written are removed again.
func (s *server) saveUploads(uploads []formValue, company string, day stored.Date) (saved []storedUpload, err error) {
	for _, upload := range uploads {
		if upload.size > maxUploadBytes {
			return nil, apierr.New(http.StatusRequestEntityTooLarge, upload.name+" ist grösser als 25 MB")
		}
	}
	defer func() {
		if err != nil {
			s.removeUploads(saved)
			saved = nil
		}
	}()
	for _, upload := range uploads {
		name := upload.name
		if name == "" {
			name = "datei"
		}
		contentType := upload.contentType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		file, err := os.Open(upload.path)
		if err != nil {
			return saved, err
		}
		path, size, err := s.files().ForCompany(company, day, name, file)
		if err = errors.Join(err, file.Close()); err != nil {
			return saved, err
		}
		saved = append(saved, storedUpload{name: name, path: path, contentType: contentType, size: size})
	}
	return saved, nil
}

func (s *server) removeUploads(saved []storedUpload) {
	for _, upload := range saved {
		if err := s.files().Delete(upload.path); err != nil {
			slog.Error("A file of an event that wasn't saved is left", "error", inbound.Private(err))
		}
	}
}

func (s *server) createEvent(ctx context.Context, in *struct {
	ApplicationPath
	uploadRequest
}) (*eventOutput, error) {
	upload, err := readUploads(in.request, "type", "occurred_at", "note", "files")
	if err != nil {
		return nil, err
	}
	defer upload.Close()
	form, err := readEventForm(upload)
	if err != nil {
		return nil, err
	}
	var application q.Application
	if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		application, err = storedApplication(ctx, tx, in.ApplicationID)
		return err
	}); err != nil {
		return nil, err
	}
	value, ok := pytext.FromISO(pytext.Strip(form.at))
	if !ok {
		return nil, apierr.New(http.StatusUnprocessableEntity, "Ungültiges Datum")
	}
	when, err := s.toUTC(value)
	if err != nil {
		return nil, err
	}
	// The files first, outside any transaction
	saved, err := s.saveUploads(form.files, application.Company, localtime.Day(when, s.Settings.Zone))
	if err != nil {
		return nil, inbound.Private(err)
	}
	me, out := auth.From(ctx), &eventOutput{}
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		now := stored.Time{Time: s.now()}
		event, err := tx.InsertEvent(ctx, q.InsertEventParams{
			ApplicationID: application.ID, OccurredAt: stored.Time{Time: when}, Type: form.kind,
			Note: pytext.Strip(form.note), CreatedBy: sql.NullInt64{Int64: me.ID, Valid: true}, CreatedAt: now,
		})
		if err != nil {
			return err
		}
		for _, file := range saved {
			if _, err := tx.InsertAttachment(ctx, q.InsertAttachmentParams{
				EventID: sql.NullInt64{Int64: event.ID, Valid: true}, Filename: file.name, Path: file.path,
				ContentType: file.contentType, Size: file.size, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		out.Body, err = eventOut(ctx, tx, event)
		return err
	})
	if err != nil {
		s.removeUploads(saved)
		return nil, err
	}
	return out, nil
}

// deleteEvent removes an entry and its files. The e-mail of one stays: back to the inbox, so it can be assigned again.
func (s *server) deleteEvent(ctx context.Context, id int64) error {
	held := s.mail.Hold()
	defer held.Release()
	var event q.Event
	if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		event, err = storedEvent(ctx, tx, id)
		return err
	}); err != nil {
		return err
	}
	var paths []string
	remove := func(ctx context.Context, tx *q.Queries) (err error) {
		// Again: its application may have gone meanwhile
		if _, err := storedEvent(ctx, tx, id); err != nil {
			return err
		}
		if paths, err = eventFiles(ctx, tx, id); err != nil {
			return err
		}
		return tx.DeleteEvent(ctx, id)
	}
	var err error
	if event.EmailID.Valid {
		err = held.Unassign(ctx, event.EmailID.Int64, remove)
	} else {
		err = s.inTx(ctx, remove)
	}
	if err == nil {
		s.deleteFiles(paths)
	}
	return err
}

// eventFiles are the paths of an event's files.
func eventFiles(ctx context.Context, tx *q.Queries, id int64) ([]string, error) {
	attachments, err := tx.AttachmentsOfEvent(ctx, sql.NullInt64{Int64: id, Valid: true})
	return pathsOf(attachments), err
}

func (s *server) eventRoutes() {
	const collection, one = "/api/applications/{application_id}/events", "/api/events/{event_id}"

	create := s.route("create_event", http.MethodPost, collection, "applications")
	create.DefaultStatus = http.StatusCreated
	huma.Register(s.api, create, s.createEvent)
	describeEventForm(s.api, collection)

	huma.Register(s.api, s.route("update_event", http.MethodPatch, one, "applications"),
		func(ctx context.Context, in *struct {
			EventPath
			Body EventPatch
		}) (*eventOutput, error) {
			body, out := in.Body, &eventOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				event, err := storedEvent(ctx, tx, in.EventID)
				if err != nil {
					return err
				}
				put(&event.Type, body.Type.Value)
				if body.OccurredAt.Value != nil {
					at, err := s.toUTC(body.OccurredAt.at)
					if err != nil {
						return err
					}
					event.OccurredAt = stored.Time{Time: at}
				}
				if body.Note.Value != nil {
					event.Note = pytext.Strip(*body.Note.Value)
				}
				if err := tx.UpdateEvent(ctx, q.UpdateEventParams{
					Type: event.Type, OccurredAt: event.OccurredAt, Note: event.Note, ID: event.ID,
				}); err != nil {
					return err
				}
				out.Body, err = eventOut(ctx, tx, event)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("delete_event", http.MethodDelete, one, "applications"),
		func(ctx context.Context, in *EventPath) (*struct{}, error) {
			return nil, s.deleteEvent(ctx, in.EventID)
		})
}

// Body_create_event_api_applications__application_id__events_post is the form in the API's description, under the name
// FastAPI gives it.
type Body_create_event_api_applications__application_id__events_post struct {
	Type       string     `json:"type" enum:"sent,followed_up,reply_received,mail_sent,mail_received,call,interview,trial,offer,rejection,no_position,position_filled,withdrawn,note"`
	OccurredAt string     `json:"occurred_at"`
	Note       string     `json:"note,omitempty" required:"false"`
	Files      []formFile `json:"files,omitempty" required:"false"`
}

func describeEventForm(api huma.API, path string) {
	form := reflect.TypeFor[Body_create_event_api_applications__application_id__events_post]()
	describeForm(api, path, api.OpenAPI().Components.Schemas.Schema(form, true, ""))
}
