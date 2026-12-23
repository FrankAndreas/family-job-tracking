package inbound

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/mailparse"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/status"
)

var (
	// ErrNoMail: there is no e-mail of this id.
	ErrNoMail = errors.New("inbound: no such e-mail")
	// ErrAssigned: the e-mail has an application already.
	ErrAssigned = errors.New("inbound: the e-mail is assigned")
	// ErrNoApplication: there is no application of this id.
	ErrNoApplication = errors.New("inbound: no such application")
)

// freemail are sender domains that say nothing about the company.
var freemail = []string{"gmail.com", "googlemail.com", "gmx.ch", "gmx.net", "gmx.de", "bluewin.ch", "outlook.com",
	"hotmail.com", "live.com", "icloud.com", "me.com", "yahoo.com", "proton.me", "protonmail.com"}

// asciiLower folds as SQLite's LIKE does: ASCII letters only.
func asciiLower(value string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, value)
}

// candidates are the active applications the sender's domain belongs to (contact address or earlier e-mails): those of
// a contact address by id, then those of earlier e-mails.
//
// Python asks with LIKE, where "_" and "%" in a domain stand for anything; here a domain is only itself.
func candidates(ctx context.Context, tx *q.Queries, sender string) ([]q.Application, error) {
	domain := mailparse.SenderDomain(sender)
	if domain == "" || slices.Contains(freemail, domain) {
		return nil, nil
	}
	suffix := asciiLower("@" + domain)
	at := func(address string) bool { return strings.HasSuffix(asciiLower(address), suffix) }
	active, err := tx.ActiveApplications(ctx)
	if err != nil {
		return nil, err
	}
	var found []q.Application
	// Those that may still be found by an e-mail
	rest := map[int64]q.Application{}
	for _, a := range active {
		if at(a.ContactEmail) {
			found = append(found, a)
		} else {
			rest[a.ID] = a
		}
	}
	earlier, err := tx.MailSenders(ctx)
	if err != nil {
		return nil, err
	}
	for _, mail := range earlier {
		if a, ok := rest[mail.ApplicationID.Int64]; ok && at(mail.FromAddr) {
			found = append(found, a)
			delete(rest, a.ID)
		}
	}
	return found, nil
}

// Suggest is the candidate with the most recent activity, as a suggestion for an inbox e-mail; nil for none. Of equal
// activity the first.
func (s *Service) Suggest(ctx context.Context, sender string) (suggested *q.Application, err error) {
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		found, err := candidates(ctx, tx, sender)
		if err != nil {
			return err
		}
		var latest time.Time
		for i, a := range found {
			events, err := tx.EventsOfApplication(ctx, a.ID)
			if err != nil {
				return err
			}
			line := make([]status.Event, len(events))
			for j, e := range events {
				line[j] = status.Event{Type: e.Type, OccurredAt: e.OccurredAt.Time}
			}
			activity := a.CreatedAt.Time
			if last, ok := status.Latest(line); ok {
				activity = last.OccurredAt
			}
			if suggested == nil || activity.After(latest) {
				suggested, latest = &found[i], activity
			}
		}
		return nil
	})
	return suggested, err
}

// Held is the service with its lock taken, for a change that moves or removes a mail's files. No transaction may be
// open when it is taken.
type Held struct{ s *Service }

// Hold takes the lock; Release gives it back.
func (s *Service) Hold() Held {
	s.mu.Lock()
	return Held{s}
}

// Release gives the lock back.
func (h Held) Release() { h.s.mu.Unlock() }

// place is one file of an e-mail: its raw mail (attachment 0) or an attachment.
type place struct {
	attachment int64
	path       string
}

// mailFiles are the e-mail and where its files are.
func mailFiles(ctx context.Context, tx *q.Queries, id int64) (q.Email, []place, error) {
	email, err := tx.EmailByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return email, nil, ErrNoMail
	}
	if err != nil {
		return email, nil, err
	}
	attachments, err := tx.AttachmentsOfEmail(ctx, sql.NullInt64{Int64: id, Valid: true})
	var places []place
	if email.RawPath.String != "" {
		places = append(places, place{path: email.RawPath.String})
	}
	for _, a := range attachments {
		places = append(places, place{attachment: a.ID, path: a.Path})
	}
	return email, places, err
}

// savePlaces writes the e-mail's application and its files' paths.
func savePlaces(ctx context.Context, tx *q.Queries, email q.Email, places []place) error {
	for _, p := range places {
		if p.attachment == 0 {
			email.RawPath = sql.NullString{String: p.path, Valid: true}
		} else if err := tx.SetAttachmentPath(ctx, q.SetAttachmentPathParams{Path: p.path, ID: p.attachment}); err != nil {
			return err
		}
	}
	return tx.SetEmailPlace(ctx, q.SetEmailPlaceParams{
		ApplicationID: email.ApplicationID, RawPath: email.RawPath, ID: email.ID,
	})
}

// moving moves the e-mail's files with move, all of them or none, and then saves their rows with save; when either
// fails, the files are put back.
func (s *Service) moving(ctx context.Context, emailID int64, places []place, move func(string) (string, error),
	save func(context.Context, *q.Queries, []place) error) error {
	moved := slices.Clone(places)
	done := false
	// Also after a panic
	defer func() {
		if !done {
			s.putBack(ctx, emailID, places, moved)
		}
	}()
	for i := range moved {
		path, err := move(moved[i].path)
		if err != nil {
			return err
		}
		moved[i].path = path
	}
	if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error { return save(ctx, tx, moved) }); err != nil {
		return err
	}
	done = true
	return nil
}

