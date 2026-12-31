// applications_api.py: the applications. Their events, files and the dashboard are in the files beside this one.

package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/files"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
)

// route is an operation behind these guards.
func (s *server) route(id, method, path, tag string, guard ...func(huma.Context, func(huma.Context))) huma.Operation {
	if len(guard) == 0 {
		guard = huma.Middlewares{s.Auth.LoggedIn(s.api)}
	}
	return huma.Operation{OperationID: id, Method: method, Path: path, Middlewares: guard, Tags: []string{tag}}
}

// now is the moment as stored: UTC, to the microsecond.
func (s *server) now() time.Time { return s.Now().UTC().Truncate(time.Microsecond) }

func (s *server) files() files.Store { return files.Store{Dir: s.Settings.FilesDir()} }

// inTx runs fn in one transaction, which finishes when the client hangs up.
func (s *server) inTx(ctx context.Context, fn func(context.Context, *q.Queries) error) error {
	ctx = context.WithoutCancel(ctx)
	return db.InTx(ctx, s.DB, func(tx *q.Queries) error { return fn(ctx, tx) })
}

func orNotFound[T any](row T, err error, detail string) (T, error) {
	if errors.Is(err, sql.ErrNoRows) {
		err = apierr.New(http.StatusNotFound, detail)
	}
	return row, err
}

func storedApplication(ctx context.Context, tx *q.Queries, id int64) (q.Application, error) {
	row, err := tx.ApplicationByID(ctx, id)
	return orNotFound(row, err, "Bewerbung nicht gefunden")
}

// No 0/o, 1/l/i: the tag is read and typed by people
const tagAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

func newMailTag(ctx context.Context, tx *q.Queries) (string, error) {
	for {
		tag := make([]byte, 4)
		for i := range tag {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(tagAlphabet))))
			if err != nil {
				return "", err
			}
			tag[i] = tagAlphabet[n.Int64()]
		}
		taken, err := tx.MailTagTaken(ctx, string(tag))
		if err != nil || taken == 0 {
			return string(tag), err
		}
	}
}

// ApplicationIn is a new application (schemas.ApplicationIn): a field left out is empty, a null is refused.
type ApplicationIn struct {
	Company      companyIn         `json:"company"`
	Position     textIn[max200]    `json:"position,omitempty" required:"false"`
	Location     textIn[max200]    `json:"location,omitempty" required:"false"`
	ContactName  textIn[max200]    `json:"contact_name,omitempty" required:"false"`
	ContactEmail lowerIn[max200]   `json:"contact_email,omitempty" required:"false"`
	ContactPhone textIn[max50]     `json:"contact_phone,omitempty" required:"false"`
	PostingURL   textIn[max500]    `json:"posting_url,omitempty" required:"false"`
	Channel      channelIn         `json:"channel,omitempty" required:"false"`
	Notes        textIn[unlimited] `json:"notes,omitempty" required:"false"`
}

// ApplicationPatch changes an application: fields left out or sent as null stay unchanged, but a null
// snoozed_until ends the snooze.
type ApplicationPatch struct {
	Company      companyPatch         `json:"company,omitempty" required:"false"`
	Position     textPatch[max200]    `json:"position,omitempty" required:"false"`
	Location     textPatch[max200]    `json:"location,omitempty" required:"false"`
	ContactName  textPatch[max200]    `json:"contact_name,omitempty" required:"false"`
	ContactEmail lowerPatch[max200]   `json:"contact_email,omitempty" required:"false"`
	ContactPhone textPatch[max50]     `json:"contact_phone,omitempty" required:"false"`
	PostingURL   textPatch[max500]    `json:"posting_url,omitempty" required:"false"`
	Channel      channelPatch         `json:"channel,omitempty" required:"false"`
	Notes        textPatch[unlimited] `json:"notes,omitempty" required:"false"`
	Archived     flagChange           `json:"archived,omitempty" required:"false"`
	SnoozedUntil dateChange           `json:"snoozed_until,omitempty" required:"false"`
}

