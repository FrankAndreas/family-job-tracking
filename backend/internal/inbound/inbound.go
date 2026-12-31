// Package inbound is inbound.py: an incoming e-mail goes into its application's timeline, otherwise into the inbox, and
// from there to an application and back.
//
// A mail is never lost and never half stored: its files are written first, then all its rows in one transaction, and
// the files are removed again when that fails. Moves are undone when saving fails.
//
// One lock covers everything that writes, moves or removes a mail's files. It is taken before the database is, never
// inside a transaction: there is one database connection, which isn't held while a mail is parsed or files are written.
package inbound

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/files"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/mailparse"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

const unreadableSubject = "(konnte nicht gelesen werden)"

// What Process did with a mail.
const (
	Stored    = "stored"
	Duplicate = "duplicate"
	Suggested = "suggestions"
)

// Result is what became of a mail.
type Result struct {
	Status string
	// Of a stored mail
	EmailID       int64
	ApplicationID *int64
	// Of a suggestion mail, also one that is stored
	SuggestionIDs []int64
	// Of a suggestion mail that made none, the first time it is delivered
	Known *Known
}

// Known is what to tell the sender of a mail whose links are all known.
type Known struct {
	To, MessageID string
	Links         []suggestions.KnownLink
}

// Service takes mails in and moves them. Its methods must be the only ones that move a mail's files.
type Service struct {
	DB    *sql.DB
	Files files.Store
	// Now is the clock (nil: the real one)
	Now  func() time.Time
	Zone *time.Location

	mu sync.Mutex
	// suggested are the Message-IDs of the suggestion mails of the last day, which aren't stored: the same mail comes
	// once for each address, or again
	suggested map[string]time.Time
	// Stand-ins of the tests: the mail reader, and a moment between a mail's files and its rows
	read    func([]byte, string, *time.Location) (*mailparse.Mail, error)
	written func()
}

func (s *Service) now() time.Time {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return now().UTC().Truncate(time.Microsecond)
}

// inTx runs fn in one transaction, which finishes when the client hangs up.
func (s *Service) inTx(ctx context.Context, fn func(context.Context, *q.Queries) error) error {
	ctx = context.WithoutCancel(ctx)
	return db.InTx(ctx, s.DB, func(tx *q.Queries) error { return fn(ctx, tx) })
}

// Private is err without the names of files, which can name a mail's sender and subject: for what gets logged.
func Private(err error) error {
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case errors.As(err, &path):
		return fmt.Errorf("inbound: a file: %s: %w", path.Op, path.Err)
	case errors.As(err, &link):
		return fmt.Errorf("inbound: a file: %s: %w", link.Op, link.Err)
	}
	return err
}

// parse is mailparse.Parse, which never takes the server down: a crash of the reader makes the mail unreadable.
func (s *Service) parse(raw []byte, envelopeTo string) (mail *mailparse.Mail, err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// Only Go's own texts of a crash, which quote nothing of the mail
		what := fmt.Sprintf("%T", p)
		if crash, ok := p.(runtime.Error); ok {
			what = crash.Error()
		}
		slog.Error("The mail reader crashed", "panic", what, "stack", string(debug.Stack()))
		mail, err = nil, errors.New("Fehler beim Lesen der Mail")
	}()
	read := mailparse.Parse
	if s.read != nil {
		read = s.read
	}
	return read(raw, envelopeTo, s.Zone)
}

// text makes sure that what is stored is UTF-8, which Python needs to read it.
func text(value string) string { return strings.ToValidUTF8(value, "\ufffd") }

func setInbound(ctx context.Context, tx *q.Queries, now time.Time, parseError sql.NullString) error {
	if err := tx.EnsureSettings(ctx); err != nil {
		return err
	}
	return tx.SetInbound(ctx, q.SetInboundParams{
		LastInboundAt:    stored.NullTime{V: stored.Time{Time: now}, Valid: true},
		LastInboundError: parseError,
	})
}

