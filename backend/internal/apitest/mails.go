// tests/mails.py: invented mails as the Cloudflare worker delivers them.

package apitest

import (
	"bytes"
	"encoding/base64"
	"mime"
	"strings"

	"github.com/frankandreas/family-job-tracking/backend/internal/api"
)

// InboundSecret is the shared secret of the worker in the tests.
const InboundSecret = "s3cret"

// WithInbound configures incoming mails.
func WithInbound(deps *api.Deps) { deps.Settings.InboundSecret = InboundSecret }

// BrokenMail has a line break in its sender's name, which can't be read.
const BrokenMail = "From: =?utf-8?q?Frau=0AMeier?= <hr@migros.ch>\r\nSubject: kaputt\r\nMessage-ID: <broken@migros.ch>\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\nSGFsbG8=\r\n"

// Proved is what Cloudflare writes above a mail whose sender isn't forged.
const Proved = "mx.cloudflare.net; dkim=pass; dmarc=pass; spf=pass"

// Mail is what build_mail takes. A field left empty has Python's default; a Date or MessageID of "-" is none.
type Mail struct {
	Subject, Sender, To, Cc, Body, HTML, MessageID, Date string
	// Auth is Cloudflare's Authentication-Results, the first header; "" for none
	Auth string
	// NoBody sends HTML (which may be empty) as the only part
	NoBody      bool
	Attachments []File
}

func base64Lines(content []byte) string {
	text := base64.StdEncoding.EncodeToString(content)
	var out strings.Builder
	for ; len(text) > 76; text = text[76:] {
		out.WriteString(text[:76] + "\n")
	}
	if text != "" {
		out.WriteString(text + "\n")
	}
	return out.String()
}

func textPart(subtype, text string) string {
	return "Content-Type: text/" + subtype + "; charset=\"utf-8\"\nContent-Transfer-Encoding: base64\n\n" +
		base64Lines([]byte(text+"\n"))
}

func multipartOf(subtype, boundary string, parts ...string) string {
	out := "Content-Type: multipart/" + subtype + "; boundary=\"" + boundary + "\"\n\n"
	for _, part := range parts {
		out += "--" + boundary + "\n" + part + "\n"
	}
	return out + "--" + boundary + "--\n"
}

// BuildMail is build_mail: a raw mail.
func BuildMail(m Mail) []byte {
	fill := func(value *string, fallback string) {
		switch *value {
		case "":
			*value = fallback
		case "-":
			*value = ""
		}
	}
	fill(&m.Subject, "Ihre Bewerbung")
	fill(&m.Sender, "Personal <hr@migros.ch>")
	fill(&m.To, "bewerbungen+abcd@example.ch")
	fill(&m.Body, "Guten Tag")
	fill(&m.MessageID, "<m1@migros.ch>")
	fill(&m.Date, "Thu, 15 Oct 2026 09:30:00 +0200")
	var out bytes.Buffer
	header := func(name, value string) {
		if value != "" {
			out.WriteString(name + ": " + value + "\n")
		}
	}
	header("Authentication-Results", m.Auth)
	header("From", m.Sender)
	header("To", m.To)
	header("Cc", m.Cc)
	header("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	header("Message-ID", m.MessageID)
	header("Date", m.Date)
	header("MIME-Version", "1.0")
	var content string
	switch {
	case m.NoBody:
		content = textPart("html", m.HTML)
	case m.HTML != "":
		content = multipartOf("alternative", "=_alternative", textPart("plain", m.Body), textPart("html", m.HTML))
	default:
		content = textPart("plain", m.Body)
	}
	if len(m.Attachments) > 0 {
		parts := []string{content}
		for _, file := range m.Attachments {
			parts = append(parts, "Content-Type: "+file.ContentType+"\nContent-Transfer-Encoding: base64\n"+
				"Content-Disposition: "+mime.FormatMediaType("attachment", map[string]string{"filename": file.Name})+
				"\n\n"+base64Lines(file.Content))
		}
		content = multipartOf("mixed", "=_mixed", parts...)
	}
	out.WriteString(content)
	return out.Bytes()
}

// PostMail is post_mail: the worker's request, with envelopeTo ("" for none) and the secret.
func (w *World) PostMail(raw []byte, envelopeTo string, more ...Headers) *Response {
	w.T.Helper()
	headers := Headers{"X-Inbound-Secret": InboundSecret, "Content-Type": "message/rfc822"}
	if envelopeTo != "" {
		headers["X-Envelope-To"] = envelopeTo
	}
	return w.Client(headers).Do("POST", "/api/inbound", Raw(raw), more...)
}
