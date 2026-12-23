// suggestions_api.py: links to open apprenticeships that someone suggests applying for.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/suggestions"
)

// SuggestionApplication is the application a suggestion became.
type SuggestionApplication struct {
	ID       int64  `json:"id"`
	Company  string `json:"company"`
	Position string `json:"position"`
}

// SuggestionOut is a suggestion as answered.
type SuggestionOut struct {
	ID             int64                  `json:"id"`
	URL            string                 `json:"url"`
	Company        string                 `json:"company"`
	Position       string                 `json:"position"`
	Location       string                 `json:"location"`
	Deadline       *string                `json:"deadline" nullable:"true"`
	Note           string                 `json:"note"`
	Status         string                 `json:"status"`
	DeclineReason  string                 `json:"decline_reason"`
	Source         string                 `json:"source"`
	CreatedAt      string                 `json:"created_at"`
	CreatedByName  *string                `json:"created_by_name" nullable:"true"`
	DecidedAt      *string                `json:"decided_at" nullable:"true"`
	DecidedByName  *string                `json:"decided_by_name" nullable:"true"`
	Application    *SuggestionApplication `json:"application"`
	DeadlinePassed bool                   `json:"deadline_passed"`
}

// SuggestionIn is a new suggestion.
type SuggestionIn struct {
	URL      linkIn            `json:"url"`
	Company  textIn[max200]    `json:"company,omitempty" required:"false"`
	Position textIn[max200]    `json:"position,omitempty" required:"false"`
	Location textIn[max200]    `json:"location,omitempty" required:"false"`
	Deadline dateChange        `json:"deadline,omitempty" required:"false"`
	Note     textIn[unlimited] `json:"note,omitempty" required:"false"`
}

// SuggestionPatch changes one: fields left out stay unchanged; null clears only the deadline.
type SuggestionPatch struct {
	URL      linkPatch            `json:"url,omitempty" required:"false"`
	Company  textPatch[max200]    `json:"company,omitempty" required:"false"`
	Position textPatch[max200]    `json:"position,omitempty" required:"false"`
	Location textPatch[max200]    `json:"location,omitempty" required:"false"`
	Deadline dateChange           `json:"deadline,omitempty" required:"false"`
	Note     textPatch[unlimited] `json:"note,omitempty" required:"false"`
}

// SuggestionApplyIn overrides values for the new application; left out means the suggestion's.
type SuggestionApplyIn struct {
	Company  textPatch[max200] `json:"company,omitempty" required:"false"`
	Position textPatch[max200] `json:"position,omitempty" required:"false"`
	Location textPatch[max200] `json:"location,omitempty" required:"false"`
}

// SuggestionDeclineIn says why not.
type SuggestionDeclineIn struct {
	Reason textIn[unlimited] `json:"reason,omitempty" required:"false"`
}

// SuggestionCheckIn is a link to look at before it is suggested.
type SuggestionCheckIn struct {
	URL linkIn `json:"url"`
}

// SuggestionCheckOut is what is known of a link.
type SuggestionCheckOut struct {
	Duplicates []suggestions.Duplicate `json:"duplicates"`
	Title      *string                 `json:"title" nullable:"true"`
}

type suggestionOutput struct{ Body SuggestionOut }

// SuggestionPath is the suggestion of the path.
type SuggestionPath struct {
	SuggestionID int64 `path:"suggestion_id"`
}

const open = "open"

func storedSuggestion(ctx context.Context, tx *q.Queries, id int64) (q.Suggestion, error) {
	row, err := tx.SuggestionByID(ctx, id)
	return orNotFound(row, err, "Vorschlag nicht gefunden")
}

func openSuggestion(ctx context.Context, tx *q.Queries, id int64) (q.Suggestion, error) {
	row, err := storedSuggestion(ctx, tx, id)
	if err == nil && row.Status != open {
		err = apierr.New(http.StatusConflict, "Über diesen Vorschlag ist schon entschieden")
	}
	return row, err
}