// Process stores an incoming e-mail in its application's timeline, otherwise in the inbox.
//
// The application is the one of the +tag, or for an untagged e-mail the only active one its sender's domain fits. A
// mail from a user to the +vorschlag address turns its links into suggestions, if the sender isn't forged; it is stored
// only if it is to an application's address, too. A mail whose Message-ID was stored before is a duplicate (the worker
// delivered it twice).
//
// On an error nothing of the mail is kept, and the worker's own rules apply.
func (s *Service) Process(ctx context.Context, raw []byte, envelopeTo string) (result Result, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { err = Private(err) }()
	now := s.now()
	mail, parseError := s.parse(raw, envelopeTo)
	if parseError != nil {
		return s.storeUnreadable(ctx, raw, parseError, now)
	}
	in := incoming{raw: raw, mail: mail}
	// All that reads the text, before the database is held
	if _, ok := mailparse.FindTag(mail.Recipients, func(tag string) bool { return tag == suggestions.Tag }); ok {
		in.toSuggestions = true
		in.links = suggestions.LinksOfMail(mail.Body, mail.HTMLLinks, mail.SignatureLinks)
	}
	if isForward(mail.Subject) {
		in.forward, in.original = true, forwardedSender(mail.Body)
	}
	// Again only when the application found was deleted meanwhile, then without it
	for {
		result, err = s.attempt(ctx, in, now)
		if errors.Is(err, errGone) {
			continue
		}
		if err == nil && result.Status == Suggested && s.again(mail.MessageID, now) {
			result.Known = nil
		}
		return result, err
	}
}

// again notes a suggestion mail and says whether it came before, within a day.
func (s *Service) again(messageID string, now time.Time) bool {
	maps.DeleteFunc(s.suggested, func(_ string, at time.Time) bool { return now.Sub(at) > 24*time.Hour })
	_, before := s.suggested[messageID]
	if s.suggested == nil {
		s.suggested = map[string]time.Time{}
	}
	s.suggested[messageID] = now
	return before
}

type incoming struct {
	raw           []byte
	mail          *mailparse.Mail
	toSuggestions bool
	links         []string
	forward       bool
	original      string
}

// plan is where a mail goes, as looked up before its files are written.
type plan struct {
	sender    string
	eventType string
	// The user whose links become suggestions as well, 0 for none
	suggests int64
	// nil for the inbox
	application *q.Application
}

var errGone = errors.New("inbound: the application is gone")

// attempt is one try to store a mail: look up, write the files, save the rows.
func (s *Service) attempt(ctx context.Context, in incoming, now time.Time) (result Result, err error) {
	var p plan
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		result, p, err = look(ctx, tx, in, now)
		return err
	})
	if err != nil || result.Status != "" {
		return result, err
	}
	var written []string
	saved := false
	// Also after a panic
	defer func() {
		if !saved {
			s.remove(written)
		}
	}()
	received := now
	if in.mail.Date != nil {
		received = in.mail.Date.UTC()
	}
	day := localtime.Day(received, s.Zone)
	save := func(name string, content []byte) (path string, err error) {
		if p.application != nil {
			path, _, err = s.Files.ForCompany(p.application.Company, day, name, bytes.NewReader(content))
		} else {
			path, _, err = s.Files.InInbox(mailparse.SenderDomain(p.sender), day, name, bytes.NewReader(content))
		}
		if err == nil {
			written = append(written, path)
		}
		return path, err
	}
	rawPath, err := save(rawName(in.mail.Subject), in.raw)
	if err != nil {
		return Result{}, err
	}
	paths := make([]string, len(in.mail.Attachments))
	for i, attachment := range in.mail.Attachments {
		if paths[i], err = save(attachment.Filename, attachment.Content); err != nil {
			return Result{}, err
		}
	}
	if s.written != nil {
		s.written()
	}
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		params := q.InsertEmailParams{
			MessageID: text(in.mail.MessageID), FromAddr: text(p.sender), ToAddrs: text(strings.Join(in.mail.To, ", ")),
			Subject: text(in.mail.Subject), BodyText: text(in.mail.Body), ReceivedAt: stored.Time{Time: received},
			RawPath: sql.NullString{String: rawPath, Valid: true}, CreatedAt: stored.Time{Time: now},
		}
		if p.application != nil {
			if err := stillThere(ctx, tx, *p.application); err != nil {
				return err
			}
			params.ApplicationID = sql.NullInt64{Int64: p.application.ID, Valid: true}
		}
		id, err := tx.InsertEmail(ctx, params)
		if err != nil {
			return err
		}
		for i, attachment := range in.mail.Attachments {
			if err := tx.InsertEmailAttachment(ctx, q.InsertEmailAttachmentParams{
				EmailID: sql.NullInt64{Int64: id, Valid: true}, Filename: text(attachment.Filename), Path: paths[i],
				ContentType: text(attachment.ContentType), Size: int64(len(attachment.Content)),
				CreatedAt: stored.Time{Time: now},
			}); err != nil {
				return err
			}
		}
		result = Result{Status: Stored, EmailID: id}
		if p.suggests != 0 {
			if result.SuggestionIDs, err = suggestions.CreateFromMail(ctx, tx, p.suggests, in.links, text(in.mail.Subject), now); err != nil {
				return err
			}
		}
		if p.application != nil {
			result.ApplicationID = &p.application.ID
			err := addMailEvent(ctx, tx, mailEvent{
				applicationID: p.application.ID, emailID: id, from: params.FromAddr, subject: params.Subject,
				received: received, eventType: p.eventType,
			}, now)
			if err != nil {
				return err
			}
		}
		return setInbound(ctx, tx, now, sql.NullString{})
	})
	if err != nil {
		return Result{}, err
	}
	saved = true
	return result, nil
}

