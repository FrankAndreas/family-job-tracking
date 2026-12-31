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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend/internal/config"
	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
)

// CheckInterval is how long after a check the next one is.
const CheckInterval = 15 * time.Minute

// storeWithin is how long a cancelled send has to store its result, before the database is closed.
const storeWithin = time.Second

// betweenMails is the pause between two mails, for Resend's limit of requests a second.
const betweenMails = 600 * time.Millisecond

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
	// Pause is how long to wait between two mails (0: 600 ms).
	Pause time.Duration

	once sync.Once
	// sending holds a token while a reminder is read, sent and stored
	sending chan struct{}
	// unsaved is what a daily run did but couldn't store; whoever holds sending may use it
	unsaved *outcome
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

// letter is one person's reminder.
type letter struct {
	user int64
	name string
	mail Mail
}

// outcome is what a daily run did.
type outcome struct {
	at   time.Time
	sent []int64 // the users whose mail went out
	// One of the two, or none when the app was stopped in between
	failed *q.SetReminderFailedParams
	done   *q.SetReminderSentParams
}

// letters are today's mails to those who haven't got theirs yet, and when the last of the others got theirs.
func (s *Service) letters(ctx context.Context, tx *q.Queries, now time.Time, day string) (out []letter, sent stored.NullTime, wanted bool, err error) {
	people, err := tx.ReminderRecipients(ctx)
	if err != nil {
		return nil, sent, false, err
	}
	for _, person := range people {
		last := person.LastReminderSentAt
		if last.Valid && localtime.Day(last.V.Time, s.Settings.Zone).Format("2006-01-02") == day {
			if !sent.Valid || last.V.After(sent.V.Time) {
				sent = last
			}
			continue
		}
		digest, err := BuildDigest(ctx, tx, now, s.Settings.Zone, last)
		if err != nil {
			return nil, sent, false, err
		}
		if digest.Empty() {
			continue
		}
		mail := Mail{To: []string{person.Email.String}}
		mail.Subject, mail.Text, mail.HTML = Render(digest, s.Settings.AppURL)
		// A mail that went out without this app learning of it, as at a stop, is tried again: the key keeps it from
		// going twice
		mail.Key = dailyKey(day, mail)
		out = append(out, letter{person.ID, person.Name, mail})
	}
	return out, sent, len(people) > 0, nil
}

// RunOnce sends today's digest if it is time, to each person their own mail, and only to those who haven't got it yet
// (run_once): "not_configured", "not_due", "empty", "no_recipients", "sent" or "error" (for one of them at least). An
// error is the database's, or that the app is stopping.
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
	if err := s.save(ctx); err != nil {
		return "", err
	}
	// The time after the lock: whether it is due is decided now
	now, zone := s.now(), s.Settings.Zone
	today := sql.NullString{String: localtime.Day(now, zone).Format("2006-01-02"), Valid: true}
	var result string
	var letters []letter
	err = s.inTx(ctx, func(tx *q.Queries) error {
		row, err := db.Settings(ctx, tx)
		if err != nil {
			return err
		}
		if due, err := IsDue(row, now, zone); err != nil || !due {
			result = "not_due"
			return err
		}
		var sent stored.NullTime
		var wanted bool
		letters, sent, wanted, err = s.letters(ctx, tx, now, today.String)
		if err != nil || len(letters) > 0 {
			return err
		}
		result = "empty"
		if !wanted {
			result = "no_recipients"
		}
		if sent.Valid {
			// The rest of today's, whose mail failed, has nothing to get any more
			return tx.SetReminderSent(ctx, q.SetReminderSentParams{LastReminderDate: today,
				LastReminderAttemptAt: row.LastReminderAttemptAt, LastReminderSentAt: sent})
		}
		return tx.SetReminderDate(ctx, today)
	})
	if err != nil || result != "" {
		return result, err
	}
	return s.deliver(ctx, letters, now, today)
}

// deliver sends the letters one after the other and stores what became of them. One that fails keeps no other back.
func (s *Service) deliver(ctx context.Context, letters []letter, now time.Time, today sql.NullString) (string, error) {
	out := &outcome{at: now}
	var failures []string
	stopped := false
	for i, l := range letters {
		if i > 0 {
			s.pause()
			if stopped = s.stopping.Load(); stopped {
				break
			}
		}
		if err := s.send(ctx, l.mail); err != nil {
			// Resend's reason may repeat an address
			slog.Error("Sending the reminder failed", "user", l.user, "error", address.ReplaceAllString(err.Error(), "***"))
			failures = append(failures, "An "+l.name+": "+err.Error())
			continue
		}
		out.sent = append(out.sent, l.user)
	}
	switch {
	case len(failures) > 0:
		params := failed(now, errors.New(strings.Join(failures, "; ")))
		out.failed = &params
	case !stopped:
		out.done = &q.SetReminderSentParams{
			LastReminderDate: today, LastReminderAttemptAt: nullTime(now), LastReminderSentAt: nullTime(now),
		}
	}
	s.unsaved = out
	err := s.save(ctx)
	switch {
	case len(failures) > 0:
		return "error", err
	case stopped:
		return "", errors.Join(errStopping, err)
	}
	return "sent", err
}

// pause waits between two mails: Resend takes only a few a second.
func (s *Service) pause() {
	pause := s.Pause
	if pause == 0 {
		pause = betweenMails
	}
	select {
	case <-time.After(pause):
	case <-s.aborted.Done():
	}
}

// save stores what the last daily run did. Until that works no other reminder goes out: it could be the same again.
func (s *Service) save(ctx context.Context) error {
	out := s.unsaved
	if out == nil {
		return nil
	}
	err := s.inTx(ctx, func(tx *q.Queries) error {
		for _, user := range out.sent {
			err := tx.SetUserReminderSent(ctx, q.SetUserReminderSentParams{LastReminderSentAt: nullTime(out.at), ID: user})
			if err != nil {
				return err
			}
		}
		if out.failed != nil {
			return tx.SetReminderFailed(ctx, *out.failed)
		}
		if out.done != nil {
			return tx.SetReminderSent(ctx, *out.done)
		}
		return nil
	})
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
		digest, err := BuildDigest(ctx, tx, now, s.Settings.Zone, stored.NullTime{})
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

// Tell sends a mail that is no reminder, such as an answer: nothing about it is stored, and a failure is only logged. It
// is sent once a day for each key. Nothing is sent when Resend isn't set up.
func (s *Service) Tell(ctx context.Context, mail Mail) {
	if !s.Settings.RemindersConfigured() {
		return
	}
	unlock, err := s.lock()
	if err == nil {
		defer unlock()
		err = s.send(ctx, mail)
	}
	if err != nil {
		slog.Error("Sending an answer failed", "error", address.ReplaceAllString(err.Error(), "***"))
	}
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
