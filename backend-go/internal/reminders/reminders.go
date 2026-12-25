// Package reminders is reminders.py: the daily mail about what there is to follow up, sent through Resend.
//
// The database is never held while Resend is asked: what the mail needs is read, then it is sent, then the result is
// stored in a short transaction that writes only the reminder's own columns.
package reminders

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
)

// CheckInterval is how long after a check the next one is.
const CheckInterval = 15 * time.Minute

// storeWithin is how long a cancelled send has to store its result, before the database is closed.
const storeWithin = time.Second

// Mail is one mail to send. Resend sends mails with the same Key only once within a day ("": each).
type Mail struct {
	From                string
	To                  []string
	Subject, Text, HTML string
	Key                 string
}

// Send sends a mail.
type Send func(ctx context.Context, mail Mail) error

// Service sends the reminders: one at a time, the daily one and the test.
type Service struct {
	DB       *sql.DB
	Settings config.Settings
	// Now is the clock (nil: the real one).
	Now func() time.Time
	// Send takes Resend's place (nil: Resend). For the tests, as URL, Transport and Timeout are: where Resend is
	// asked (""), through what (nil), and for how long in all (0: 20 s).
	Send      Send
	URL       string
	Transport http.RoundTripper
	Timeout   time.Duration

	once sync.Once
	// sending holds a token while a reminder is read, sent and stored
	sending chan struct{}
	// unsaved is the result of a daily reminder that was sent but couldn't be stored; whoever holds sending may use it
	unsaved *q.SetReminderSentParams
	// aborted ends what is being sent: the stop's time is over
	aborted  context.Context
	abort    context.CancelFunc
	stopping atomic.Bool
}

// Refused is why a test reminder isn't tried at all (Python's ValueError).
type Refused struct{ Text string }

func (r *Refused) Error() string { return r.Text }

// SendError is a test reminder that couldn't be sent, with Resend's reason.
type SendError struct{ Text string }

func (e *SendError) Error() string { return e.Text }

// address is what reads like an e-mail address.
var address = regexp.MustCompile(`[^\s<>"',;:()\[\]]+@[^\s<>"',;:()\[\]]+`)

var errStopping = errors.New("reminders: the app is stopping")

func (s *Service) init() {
	s.once.Do(func() {
		s.sending = make(chan struct{}, 1)
		s.aborted, s.abort = context.WithCancel(context.Background())
	})
}

func (s *Service) lock() (unlock func(), err error) {
	s.init()
	if s.stopping.Load() {
		return nil, errStopping
	}
	s.sending <- struct{}{}
	unlock = func() { <-s.sending }
	if s.stopping.Load() {
		unlock()
		return nil, errStopping
	}
	return unlock, nil
}

// Shutdown lets no new mail be sent and waits for one on its way, whose result is then stored. When ctx ends first, the
// send is cancelled, and counts as failed.
func (s *Service) Shutdown(ctx context.Context) {
	s.init()
	s.stopping.Store(true)
	// Looked at first: with ctx over and nothing being sent, both cases below would be ready
	select {
	case s.sending <- struct{}{}:
		<-s.sending
		return
	default:
	}
	select {
	case s.sending <- struct{}{}:
		<-s.sending
		return
	case <-ctx.Done():
	}
	slog.Warn("A reminder was still being sent at the stop and is cancelled")
	s.abort()
	select {
	case s.sending <- struct{}{}:
		<-s.sending
	case <-time.After(storeWithin):
		slog.Warn("The reminder's result couldn't be stored before the stop")
	}
}

// now is the moment as stored: UTC, to the microsecond.
func (s *Service) now() time.Time {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return now().UTC().Truncate(time.Microsecond)
}