// putBack undoes moves. A file that can't have its old name again gets another, and its row is told.
func (s *Service) putBack(ctx context.Context, emailID int64, before, moved []place) {
	var renamed []place
	for i := len(moved) - 1; i >= 0; i-- {
		if moved[i].path == before[i].path {
			continue
		}
		path, err := s.Files.PutBack(moved[i].path, before[i].path)
		if err != nil {
			slog.Error("A mail's file couldn't be moved back", "email_id", emailID, "error", Private(err))
		}
		if path != before[i].path {
			renamed = append(renamed, place{moved[i].attachment, path})
		}
	}
	if len(renamed) == 0 {
		return
	}
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		for _, p := range renamed {
			var err error
			if p.attachment == 0 {
				err = tx.SetEmailRawPath(ctx, q.SetEmailRawPathParams{
					RawPath: sql.NullString{String: p.path, Valid: true}, ID: emailID,
				})
			} else {
				err = tx.SetAttachmentPath(ctx, q.SetAttachmentPathParams{Path: p.path, ID: p.attachment})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("A mail's rows couldn't be told their files' names", "email_id", emailID, "error", err)
	}
}

// Assign links an inbox e-mail to an application: its files move into the company's folder, and it is added to the
// timeline. eventType "" is what the mail itself says.
func (s *Service) Assign(ctx context.Context, emailID, applicationID int64, eventType string) error {
	var found q.Application
	return s.assign(ctx, emailID, eventType,
		func(ctx context.Context, tx *q.Queries) (string, error) {
			var err error
			found, err = tx.ApplicationByID(ctx, applicationID)
			if errors.Is(err, sql.ErrNoRows) {
				err = ErrNoApplication
			}
			return found.Company, err
		},
		func(ctx context.Context, tx *q.Queries, _ q.Email) (int64, error) {
			err := stillThere(ctx, tx, found)
			if errors.Is(err, errGone) {
				err = ErrNoApplication
			}
			return found.ID, err
		})
}

// AssignNew assigns an inbox e-mail to the application of company that create makes, in the same transaction, and gives
// its id.
func (s *Service) AssignNew(ctx context.Context, emailID int64, company string,
	create func(ctx context.Context, tx *q.Queries, email q.Email) (int64, error)) (id int64, err error) {
	err = s.assign(ctx, emailID, "",
		func(context.Context, *q.Queries) (string, error) { return company, nil },
		func(ctx context.Context, tx *q.Queries, email q.Email) (int64, error) {
			id, err = create(ctx, tx, email)
			return id, err
		})
	return id, err
}

// assign is Assign, with the company looked up before the files move and the application when the rows are saved.
func (s *Service) assign(ctx context.Context, emailID int64, eventType string,
	company func(context.Context, *q.Queries) (string, error),
	application func(context.Context, *q.Queries, q.Email) (int64, error)) (err error) {
	held := s.Hold()
	defer held.Release()
	defer func() { err = Private(err) }()
	var email q.Email
	var places []place
	var name string
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		if email, places, err = mailFiles(ctx, tx, emailID); err != nil {
			return err
		}
		if email.ApplicationID.Valid {
			return ErrAssigned
		}
		name, err = company(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	move := func(path string) (string, error) { return s.Files.MoveToCompany(path, name) }
	return s.moving(ctx, emailID, places, move, func(ctx context.Context, tx *q.Queries, moved []place) error {
		id, err := application(ctx, tx, email)
		if err != nil {
			return err
		}
		email.ApplicationID = sql.NullInt64{Int64: id, Valid: true}
		if err := savePlaces(ctx, tx, email, moved); err != nil {
			return err
		}
		return addMailEvent(ctx, tx, mailEvent{
			applicationID: id, emailID: email.ID, from: email.FromAddr, subject: email.Subject,
			received: email.ReceivedAt.Time, eventType: eventType,
		}, s.now())
	})
}

// Unassign puts an e-mail back into the inbox.
func (s *Service) Unassign(ctx context.Context, emailID int64) error {
	held := s.Hold()
	defer held.Release()
	return held.Unassign(ctx, emailID, nil)
}

// Unassign puts an e-mail back into the inbox, e.g. before its timeline event is deleted: also runs in the transaction
// that saves it, and when that fails, nothing has changed.
func (h Held) Unassign(ctx context.Context, emailID int64,
	also func(context.Context, *q.Queries) error) (err error) {
	s := h.s
	defer func() { err = Private(err) }()
	var email q.Email
	var places []place
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		email, places, err = mailFiles(ctx, tx, emailID)
		return err
	})
	if err != nil {
		return err
	}
	domain := mailparse.SenderDomain(email.FromAddr)
	move := func(path string) (string, error) { return s.Files.MoveToInbox(path, domain) }
	return s.moving(ctx, emailID, places, move, func(ctx context.Context, tx *q.Queries, moved []place) error {
		email.ApplicationID = sql.NullInt64{}
		if err := savePlaces(ctx, tx, email, moved); err != nil {
			return err
		}
		if also == nil {
			return nil
		}
		return also(ctx, tx)
	})
}
