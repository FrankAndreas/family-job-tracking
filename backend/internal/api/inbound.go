// inbox_api.py's route for the Cloudflare Email Worker: the raw e-mail, protected by a shared secret, not a login.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend/internal/config"
	"github.com/frankandreas/family-job-tracking/backend/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend/internal/reminders"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

// maxMailBytes is the largest mail taken.
const maxMailBytes = 25 * 1024 * 1024

type mailStored struct {
	Status        string `json:"status"`
	EmailID       int64  `json:"email_id"`
	ApplicationID *int64 `json:"application_id" nullable:"true"`
}

type mailDuplicate struct {
	Status string `json:"status"`
}

type mailSuggestions struct {
	Status        string  `json:"status"`
	SuggestionIDs []int64 `json:"suggestion_ids"`
}

type inboundOutput struct{ Body any }

// readMail reads the whole mail, or refuses it: 413 by its Content-Length, or once it is longer than max. It is read
// into one buffer of its size, so it is in memory once.
func readMail(r *http.Request, max int64) ([]byte, error) {
	tooLarge := apierr.New(http.StatusRequestEntityTooLarge, "Mail ist grösser als 25 MB")
	if r.ContentLength > max {
		return nil, tooLarge
	}
	var raw bytes.Buffer
	if r.ContentLength > 0 {
		// ReadFrom wants this much room before it sees the end
		raw.Grow(int(r.ContentLength) + bytes.MinRead)
	}
	if _, err := raw.ReadFrom(io.LimitReader(r.Body, max+1)); err != nil {
		// Half a mail is none: the worker hears that it wasn't taken
		return nil, apierr.New(http.StatusBadRequest, "There was an error parsing the body")
	}
	if int64(raw.Len()) > max {
		return nil, tooLarge
	}
	return raw.Bytes(), nil
}

func (s *server) receiveMail(ctx context.Context, in *struct{ uploadRequest }) (*inboundOutput, error) {
	secret := s.Settings.InboundSecret
	if secret == "" {
		return nil, apierr.New(http.StatusServiceUnavailable, "Eingehende Mails sind nicht konfiguriert")
	}
	r := in.request
	// The header's bytes as Latin-1, as Starlette reads them
	if subtle.ConstantTimeCompare([]byte(latin1(r.Header.Get("X-Inbound-Secret"))), []byte(secret)) != 1 {
		return nil, apierr.New(http.StatusUnauthorized, "Falsches Inbound-Secret")
	}
	defer giveMemoryBack()
	raw, err := readMail(r, s.MaxMailBytes)
	if err != nil {
		return nil, err
	}
	result, err := s.mail.Process(ctx, raw, latin1(r.Header.Get("X-Envelope-To")))
	if err != nil {
		return nil, err
	}
	if result.Known != nil {
		// The worker doesn't wait for it. A stop waits for one being sent (Reminders.Shutdown)
		go s.Reminders.Tell(context.WithoutCancel(ctx), knownMail(result.Known, s.Settings))
	}
	out := &inboundOutput{}
	switch result.Status {
	case "stored":
		out.Body = mailStored{Status: result.Status, EmailID: result.EmailID, ApplicationID: result.ApplicationID}
	case "suggestions":
		out.Body = mailSuggestions{Status: result.Status, SuggestionIDs: result.SuggestionIDs}
	default:
		out.Body = mailDuplicate{Status: result.Status}
	}
	return out, nil
}

// knownMail is the answer to a mail whose links are all known.
func knownMail(known *inbound.Known, settings config.Settings) reminders.Mail {
	mail := reminders.Mail{To: []string{known.To}}
	mail.Subject, mail.Text, mail.HTML = suggestions.KnownMail(known.Links, settings.AppURL, settings.Zone)
	sum := sha256.Sum256([]byte(known.MessageID))
	mail.Key = "known-links/" + hex.EncodeToString(sum[:])
	return mail
}

func (s *server) inboundRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "receive_mail", Method: http.MethodPost, Path: "/api/inbound", Tags: []string{"inbox"},
	}, s.receiveMail)
}
