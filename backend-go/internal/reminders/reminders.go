// Package reminders is reminders.py: the daily mail about what there is to follow up, sent through Resend.
//
// The database is never held while Resend is asked: what the mail needs is read, then it is sent, then the result is
// stored in a short transaction that writes only the reminder's own columns.
package reminders

import (
	"context"
	"database/sql"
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

// Send sends a mail.
type Send func(ctx context.Context, from string, to []string, subject, text, html string) error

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

func (s *Service) send(ctx context.Context, to []string, subject, text, html string) error {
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
	return send(ctx, s.Settings.MailFrom, to, subject, text, html)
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
	// The time after the lock: whether it is due is decided now
	now, zone := s.now(), s.Settings.Zone
	today := sql.NullString{String: localtime.Day(now, zone).Format("2006-01-02"), Valid: true}
	var result, subject, text, html string
	var to []string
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
		if to, err = Recipients(ctx, tx); err != nil {
			return err
		}
		if digest.Empty() || len(to) == 0 {
			result = "no_recipients"
			if digest.Empty() {
				result = "empty"
			}
			return tx.SetReminderDate(ctx, today)
		}
		subject, text, html = Render(digest, s.Settings.AppURL)
		return nil
	})
	if err != nil || result != "" {
		return result, err
	}
	sendErr := s.send(ctx, to, subject, text, html)
	if sendErr != nil {
		// Resend's reason may repeat an address
		slog.Error("Sending the reminder failed", "error", address.ReplaceAllString(sendErr.Error(), "***"))
		return "error", s.inTx(ctx, func(tx *q.Queries) error { return tx.SetReminderFailed(ctx, failed(now, sendErr)) })
	}
	return "sent", s.inTx(ctx, func(tx *q.Queries) error {
		return tx.SetReminderSent(ctx, q.SetReminderSentParams{
			LastReminderDate: today, LastReminderAttemptAt: nullTime(now), LastReminderSentAt: nullTime(now),
		})
	})
}

// SendTest sends the current digest to one person right away (send_test). The error is *Refused, *SendError or the
// database's. A caller that goes away cancels nothing. Python's fault 1: a test counts as the last reminder.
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
	var subject, text, html string
	err = s.inTx(ctx, func(tx *q.Queries) error {
		digest, err := BuildDigest(ctx, tx, now, s.Settings.Zone)
		if err != nil {
			return err
		}
		subject, text, html = Render(digest, s.Settings.AppURL)
		return nil
	})
	if err != nil {
		return err
	}
	if sendErr := s.send(ctx, []string{*user.Email}, "[Test] "+subject, text, html); sendErr != nil {
		err := s.inTx(ctx, func(tx *q.Queries) error { return tx.SetReminderFailed(ctx, failed(now, sendErr)) })
		if err != nil {
			return err
		}
		return &SendError{sendErr.Error()}
	}
	return s.inTx(ctx, func(tx *q.Queries) error {
		return tx.SetTestReminderSent(ctx, q.SetTestReminderSentParams{
			LastReminderAttemptAt: nullTime(now), LastReminderSentAt: nullTime(now),
		})
	})
}

// Loop checks at the start and every 15 minutes whether the daily digest is due, until ctx ends. A check that is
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
	})
}

func loop(ctx context.Context, check func(context.Context) error) {
	for ctx.Err() == nil {
		func() {
			defer func() {
				if p := recover(); p != nil {
					slog.Error("Reminder check failed", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				}
			}()
			if err := check(ctx); err != nil {
				slog.Error("Reminder check failed", "error", err)
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(CheckInterval):
		}
	}
}