// look reads what decides where a mail goes. A duplicate and a suggestion mail are done with here: their result has a
// status.
func look(ctx context.Context, tx *q.Queries, in incoming, now time.Time) (result Result, p plan, err error) {
	mail := in.mail
	known, err := tx.CountEmailsByMessageID(ctx, text(mail.MessageID))
	if err != nil {
		return result, p, err
	}
	applications, err := tx.AllApplications(ctx)
	if err != nil {
		return result, p, err
	}
	tags := map[string]int{}
	for i, a := range applications {
		tags[a.MailTag] = i
	}
	tag, tagged := mailparse.FindTag(mail.Recipients, func(tag string) bool { _, ok := tags[tag]; return ok })
	if tagged {
		p.application = &applications[tags[tag]]
	}
	if in.toSuggestions && len(in.links) > 0 {
		// Only people the family hub lists send suggestions in
		sender, err := tx.ActiveUserByEmail(ctx, sql.NullString{String: mail.From, Valid: true})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result, p, err
		}
		switch {
		case err == nil && !mail.SenderProved:
			// Kept with its .eml, whose first Authentication-Results says why
			slog.Warn("A suggestion mail names a user, but Cloudflare did not confirm the sender: it goes to the inbox")
		case err == nil && tagged && known == 0:
			// Also to an application: saved together with the mail
			p.suggests = sender.ID
		case err == nil:
			// Also when the mail is stored: it is delivered once for each address, this one perhaps last. Links known
			// already make no second suggestion
			ids, err := suggestions.CreateFromMail(ctx, tx, sender.ID, in.links, text(mail.Subject), now)
			if err != nil {
				return result, p, err
			}
			result = Result{Status: Suggested, SuggestionIDs: ids}
			// Stored for an application before, it may have made its suggestions then
			if len(ids) == 0 && known == 0 {
				links, err := suggestions.KnownLinks(ctx, tx, in.links)
				if err != nil {
					return Result{}, p, err
				}
				result.Known = &Known{To: sender.Email.String, MessageID: mail.MessageID, Links: links}
			}
			return result, p, setInbound(ctx, tx, now, sql.NullString{})
		}
		// From someone else, or forged: keep it like any other mail
	}
	if known > 0 {
		return Result{Status: Duplicate}, p, setInbound(ctx, tx, now, sql.NullString{})
	}

	// A reply one of us forwarded: file it under the company that wrote it
	own, err := userAddresses(ctx, tx)
	if err != nil {
		return result, p, err
	}
	p.sender = mail.From
	if own[p.sender] && in.forward && (in.original == "" || !own[in.original]) {
		if in.original != "" {
			p.sender = in.original
		}
		p.eventType = "reply_received"
	}

	if tagged {
		return result, p, nil
	}
	// A user's own mail (e.g. forwarded) never matches by its domain
	if !own[p.sender] {
		found, err := candidates(ctx, tx, p.sender)
		if err != nil {
			return result, p, err
		}
		if len(found) == 1 {
			p.application = &found[0]
		}
	}
	return result, p, nil
}

func userAddresses(ctx context.Context, tx *q.Queries) (map[string]bool, error) {
	rows, err := tx.UserEmails(ctx)
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, email := range rows {
		own[email.String] = true
	}
	return own, nil
}