// suggestionOut is views.suggestion_out.
func (s *server) suggestionOut(ctx context.Context, tx *q.Queries, row q.Suggestion) (out SuggestionOut, err error) {
	out = SuggestionOut{ID: row.ID, URL: row.Url, Company: row.Company, Position: row.Position, Location: row.Location,
		Note: row.Note, Status: row.Status, DeclineReason: row.DeclineReason, Source: row.Source,
		CreatedAt: localtime.ISO(row.CreatedAt.Time)}
	if row.Deadline.Valid {
		day := row.Deadline.V.Format("2006-01-02")
		out.Deadline = &day
		out.DeadlinePassed = row.Deadline.V.Before(localtime.Day(s.now(), s.Settings.Zone).Time)
	}
	if row.DecidedAt.Valid {
		at := localtime.ISO(row.DecidedAt.V.Time)
		out.DecidedAt = &at
	}
	if out.CreatedByName, err = creatorName(ctx, tx, row.CreatedBy); err != nil {
		return out, err
	}
	if out.DecidedByName, err = creatorName(ctx, tx, row.DecidedBy); err != nil {
		return out, err
	}
	if row.ApplicationID.Valid {
		a, err := tx.ApplicationByID(ctx, row.ApplicationID.Int64)
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out.Application = &SuggestionApplication{ID: a.ID, Company: a.Company, Position: a.Position}
	}
	return out, nil
}

// saveSuggestion writes the row and answers it.
func (s *server) saveSuggestion(ctx context.Context, tx *q.Queries, row q.Suggestion) (SuggestionOut, error) {
	if err := tx.UpdateSuggestion(ctx, q.UpdateSuggestionParams{
		Url: row.Url, UrlKey: row.UrlKey, Company: row.Company, Position: row.Position, Location: row.Location,
		Deadline: row.Deadline, Note: row.Note, Status: row.Status, DeclineReason: row.DeclineReason,
		ApplicationID: row.ApplicationID, DecidedBy: row.DecidedBy, DecidedAt: row.DecidedAt, ID: row.ID,
	}); err != nil {
		return SuggestionOut{}, err
	}
	return s.suggestionOut(ctx, tx, row)
}

// decided marks the suggestion as decided by the person, now.
func (s *server) decided(ctx context.Context, row *q.Suggestion, status string) {
	row.Status = status
	row.DecidedBy = sql.NullInt64{Int64: auth.From(ctx).ID, Valid: true}
	row.DecidedAt = stored.NullTime{V: stored.Time{Time: s.now()}, Valid: true}
}

// chosen is the value given, else the suggestion's, trimmed.
func chosen(given *string, own string) string {
	put(&own, given)
	return pytext.Strip(own)
}

