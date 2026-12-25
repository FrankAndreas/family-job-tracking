// resend_send: the same request as Python's urllib makes.

package reminders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/mail"
)

// ResendURL is Resend's API.
const ResendURL = "https://api.resend.com/emails"

const (
	// resendTimeout is how long one mail has in all.
	resendTimeout = 20 * time.Second
	// maxAnswer is how much of an answer is read.
	maxAnswer = 64 << 10
)

type resendMail struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
	HTML    string   `json:"html"`
}

func unreachable(err error) error {
	// The reason alone, as URLError.reason
	var asked *url.Error
	if errors.As(err, &asked) {
		err = asked.Err
	}
	return fmt.Errorf("Resend nicht erreichbar: %w", err)
}

// Resend sends one mail through Resend. No redirect is followed and no proxy is used. The error's text is what the
// settings page shows; the key is never in it.
func (s *Service) Resend(ctx context.Context, m Mail) error {
	body, err := json.Marshal(resendMail{m.From, m.To, m.Subject, m.Text, m.HTML})
	if err != nil {
		return err
	}
	address, timeout, transport := s.URL, s.Timeout, s.Transport
	if address == "" {
		address = ResendURL
	}
	if timeout == 0 {
		timeout = resendTimeout
	}
	if transport == nil {
		// No Proxy: none is taken from the environment. One connection a mail, so no request is ever sent twice
		transport = &http.Transport{DisableKeepAlives: true}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return unreachable(err)
	}
	key := s.Settings.ResendAPIKey
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	if m.Key != "" {
		request.Header.Set("Idempotency-Key", m.Key)
	}
	// Resend sits behind Cloudflare, which rejects requests without a User-Agent
	request.Header.Set("User-Agent", "family-job-tracking")
	request.Header.Set("Accept-Encoding", "identity")
	client := &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return unreachable(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail := mail.ReplaceInvalid(answer)
		if key != "" {
			detail = strings.ReplaceAll(detail, key, "***")
		}
		return fmt.Errorf("Resend %d: %s", response.StatusCode, firstCharacters(detail, 300))
	}
	// An answer that breaks off counts as not sent; the key keeps the next try from sending it twice
	if err != nil {
		return unreachable(err)
	}
	return nil
}