// stillThere is errGone unless the application found earlier is still there. SQLite gives a deleted application's id to
// the next one, so the tag and the time it was made must be the same.
func stillThere(ctx context.Context, tx *q.Queries, application q.Application) error {
	now, err := tx.ApplicationByID(ctx, application.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return errGone
	}
	if err == nil && (now.MailTag != application.MailTag || !now.CreatedAt.Equal(application.CreatedAt.Time)) {
		return errGone
	}
	return err
}

type mailEvent struct {
	applicationID, emailID int64
	from, subject          string
	received               time.Time
	// "" for what the mail itself says
	eventType string
}

// addMailEvent adds the e-mail to the application's timeline (create_mail_event).
//
// One of us sent it: "Bewerbung gesendet" if the application has none yet (the application mail with the app in BCC),
// else "Mail gesendet". From someone else: "Antwort erhalten" if forwarded, else "Mail erhalten".
func addMailEvent(ctx context.Context, tx *q.Queries, event mailEvent, now time.Time) error {
	if event.eventType == "" {
		own, err := userAddresses(ctx, tx)
		if err != nil {
			return err
		}
		switch {
		case own[event.from]:
			events, err := tx.EventsOfApplication(ctx, event.applicationID)
			if err != nil {
				return err
			}
			event.eventType = "sent"
			for _, e := range events {
				if e.Type == "sent" {
					event.eventType = "mail_sent"
				}
			}
		case isForward(event.subject):
			event.eventType = "reply_received"
		default:
			event.eventType = "mail_received"
		}
	}
	return tx.InsertMailEvent(ctx, q.InsertMailEventParams{
		ApplicationID: event.applicationID, OccurredAt: stored.Time{Time: event.received}, Type: event.eventType,
		Note: event.subject, EmailID: sql.NullInt64{Int64: event.emailID, Valid: true},
		CreatedAt: stored.Time{Time: now},
	})
}

func rawName(subject string) string {
	return "mail-" + files.Slugify(subject, false, 40, "ohne-betreff") + ".eml"
}

// remove deletes files written for rows that weren't saved.
func (s *Service) remove(paths []string) {
	for _, path := range paths {
		if err := s.Files.Delete(path); err != nil {
			slog.Error("A file of a mail that wasn't saved is left", "error", Private(err))
		}
	}
}

// storeUnreadable keeps a mail we could not read as .eml in the inbox, so nothing is lost.
func (s *Service) storeUnreadable(ctx context.Context, raw []byte, parseError error, now time.Time) (Result, error) {
	reason := sql.NullString{String: text(parseError.Error()), Valid: true}
	messageID := mailparse.FallbackMessageID(raw)
	var duplicate bool
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		known, err := tx.CountEmailsByMessageID(ctx, messageID)
		if err != nil || known == 0 {
			return err
		}
		duplicate = true
		return setInbound(ctx, tx, now, reason)
	})
	if err != nil {
		return Result{}, err
	}
	if duplicate {
		return Result{Status: Duplicate}, nil
	}
	path, _, err := s.Files.InInbox("unbekannt", localtime.Day(now, s.Zone), "mail-unlesbar.eml", bytes.NewReader(raw))
	if err != nil {
		return Result{}, err
	}
	saved := false
	defer func() {
		if !saved {
			s.remove([]string{path})
		}
	}()
	result := Result{Status: Stored}
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		result.EmailID, err = tx.InsertEmail(ctx, q.InsertEmailParams{
			MessageID: messageID, Subject: unreadableSubject, ReceivedAt: stored.Time{Time: now},
			RawPath: sql.NullString{String: path, Valid: true}, ParseError: reason, CreatedAt: stored.Time{Time: now},
		})
		if err != nil {
			return err
		}
		return setInbound(ctx, tx, now, reason)
	})
	if err != nil {
		return Result{}, err
	}
	saved = true
	slog.Warn("Stored an unreadable e-mail in the inbox", "email_id", result.EmailID, "kind", kind(parseError))
	return result, nil
}

// kind is the class a reader's error starts with ("LookupError"); the rest can quote the mail.
func kind(err error) string {
	name, _, found := strings.Cut(err.Error(), ":")
	if !found || !strings.HasSuffix(name, "Error") || strings.ContainsAny(name, " @\"'") {
		return "other"
	}
	return name
}
