// inbox_api.py: the e-mails without an application.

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
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
)

// InboxItem is an e-mail of the inbox, with the application it may belong to.
type InboxItem struct {
	EmailOut
	Suggestion *SuggestionApplication `json:"suggestion"`
}

// AssignIn links an e-mail to an application.
type AssignIn struct {
	ApplicationID int64          `json:"application_id"`
	EventType     eventTypePatch `json:"event_type,omitempty" required:"false"`
}

// InboxApplicationIn is the new application of an e-mail.
type InboxApplicationIn struct {
	Company  companyIn      `json:"company"`
	Position textIn[max200] `json:"position,omitempty" required:"false"`
}

type inboxOutput struct{ Body []InboxItem }
type emailOutput struct{ Body EmailOut }
type createdApplication struct {
	Body struct {
		ApplicationID int64 `json:"application_id"`
	}
}

// EmailPath is the e-mail of the path.
type EmailPath struct {
	EmailID int64 `path:"email_id"`
}

// mailRefusal is the answer to the inbound service's refusals.
func mailRefusal(err error) error {
	switch {
	case errors.Is(err, inbound.ErrNoMail):
		return apierr.New(http.StatusNotFound, "Mail nicht gefunden")
	case errors.Is(err, inbound.ErrAssigned):
		return apierr.New(http.StatusConflict, "Mail ist schon zugeordnet")
	case errors.Is(err, inbound.ErrNoApplication):
		return apierr.New(http.StatusNotFound, "Bewerbung nicht gefunden")
	}
	return err
}

func storedEmail(ctx context.Context, tx *q.Queries, id int64) (q.Email, error) {
	row, err := tx.EmailByID(ctx, id)
	return orNotFound(row, err, "Mail nicht gefunden")
}

func (s *server) readEmail(ctx context.Context, id int64) (*emailOutput, error) {
	out := &emailOutput{}
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		row, err := storedEmail(ctx, tx, id)
		if err != nil {
			return err
		}
		out.Body, err = emailOut(ctx, tx, row)
		return err
	})
	return out, err
}

func (s *server) listInbox(ctx context.Context, _ *struct{}) (*inboxOutput, error) {
	out := &inboxOutput{}
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		emails, err := tx.InboxEmails(ctx)
		if err != nil {
			return err
		}
		for _, email := range emails {
			found, err := emailOut(ctx, tx, email)
			if err != nil {
				return err
			}
			out.Body = append(out.Body, InboxItem{EmailOut: found})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range out.Body {
		a, err := s.mail.Suggest(ctx, out.Body[i].FromAddr)
		if err != nil {
			return nil, err
		}
		if a != nil {
			out.Body[i].Suggestion = &SuggestionApplication{ID: a.ID, Company: a.Company, Position: a.Position}
		}
	}
	return out, nil
}

func (s *server) inboxRoutes() {
	const one = "/api/inbox/{email_id}"

	huma.Register(s.api, s.route("list_inbox", http.MethodGet, "/api/inbox", "inbox"), s.listInbox)

	huma.Register(s.api, s.route("assign_email", http.MethodPost, one+"/assign", "inbox"),
		func(ctx context.Context, in *struct {
			EmailPath
			Body AssignIn
		}) (*emailOutput, error) {
			if err := s.mail.Assign(ctx, in.EmailID, in.Body.ApplicationID, deref(in.Body.EventType.Value)); err != nil {
				return nil, mailRefusal(err)
			}
			return s.readEmail(ctx, in.EmailID)
		})

	create := s.route("create_application_from_email", http.MethodPost, one+"/create-application", "inbox")
	create.DefaultStatus = http.StatusCreated
	huma.Register(s.api, create,
		func(ctx context.Context, in *struct {
			EmailPath
			Body InboxApplicationIn
		}) (*createdApplication, error) {
			body, me := in.Body, auth.From(ctx)
			company := deref(body.Company.Value)
			id, err := s.mail.AssignNew(ctx, in.EmailID, company,
				func(ctx context.Context, tx *q.Queries, email q.Email) (int64, error) {
					tag, err := newMailTag(ctx, tx)
					if err != nil {
						return 0, err
					}
					row, err := tx.InsertApplication(ctx, q.InsertApplicationParams{
						Company: company, Position: deref(body.Position.Value), ContactEmail: email.FromAddr,
						Channel: "email", MailTag: tag, CreatedAt: stored.Time{Time: s.now()},
						CreatedBy: sql.NullInt64{Int64: me.ID, Valid: true},
					})
					return row.ID, err
				})
			if err != nil {
				return nil, mailRefusal(err)
			}
			out := &createdApplication{}
			out.Body.ApplicationID = id
			return out, nil
		})

	huma.Register(s.api, s.route("dismiss_email", http.MethodPost, one+"/dismiss", "inbox"),
		func(ctx context.Context, in *EmailPath) (*struct{}, error) {
			return nil, s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				email, err := storedEmail(ctx, tx, in.EmailID)
				if err != nil {
					return err
				}
				if email.ApplicationID.Valid {
					return mailRefusal(inbound.ErrAssigned)
				}
				return tx.DismissEmail(ctx, email.ID)
			})
		})
}