func put(into *string, value *string) {
	if value != nil {
		*into = *value
	}
}

// listInput is the list's query, read as FastAPI reads it: of a parameter sent twice the last counts, and a yes or no
// in pydantic's words.
type listInput struct {
	Status          string `query:"status"`
	Q               string `query:"q"`
	IncludeArchived string `query:"include_archived"`
	includeArchived bool
}

// Resolve implements huma.Resolver.
func (in *listInput) Resolve(ctx huma.Context) []error {
	r, _ := humago.Unwrap(ctx)
	query := r.URL.Query()
	last := func(name string) (string, bool) {
		values := query[name]
		if len(values) == 0 {
			return "", false
		}
		return values[len(values)-1], true
	}
	in.Status, _ = last("status")
	in.Q, _ = last("q")
	if value, sent := last("include_archived"); sent {
		switch strings.ToLower(value) {
		case "1", "on", "t", "true", "y", "yes":
			in.includeArchived = true
		case "0", "off", "f", "false", "n", "no":
		default:
			return []error{&huma.ErrorDetail{Location: "query.include_archived", Message: "invalid boolean"}}
		}
	}
	return nil
}

type detailOutput struct{ Body DetailOut }
type summariesOutput struct{ Body []SummaryOut }

// ApplicationPath is the application of the path.
type ApplicationPath struct {
	ApplicationID int64 `path:"application_id"`
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *server) applicationRoutes() {
	const all, one = "/api/applications", "/api/applications/{application_id}"

	huma.Register(s.api, s.route("list_applications", http.MethodGet, all, "applications"),
		func(ctx context.Context, in *listInput) (*summariesOutput, error) {
			var items []SummaryOut
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				settings, err := getSettings(ctx, tx)
				if err != nil {
					return err
				}
				items, err = summaries(ctx, tx, settings.FollowupDays, s.now(), s.Settings.Zone)
				return err
			})
			if err != nil {
				return nil, err
			}
			needle := pytext.Casefold(in.Q)
			found := func(text string) bool { return strings.Contains(pytext.Casefold(text), needle) }
			items = slices.DeleteFunc(items, func(i SummaryOut) bool {
				return !in.includeArchived && i.Archived || in.Status != "" && i.Status != in.Status ||
					in.Q != "" && !found(i.Company) && !found(i.Position) && !found(i.Location)
			})
			// Most recent activity first; applications without events last. By the API's text, as Python
			slices.SortStableFunc(items, func(a, b SummaryOut) int {
				return cmp.Compare(deref(b.LastEventAt), deref(a.LastEventAt))
			})
			return &summariesOutput{items}, nil
		})

	create := s.route("create_application", http.MethodPost, all, "applications")
	create.DefaultStatus = http.StatusCreated
	huma.Register(s.api, create,
		func(ctx context.Context, in *struct{ Body ApplicationIn }) (*detailOutput, error) {
			body, me := in.Body, auth.From(ctx)
			channel := "email"
			put(&channel, body.Channel.Value)
			out := &detailOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				tag, err := newMailTag(ctx, tx)
				if err != nil {
					return err
				}
				now := s.now()
				row, err := tx.InsertApplication(ctx, q.InsertApplicationParams{
					Company: deref(body.Company.Value), Position: deref(body.Position.Value),
					Location: deref(body.Location.Value), ContactName: deref(body.ContactName.Value),
					ContactEmail: deref(body.ContactEmail.Value), ContactPhone: deref(body.ContactPhone.Value),
					PostingUrl: deref(body.PostingURL.Value), Channel: channel, Notes: deref(body.Notes.Value),
					MailTag: tag, CreatedAt: stored.Time{Time: now}, CreatedBy: sql.NullInt64{Int64: me.ID, Valid: true},
				})
				if err != nil {
					return err
				}
				out.Body, err = detail(ctx, tx, row, now, s.Settings.Zone)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("read_application", http.MethodGet, one, "applications"),
		func(ctx context.Context, in *ApplicationPath) (*detailOutput, error) {
			out := &detailOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := storedApplication(ctx, tx, in.ApplicationID)
				if err != nil {
					return err
				}
				out.Body, err = detail(ctx, tx, row, s.now(), s.Settings.Zone)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("update_application", http.MethodPatch, one, "applications"),
		func(ctx context.Context, in *struct {
			ApplicationPath
			Body ApplicationPatch
		}) (*detailOutput, error) {
			body, out := in.Body, &detailOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := storedApplication(ctx, tx, in.ApplicationID)
				if err != nil {
					return err
				}
				put(&row.Company, body.Company.Value)
				put(&row.Position, body.Position.Value)
				put(&row.Location, body.Location.Value)
				put(&row.ContactName, body.ContactName.Value)
				put(&row.ContactEmail, body.ContactEmail.Value)
				put(&row.ContactPhone, body.ContactPhone.Value)
				put(&row.PostingUrl, body.PostingURL.Value)
				put(&row.Channel, body.Channel.Value)
				put(&row.Notes, body.Notes.Value)
				if body.Archived.Value != nil {
					row.Archived = *body.Archived.Value
				}
				if body.SnoozedUntil.Set {
					row.SnoozedUntil = body.SnoozedUntil.date
				}
				if err := tx.UpdateApplication(ctx, q.UpdateApplicationParams{
					Company: row.Company, Position: row.Position, Location: row.Location, ContactName: row.ContactName,
					ContactEmail: row.ContactEmail, ContactPhone: row.ContactPhone, PostingUrl: row.PostingUrl,
					Channel: row.Channel, Notes: row.Notes, Archived: row.Archived, SnoozedUntil: row.SnoozedUntil,
					ID: row.ID,
				}); err != nil {
					return err
				}
				out.Body, err = detail(ctx, tx, row, s.now(), s.Settings.Zone)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("delete_application", http.MethodDelete, one, "applications"),
		func(ctx context.Context, in *ApplicationPath) (*struct{}, error) {
			return nil, s.deleteApplication(ctx, in.ApplicationID)
		})
}

// errHasMails: deleting it removes e-mails, so the mails' lock is needed first.
var errHasMails = errors.New("applications: it has e-mails")

// deleteApplication removes an application with its timeline and e-mails.
func (s *server) deleteApplication(ctx context.Context, id int64) error {
	var paths []string
	remove := func(mails bool) error {
		return s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
			if _, err := storedApplication(ctx, tx, id); err != nil {
				return err
			}
			if !mails {
				emails, err := tx.EmailsOfApplication(ctx, sql.NullInt64{Int64: id, Valid: true})
				if err != nil {
					return err
				}
				if len(emails) > 0 {
					return errHasMails
				}
			}
			if paths, err = applicationFiles(ctx, tx, id); err != nil {
				return err
			}
			return tx.DeleteApplication(ctx, id)
		})
	}
	err := remove(false)
	if errors.Is(err, errHasMails) {
		held := s.mail.Hold()
		defer held.Release()
		err = remove(true)
	}
	if err == nil {
		s.deleteFiles(paths)
	}
	return err
}

// applicationFiles are the paths of the files of the application's events and e-mails.
func applicationFiles(ctx context.Context, tx *q.Queries, id int64) (paths []string, err error) {
	events, err := tx.EventsOfApplication(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		found, err := eventFiles(ctx, tx, event.ID)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	emails, err := tx.EmailsOfApplication(ctx, sql.NullInt64{Int64: id, Valid: true})
	if err != nil {
		return nil, err
	}
	for _, email := range emails {
		attachments, err := tx.AttachmentsOfEmail(ctx, sql.NullInt64{Int64: email.ID, Valid: true})
		if err != nil {
			return nil, err
		}
		paths = append(paths, pathsOf(attachments)...)
		if email.RawPath.String != "" {
			paths = append(paths, email.RawPath.String)
		}
	}
	return paths, nil
}