func (s *server) suggestionRoutes() {
	const all, one = "/api/suggestions", "/api/suggestions/{suggestion_id}"

	huma.Register(s.api, s.route("list_suggestions", http.MethodGet, all, "suggestions"),
		func(ctx context.Context, _ *struct{}) (*struct{ Body []SuggestionOut }, error) {
			out := &struct{ Body []SuggestionOut }{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				rows, err := tx.SuggestionsNewestFirst(ctx)
				if err != nil {
					return err
				}
				for _, row := range rows {
					item, err := s.suggestionOut(ctx, tx, row)
					if err != nil {
						return err
					}
					out.Body = append(out.Body, item)
				}
				return nil
			})
			return out, err
		})

	create := s.route("create_suggestion", http.MethodPost, all, "suggestions")
	create.DefaultStatus = http.StatusCreated
	huma.Register(s.api, create,
		func(ctx context.Context, in *struct{ Body SuggestionIn }) (*suggestionOutput, error) {
			body, out := in.Body, &suggestionOutput{}
			link := deref(body.URL.Value)
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := tx.InsertSuggestion(ctx, q.InsertSuggestionParams{
					Url: link, UrlKey: suggestions.NormalizeURL(link), Company: deref(body.Company.Value),
					Position: deref(body.Position.Value), Location: deref(body.Location.Value),
					Deadline: body.Deadline.date, Note: deref(body.Note.Value), Status: open, Source: "app",
					CreatedBy: sql.NullInt64{Int64: auth.From(ctx).ID, Valid: true},
					CreatedAt: stored.Time{Time: s.now()},
				})
				if err != nil {
					return err
				}
				out.Body, err = s.suggestionOut(ctx, tx, row)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("check_link", http.MethodPost, all+"/check", "suggestions"),
		func(ctx context.Context, in *struct{ Body SuggestionCheckIn }) (*struct{ Body SuggestionCheckOut }, error) {
			link, out := deref(in.Body.URL.Value), &struct{ Body SuggestionCheckOut }{}
			// The fetch may take seconds: before, and without, the database
			out.Body.Title = s.Titles.Title(ctx, link)
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
				out.Body.Duplicates, err = suggestions.FindDuplicates(ctx, tx, link, 0)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("update_suggestion", http.MethodPatch, one, "suggestions"),
		func(ctx context.Context, in *struct {
			SuggestionPath
			Body SuggestionPatch
		}) (*suggestionOutput, error) {
			body, out := in.Body, &suggestionOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := storedSuggestion(ctx, tx, in.SuggestionID)
				if err != nil {
					return err
				}
				put(&row.Url, body.URL.Value)
				put(&row.Company, body.Company.Value)
				put(&row.Position, body.Position.Value)
				put(&row.Location, body.Location.Value)
				put(&row.Note, body.Note.Value)
				if body.Deadline.Set {
					row.Deadline = body.Deadline.date
				}
				row.UrlKey = suggestions.NormalizeURL(row.Url)
				out.Body, err = s.saveSuggestion(ctx, tx, row)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("delete_suggestion", http.MethodDelete, one, "suggestions"),
		func(ctx context.Context, in *SuggestionPath) (*struct{}, error) {
			return nil, s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				if _, err := storedSuggestion(ctx, tx, in.SuggestionID); err != nil {
					return err
				}
				return tx.DeleteSuggestion(ctx, in.SuggestionID)
			})
		})

	type applied struct {
		Body struct {
			ApplicationID int64 `json:"application_id"`
		}
	}
	apply := s.route("apply_suggestion", http.MethodPost, one+"/apply", "suggestions")
	apply.DefaultStatus = http.StatusCreated
	huma.Register(s.api, apply,
		func(ctx context.Context, in *struct {
			SuggestionPath
			Body SuggestionApplyIn
		}) (*applied, error) {
			body, out := in.Body, &applied{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := openSuggestion(ctx, tx, in.SuggestionID)
				if err != nil {
					return err
				}
				row.Company = chosen(body.Company.Value, row.Company)
				row.Position = chosen(body.Position.Value, row.Position)
				row.Location = chosen(body.Location.Value, row.Location)
				if row.Company == "" {
					return apierr.New(http.StatusUnprocessableEntity, "Firma fehlt")
				}
				tag, err := newMailTag(ctx, tx)
				if err != nil {
					return err
				}
				application, err := tx.InsertApplication(ctx, q.InsertApplicationParams{
					Company: row.Company, Position: row.Position, Location: row.Location, PostingUrl: row.Url,
					Channel: "email", Notes: row.Note, MailTag: tag, CreatedAt: stored.Time{Time: s.now()},
					CreatedBy: sql.NullInt64{Int64: auth.From(ctx).ID, Valid: true},
				})
				if err != nil {
					return err
				}
				s.decided(ctx, &row, "applied")
				row.ApplicationID = sql.NullInt64{Int64: application.ID, Valid: true}
				out.Body.ApplicationID = application.ID
				_, err = s.saveSuggestion(ctx, tx, row)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("decline_suggestion", http.MethodPost, one+"/decline", "suggestions"),
		func(ctx context.Context, in *struct {
			SuggestionPath
			Body SuggestionDeclineIn
		}) (*suggestionOutput, error) {
			out := &suggestionOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := openSuggestion(ctx, tx, in.SuggestionID)
				if err != nil {
					return err
				}
				s.decided(ctx, &row, "declined")
				row.DeclineReason = pytext.Strip(deref(in.Body.Reason.Value))
				out.Body, err = s.saveSuggestion(ctx, tx, row)
				return err
			})
			return out, err
		})

	huma.Register(s.api, s.route("reopen_suggestion", http.MethodPost, one+"/reopen", "suggestions"),
		func(ctx context.Context, in *SuggestionPath) (*suggestionOutput, error) {
			out := &suggestionOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := storedSuggestion(ctx, tx, in.SuggestionID)
				if err != nil {
					return err
				}
				if row.Status == open {
					return apierr.New(http.StatusConflict, "Der Vorschlag ist schon offen")
				}
				row.Status, row.DeclineReason = open, ""
				row.DecidedBy, row.DecidedAt, row.ApplicationID = sql.NullInt64{}, stored.NullTime{}, sql.NullInt64{}
				out.Body, err = s.saveSuggestion(ctx, tx, row)
				return err
			})
			return out, err
		})
}