func (s *Service) send(ctx context.Context, mail Mail) error {
	mail.From = s.Settings.MailFrom
	timeout := s.Timeout
	if timeout == 0 {
		timeout = resendTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer context.AfterFunc(s.aborted, cancel)()
	send := s.Send
	if send == nil {
		send = s.Resend
	}
	return send(ctx, mail)
}

func (s *Service) inTx(ctx context.Context, fn func(*q.Queries) error) error {
	return db.InTx(ctx, s.DB, fn)
}

func nullTime(t time.Time) stored.NullTime {
	return stored.NullTime{V: stored.Time{Time: t}, Valid: true}
}

// firstCharacters is Python's text[:n].
func firstCharacters(text string, n int) string {
	for at := range text {
		if n == 0 {
			return text[:at]
		}
		n--
	}
	return text
}

func failed(now time.Time, sendErr error) q.SetReminderFailedParams {
	return q.SetReminderFailedParams{LastReminderAttemptAt: nullTime(now),
		LastReminderError: sql.NullString{String: firstCharacters(sendErr.Error(), 500), Valid: true}}
}

// RunOnce sends today's digest if it is time and it has not been sent yet (run_once): "not_configured", "not_due",
// "empty", "no_recipients", "sent" or "error". An error is the database's.
func (s *Service) RunOnce(ctx context.Context) (string, error) {
	if !s.Settings.RemindersConfigured() {
		return "not_configured", nil
	}
	unlock, err := s.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	// Only a stop ends what is begun here (Shutdown)
	ctx = context.WithoutCancel(ctx)
	if err := s.saveSent(ctx); err != nil {
		return "", err
	}
	// The time after the lock: whether it is due is decided now
	now, zone := s.now(), s.Settings.Zone
	today := sql.NullString{String: localtime.Day(now, zone).Format("2006-01-02"), Valid: true}
	var result string
	var mail Mail
	err = s.inTx(ctx, func(tx *q.Queries) error {
		row, err := db.Settings(ctx, tx)
		if err != nil {
			return err
		}
		if due, err := IsDue(row, now, zone); err != nil || !due {
			result = "not_due"
			return err
		}
		digest, err := BuildDigest(ctx, tx, now, zone)
		if err != nil {
			return err
		}
		if mail.To, err = Recipients(ctx, tx); err != nil {
			return err
		}
		if digest.Empty() || len(mail.To) == 0 {
			result = "no_recipients"
			if digest.Empty() {
				result = "empty"
			}
			return tx.SetReminderDate(ctx, today)
		}
		mail.Subject, mail.Text, mail.HTML = Render(digest, s.Settings.AppURL)
		return nil
	})
	if err != nil || result != "" {
		return result, err
	}
	// A mail that went out without this app learning of it, as at a stop, is tried again: the key keeps it from going twice
	mail.Key = dailyKey(today.String, mail)
	sendErr := s.send(ctx, mail)
	if sendErr != nil {
		// Resend's reason may repeat an address
		slog.Error("Sending the reminder failed", "error", address.ReplaceAllString(sendErr.Error(), "***"))
		return "error", s.inTx(ctx, func(tx *q.Queries) error { return tx.SetReminderFailed(ctx, failed(now, sendErr)) })
	}
	s.unsaved = &q.SetReminderSentParams{
		LastReminderDate: today, LastReminderAttemptAt: nullTime(now), LastReminderSentAt: nullTime(now),
	}
	return "sent", s.saveSent(ctx)
}

// saveSent stores that a reminder was sent. Until that works no other one goes out: it would be the same again.
func (s *Service) saveSent(ctx context.Context) error {
	if s.unsaved == nil {
		return nil
	}
	err := s.inTx(ctx, func(tx *q.Queries) error { return tx.SetReminderSent(ctx, *s.unsaved) })
	if err == nil {
		s.unsaved = nil
	}
	return err
}

// dailyKey names the reminder of a day by what it says and to whom.
func dailyKey(day string, mail Mail) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", []any{mail.To, mail.Subject, mail.Text, mail.HTML}))
	return "daily-reminder/" + day + "/" + hex.EncodeToString(sum[:])
}

// SendTest sends the current digest to one person right away (send_test). The error is *Refused, *SendError or the
// database's. A caller that goes away cancels nothing. A test doesn't count as the last reminder: what is new since that
// one stays new.
func (s *Service) SendTest(ctx context.Context, user *auth.User) error {
	if !s.Settings.RemindersConfigured() {
		return &Refused{"Erinnerungen sind nicht konfiguriert (RESEND_API_KEY und MAIL_FROM fehlen)"}
	}
	if user.Email == nil || *user.Email == "" {
		return &Refused{"Bitte zuerst eine E-Mail-Adresse speichern"}
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	ctx = context.WithoutCancel(ctx)
	now := s.now()
	mail := Mail{To: []string{*user.Email}}
	err = s.inTx(ctx, func(tx *q.Queries) error {
		digest, err := BuildDigest(ctx, tx, now, s.Settings.Zone)
		if err != nil {
			return err
		}
		mail.Subject, mail.Text, mail.HTML = Render(digest, s.Settings.AppURL)
		mail.Subject = "[Test] " + mail.Subject
		return nil
	})
	if err != nil {
		return err
	}
	if sendErr := s.send(ctx, mail); sendErr != nil {
		err := s.inTx(ctx, func(tx *q.Queries) error { return tx.SetReminderFailed(ctx, failed(now, sendErr)) })
		if err != nil {
			return err
		}
		return &SendError{sendErr.Error()}
	}
	return s.inTx(ctx, func(tx *q.Queries) error { return tx.SetTestReminderSent(ctx, nullTime(now)) })
}

// UntilNext is how long to wait after a check: 15 minutes, less if the reminder's time comes before that. A time shortly
// before midnight would be missed otherwise.
func (s *Service) UntilNext(ctx context.Context) (time.Duration, error) {
	if !s.Settings.RemindersConfigured() {
		return CheckInterval, nil
	}
	now, next := s.now(), time.Time{}
	err := s.inTx(ctx, func(tx *q.Queries) error {
		row, err := db.Settings(ctx, tx)
		if err == nil {
			next, err = NextRun(row, now, s.Settings.Zone)
		}
		return err
	})
	// Not after now: today's is still pending, as after a failed try
	if err != nil || !next.After(now) {
		return CheckInterval, err
	}
	return min(next.Sub(now)+time.Second, CheckInterval), nil
}

// Loop checks at the start, every 15 minutes and at the reminder's time whether the daily digest is due, until ctx ends. A check that is
// running then ends first (Shutdown bounds it).
func (s *Service) Loop(ctx context.Context) {
	loop(ctx, func(ctx context.Context) error {
		result, err := s.RunOnce(ctx)
		if result == "sent" && err == nil {
			slog.Info("Sent the daily reminder")
		}
		if errors.Is(err, errStopping) {
			return nil
		}
		return err
	}, s.UntilNext)
}

func loop(ctx context.Context, check func(context.Context) error, untilNext func(context.Context) (time.Duration, error)) {
	for ctx.Err() == nil {
		wait := CheckInterval
		func() {
			defer func() {
				if p := recover(); p != nil {
					slog.Error("Reminder check failed", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				}
			}()
			if err := check(ctx); err != nil {
				slog.Error("Reminder check failed", "error", err)
			}
			if next, err := untilNext(ctx); err == nil {
				wait = next
			} else if ctx.Err() == nil {
				slog.Error("The next reminder's time can't be read", "error", err)
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}
