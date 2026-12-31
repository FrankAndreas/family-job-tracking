// Package mailparse is mailparse.py: what this app takes from a mail. The reading itself is package mail's.
package mailparse

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/mail"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
)

// Error is why a mail could not be read; the family is shown its text.
type Error = mail.Error

// Attachment is a file a mail carries.
type Attachment struct {
	Filename, ContentType string
	Content               []byte
}

// Mail is what is read of one.
type Mail struct {
	MessageID, From string
	// Recipients are the envelope's, then To, Cc, Delivered-To and X-Original-To
	To, Recipients []string
	Subject, Body  string
	// Date is in UTC; nil if missing or unreadable
	Date        *time.Time
	Attachments []Attachment
	// HTMLLinks are the hrefs of the HTML part, for suggestion mails, and SignatureLinks those inside a signature
	HTMLLinks, SignatureLinks []string
	// SenderProved: Cloudflare confirmed that the mail comes from From's domain; anyone can write a From address
	SenderProved bool
}

// FallbackMessageID is a stable id for mails without Message-ID, so a second delivery is still recognised.
func FallbackMessageID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "<" + hex.EncodeToString(sum[:]) + "@family-job-tracking.local>"
}

// SenderDomain is what follows the last "@", in lower case; "" without one.
func SenderDomain(address string) string {
	i := strings.LastIndex(address, "@")
	if i < 0 {
		return ""
	}
	return pytext.Lower(address[i+1:])
}

// pySpace is Python's \s of a str.
const pySpace = `\t-\r\x1c- \x85\xa0\p{Z}`

var tagged = regexp.MustCompile(`(?i)^[^@+` + pySpace + `]+\+([a-z0-9]+)@`)

// FindTag is the first +tag of a recipient address that belongs to an application.
func FindTag(recipients []string, known func(string) bool) (string, bool) {
	for _, address := range recipients {
		match := tagged.FindStringSubmatch(pytext.Lower(pytext.Strip(address)))
		if match != nil && known(match[1]) {
			return match[1], true
		}
	}
	return "", false
}

func addresses(values []string) []string {
	var out []string
	for _, address := range mail.Addresses(values) {
		out = append(out, pytext.Lower(address))
	}
	return out
}

// Parse reads a raw mail; envelopeTo is the address it was delivered to, "" for none. The error is an *Error.
//
// zone is the family's. Python would count a date without a zone in it, but it takes such a date as UTC before that
// (mailparse._date), so it changes nothing.
func Parse(raw []byte, envelopeTo string, zone *time.Location) (parsed *Mail, err error) {
	if len(bytes.Trim(raw, " \t\n\v\f\r")) == 0 {
		return nil, &Error{Text: "Leere Nachricht"}
	}
	defer func() {
		if err != nil {
			parsed = nil
		}
	}()
	defer mail.Catch(&err)
	msg := mail.Parse(raw)
	out := &Mail{To: addresses(append(msg.AddressTexts("To"), msg.AddressTexts("Cc")...))}
	if envelopeTo != "" {
		out.Recipients = []string{pytext.Lower(pytext.Strip(envelopeTo))}
	}
	out.Recipients = append(out.Recipients, out.To...)
	out.Recipients = append(out.Recipients, addresses(append(msg.Texts("Delivered-To"), msg.Texts("X-Original-To")...))...)
	if out.MessageID = pytext.Strip(msg.MessageID()); out.MessageID == "" {
		out.MessageID = FallbackMessageID(raw)
	}
	if from, ok := msg.AddressText("From"); ok {
		out.From = pytext.Lower(mail.ParseAddr(from))
	}
	out.SenderProved = senderProved(msg.Raw("Authentication-Results"), out.From)
	subject, _ := msg.Text("Subject")
	out.Subject = strings.Join(strings.FieldsFunc(subject, pytext.IsSpace), " ")
	out.Body = body(msg)
	if value := msg.Date(); value != "" {
		if date, ok := mail.Date(value); ok {
			out.Date = &date
		}
	}
	out.Attachments = attachments(msg, raw)
	out.HTMLLinks, out.SignatureLinks = links(msg)
	return out, nil
}

func body(msg *mail.Part) string {
	if part := msg.Body("plain"); part != nil {
		return pytext.Strip(part.Content())
	}
	if part := msg.Body("html"); part != nil {
		return htmlToText(part.Content())
	}
	return ""
}

func attachments(msg *mail.Part, raw []byte) []Attachment {
	var out []Attachment
	for i, part := range msg.Attachments() {
		contentType := part.ContentType()
		var content []byte
		var defaultName string
		if contentType == "message/rfc822" {
			// A mail forwarded "as attachment": keep it as an .eml file. Python writes it anew; here it stays as it came
			content = part.Original(raw)
			defaultName = "weitergeleitet.eml"
		} else {
			content = part.Payload()
			defaultName = "anhang-" + strconv.Itoa(i+1) + extensions[contentType]
		}
		name := part.Filename()
		if name == "" {
			name = defaultName
		}
		out = append(out, Attachment{name, contentType, content})
	}
	return out
}

// links are only needed for suggestion mails, so an HTML part that can't be decoded never makes the mail unreadable.
func links(msg *mail.Part) (out, signature []string) {
	var err error
	defer func() {
		var failed *Error
		if errors.As(err, &failed) && failed.Limit {
			panic(failed)
		}
	}()
	defer mail.Catch(&err)
	if part := msg.Body("html"); part != nil {
		out, signature = linksOf(part.Content())
	}
	return out, signature
}
