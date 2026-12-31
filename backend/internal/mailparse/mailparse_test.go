package mailparse

// test_mailparse.py, the table of invented mails, and what a mail made to be expensive does.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// built is tests/mails.py's build_mail.
type built struct {
	subject, sender, to, cc, body, html, messageID, date string
	noBody, noDate, noID                                 bool
	attachments                                          []Attachment
}

func (b built) raw() []byte {
	or := func(value, other string) string {
		if value == "" {
			return other
		}
		return value
	}
	var out bytes.Buffer
	out.WriteString("From: " + or(b.sender, "Personal <hr@migros.ch>") + "\n")
	out.WriteString("To: " + or(b.to, "bewerbungen+abcd@example.ch") + "\n")
	if b.cc != "" {
		out.WriteString("Cc: " + b.cc + "\n")
	}
	out.WriteString("Subject: " + or(b.subject, "Ihre Bewerbung") + "\n")
	if !b.noID {
		out.WriteString("Message-ID: " + or(b.messageID, "<m1@migros.ch>") + "\n")
	}
	if !b.noDate {
		out.WriteString("Date: " + or(b.date, "Thu, 15 Oct 2026 09:30:00 +0200") + "\n")
	}
	out.WriteString("MIME-Version: 1.0\n")
	text := func(subtype, content string) string {
		return "Content-Type: text/" + subtype + "; charset=\"utf-8\"\nContent-Transfer-Encoding: 8bit\n\n" + content + "\n"
	}
	body := text("plain", or(b.body, "Guten Tag"))
	switch {
	case b.noBody:
		body = text("html", b.html)
	case b.html != "":
		body = "Content-Type: multipart/alternative; boundary=\"alt\"\n\n--alt\n" + body + "\n--alt\n" + text("html", b.html) + "\n--alt--\n"
	}
	if len(b.attachments) == 0 {
		out.WriteString(body)
		return out.Bytes()
	}
	out.WriteString("Content-Type: multipart/mixed; boundary=\"mix\"\n\n--mix\n" + body + "\n")
	for _, a := range b.attachments {
		out.WriteString("--mix\nContent-Type: " + a.ContentType + "\nContent-Transfer-Encoding: base64\n")
		out.WriteString("Content-Disposition: attachment; filename*=utf-8''" + percent(a.Filename) + "\n\n")
		out.WriteString(base64.StdEncoding.EncodeToString(a.Content) + "\n")
	}
	out.WriteString("--mix--\n")
	return out.Bytes()
}

func percent(s string) string {
	var out strings.Builder
	for _, c := range []byte(s) {
		out.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return out.String()
}

var zurich = func() *time.Location {
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		panic(err)
	}
	return zone
}()

func parse(t *testing.T, raw []byte, envelopeTo string) *Mail {
	t.Helper()
	mail, err := Parse(raw, envelopeTo, zurich)
	if err != nil {
		t.Fatal(err)
	}
	return mail
}

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", what, got, want)
	}
}

func TestParsesPlainMail(t *testing.T) {
	mail := parse(t, built{cc: "Papa <Papa@Example.ch>"}.raw(), "")
	equal(t, "message id", mail.MessageID, "<m1@migros.ch>")
	equal(t, "from", mail.From, "hr@migros.ch")
	equal(t, "to", mail.To, []string{"bewerbungen+abcd@example.ch", "papa@example.ch"})
	equal(t, "subject", mail.Subject, "Ihre Bewerbung")
	equal(t, "body", mail.Body, "Guten Tag")
	if mail.Date == nil || !mail.Date.Equal(time.Date(2026, 10, 15, 7, 30, 0, 0, time.UTC)) {
		t.Errorf("date = %v", mail.Date)
	}
	equal(t, "attachments", len(mail.Attachments), 0)
}

func TestDecodesUmlautsInSubjectAndFilename(t *testing.T) {
	raw := built{subject: "=?utf-8?q?Einladung_zum_Gespr=C3=A4ch?=",
		attachments: []Attachment{{"Lebenslauf Müller.pdf", "application/pdf", []byte("%PDF")}}}.raw()
	mail := parse(t, raw, "")
	equal(t, "subject", mail.Subject, "Einladung zum Gespräch")
	equal(t, "attachments", mail.Attachments, []Attachment{{"Lebenslauf Müller.pdf", "application/pdf", []byte("%PDF")}})
}

func TestHTMLOnlyMailBecomesText(t *testing.T) {
	html := "<html><style>p{}</style><body><p>Guten&nbsp;Tag</p><p>Wir laden Sie <b>ein</b>.</p></body></html>"
	body := parse(t, built{noBody: true, html: html}.raw(), "").Body
	if !strings.Contains(body, "Guten") || !strings.Contains(body, "Wir laden Sie ein.") ||
		strings.Contains(body, "<") || strings.Contains(body, "p{}") {
		t.Errorf("body = %q", body)
	}
}

func TestMissingOrInvalidDateIsNone(t *testing.T) {
	if date := parse(t, built{noDate: true}.raw(), "").Date; date != nil {
		t.Errorf("date = %v", date)
	}
	raw := bytes.Replace(built{noDate: true}.raw(), []byte("Subject:"), []byte("Date: gestern\nSubject:"), 1)
	if date := parse(t, raw, "").Date; date != nil {
		t.Errorf("date = %v", date)
	}
}

func TestMissingMessageIDUsesHash(t *testing.T) {
	raw := built{noID: true}.raw()
	equal(t, "message id", parse(t, raw, "").MessageID, FallbackMessageID(raw))
	sum := sha256.Sum256([]byte("abc"))
	equal(t, "fallback", FallbackMessageID([]byte("abc")), "<"+hex.EncodeToString(sum[:])+"@family-job-tracking.local>")
}

func TestEnvelopeRecipientComesFirst(t *testing.T) {
	mail := parse(t, built{to: "hr@migros.ch"}.raw(), "Bewerbungen+ABCD@example.ch")
	equal(t, "first recipient", mail.Recipients[0], "bewerbungen+abcd@example.ch")
}

func TestFindTag(t *testing.T) {
	known := func(tag string) bool { return tag == "abcd" }
	for _, c := range []struct {
		recipients []string
		tag        string
		found      bool
	}{
		{[]string{"hr@migros.ch", "bewerbungen+abcd@example.ch"}, "abcd", true},
		{[]string{"Bewerbungen+ABCD@example.ch"}, "abcd", true},
		{[]string{"bewerbungen+zzzz@example.ch"}, "", false},
		{[]string{"bewerbungen@example.ch"}, "", false},
	} {
		tag, found := FindTag(c.recipients, known)
		if tag != c.tag || found != c.found {
			t.Errorf("FindTag(%q) = %q, %v", c.recipients, tag, found)
		}
	}
}

func TestSenderDomain(t *testing.T) {
	equal(t, "domain", SenderDomain("hr@Migros.ch"), "migros.ch")
	equal(t, "domain", SenderDomain(""), "")
}

func TestForwardedMailAsAttachment(t *testing.T) {
	outer := "From: sohn@example.ch\nTo: bewerbungen+abcd@example.ch\nSubject: Fwd: Original\n" +
		"Content-Type: multipart/mixed; boundary=m\n\n--m\nContent-Type: text/plain\n\nsiehe Anhang\n--m\n" +
		"Content-Type: message/rfc822\nContent-Disposition: attachment\n\n" + string(built{subject: "Original"}.raw()) + "\n--m--\n"
	mail := parse(t, []byte(outer), "")
	equal(t, "filename", mail.Attachments[0].Filename, "weitergeleitet.eml")
	if !bytes.Contains(mail.Attachments[0].Content, []byte("Subject: Original")) {
		t.Errorf("content = %q", mail.Attachments[0].Content)
	}
}

// brokenMail has a line break in its sender's name, which can't be read.
const brokenMail = "From: =?utf-8?q?Frau=0AMeier?= <hr@migros.ch>\r\nSubject: kaputt\r\nMessage-ID: <broken@migros.ch>\r\n" +
	"Content-Type: text/plain; charset=x-unbekannt\r\nContent-Transfer-Encoding: base64\r\n\r\nSGFsbG8=\r\n"

func TestBrokenAndEmptyMailRaise(t *testing.T) {
	for _, raw := range []string{brokenMail, "  \r\n"} {
		var failed *Error
		if _, err := Parse([]byte(raw), "", zurich); !errors.As(err, &failed) || failed.Text == "" {
			t.Errorf("Parse(%q): %v", raw, err)
		}
	}
}

func TestAttachedMailKeepsItsBytes(t *testing.T) {
	// Folded headers, CR LF, a nested mail with parts of its own: what arrived is what is kept
	inner := "From: hr@seeblick.example.com\r\nSubject: eine lange\r\n  Betreffzeile\r\n" +
		"Content-Type: multipart/mixed; boundary=i\r\n\r\nVorwort\r\n--i\r\nContent-Type: text/plain\r\n\r\ninnen\r\n--i--\r\nNachwort\r\n"
	outer := "From: lea@example.ch\r\nContent-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\n" +
		"Content-Type: message/rfc822\r\n\r\n" + inner + "\r\n--o--\r\n"
	mail := parse(t, []byte(outer), "")
	equal(t, "attachments", len(mail.Attachments), 1)
	equal(t, "content", string(mail.Attachments[0].Content), inner)
}

type tableAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256"`
	Mail        *struct {
		From        string   `json:"from"`
		To          []string `json:"to"`
		Subject     string   `json:"subject"`
		Body        string   `json:"body"`
		Attachments []string `json:"attachments"`
	} `json:"mail"`
}

type tableMail struct {
	Name        string            `json:"name"`
	Raw         []byte            `json:"raw"`
	EnvelopeTo  string            `json:"envelope_to"`
	Error       string            `json:"error"`
	MessageID   string            `json:"message_id"`
	From        string            `json:"from"`
	To          []string          `json:"to"`
	Recipients  []string          `json:"recipients"`
	Subject     string            `json:"subject"`
	Body        string            `json:"body"`
	Date        *string           `json:"date"`
	Attachments []tableAttachment `json:"attachments"`
	Links       []string          `json:"links"`
}

func readTable[T any](t testing.TB, file, section string) []T {
	t.Helper()
	text, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var sections map[string][]T
	if err := json.Unmarshal(text, &sections); err != nil {
		t.Fatal(err)
	}
	if len(sections[section]) == 0 {
		t.Fatalf("no %s in %s", section, file)
	}
	return sections[section]
}

// deeper are the mails with files where Python doesn't look (a fault of its), and what is listed of them here.
var deeper = map[string][]string{
	"apple_mixed_alternative_with_pdf_between": {"Dossier.pdf"},
	"pdf_is_the_whole_mail":                    {"Scan.pdf"},
	"webmail_latin1_headers_raw":               {"J\ufffdrg.pdf"},
	// Without the nested multipart itself, which was an empty file
	"nested_boundary_ends_at_the_outer_one": {"anhang-1", "aussen.pdf"},
	"signed_and_multipart_attachment":       {"v.pdf", "smime.p7s"},
	"two_related_parts_in_mixed":            {"anhang-1.png", "anhang-2.html"},
}

func names(mail *Mail) []string {
	out := []string{}
	for _, a := range mail.Attachments {
		out = append(out, a.Filename)
	}
	return out
}

func TestMailsAsPython(t *testing.T) {
	cases := readTable[tableMail](t, "mails.json", "mails")
	if len(cases) < 80 {
		t.Fatalf("only %d mails", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			mail, err := Parse(c.Raw, c.EnvelopeTo, zurich)
			if strings.Contains(c.Name, "charset") && c.Error != "" {
				// Python gives up on these; here they are read, see mail.Part.Content
				if err != nil || mail.Body == "" {
					t.Errorf("%v %+v", err, mail)
				}
				return
			}
			if c.Error != "" {
				var failed *Error
				if !errors.As(err, &failed) {
					t.Fatalf("no error, Python says %q", c.Error)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v, Python reads it", err)
			}
			equal(t, "message id", mail.MessageID, c.MessageID)
			equal(t, "from", mail.From, c.From)
			equal(t, "to", listed(mail.To), c.To)
			equal(t, "recipients", listed(mail.Recipients), c.Recipients)
			equal(t, "subject", mail.Subject, c.Subject)
			equal(t, "body", mail.Body, c.Body)
			var date *string
			if mail.Date != nil {
				text := mail.Date.UTC().Format("2006-01-02T15:04:05")
				date = &text
			}
			equal(t, "date", date, c.Date)
			equal(t, "links", listed(mail.HTMLLinks), c.Links)
			if want, ok := deeper[c.Name]; ok {
				equal(t, "attachments", names(mail), want)
				return
			}
			if len(mail.Attachments) != len(c.Attachments) {
				for _, a := range mail.Attachments {
					t.Logf("got %q %q", a.Filename, a.ContentType)
				}
				t.Fatalf("%d attachments, Python has %d", len(mail.Attachments), len(c.Attachments))
			}
			for i, want := range c.Attachments {
				got := mail.Attachments[i]
				equal(t, "filename", got.Filename, want.Filename)
				equal(t, "content type", got.ContentType, want.ContentType)
				if want.Mail == nil {
					sum := sha256.Sum256(got.Content)
					if hex.EncodeToString(sum[:]) != want.SHA256 {
						t.Errorf("content of %q = %q", got.Filename, got.Content)
					}
					continue
				}
				// Python writes an attached mail anew: what it says is compared, not its bytes
				inner := parse(t, got.Content, "")
				equal(t, "inner from", inner.From, want.Mail.From)
				equal(t, "inner to", listed(inner.To), want.Mail.To)
				equal(t, "inner subject", inner.Subject, want.Mail.Subject)
				equal(t, "inner body", strings.ReplaceAll(inner.Body, "\r\n", "\n"), want.Mail.Body)
				equal(t, "inner attachments", names(inner), want.Mail.Attachments)
			}
		})
	}
}

// multipart writes a multipart of parts, each with its header lines and an empty line before its content.
func multipart(kind, boundary string, parts ...string) string {
	return "Content-Type: multipart/" + kind + "; boundary=" + boundary + "\n\n--" + boundary + "\n" +
		strings.Join(parts, "\n--"+boundary+"\n") + "\n--" + boundary + "--\n"
}

func TestAttachmentsAtAnyDepth(t *testing.T) {
	const (
		plain  = "Content-Type: text/plain\n\nGuten Tag"
		html   = "Content-Type: text/html\n\n<p>Guten Tag</p>"
		rest   = "Content-Type: text/html\n\n<p>Gruss</p>"
		pdf    = "Content-Type: application/pdf; name=cv.pdf\nContent-Disposition: inline; filename=cv.pdf\n\n%PDF"
		photo  = "Content-Type: image/jpeg\nContent-Disposition: inline; filename=IMG_1.jpeg\n\njpeg"
		logo   = "Content-Type: image/png; name=logo.png\nContent-ID: <logo>\n\npng"
		key    = "Content-Type: application/pkcs7-signature; name=smime.p7s\n\nkey"
		invite = "Content-Type: text/calendar; name=invite.ics\n\nBEGIN:VCALENDAR"
	)
	for name, c := range map[string]struct {
		mail string
		want []string
	}{
		"iPhone, a formatted text around a file and a photo": {
			multipart("alternative", "a", plain, multipart("mixed", "m", html, pdf, rest, photo, rest)), []string{"cv.pdf", "IMG_1.jpeg"}},
		"a file beside a logo": {
			multipart("alternative", "a", plain, multipart("related", "r", html, logo, pdf)), []string{"cv.pdf"}},
		"a logo deeper inside": {
			multipart("mixed", "m", multipart("alternative", "a", plain, multipart("related", "r", html, logo)), pdf), []string{"cv.pdf"}},
		"signed": {
			multipart("signed", "s", multipart("mixed", "m", multipart("alternative", "a", plain, html), pdf), key), []string{"cv.pdf", "smime.p7s"}},
		"signed, without a file": {
			multipart("signed", "s", multipart("alternative", "a", plain, html), key), []string{"smime.p7s"}},
		"a second text isn't lost": {
			multipart("mixed", "m", multipart("alternative", "a", plain, html), multipart("alternative", "b", plain, html), pdf),
			[]string{"anhang-1.txt", "cv.pdf"}},
		"an invitation in one more form": {
			multipart("alternative", "a", plain, html, invite), []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			mail := parse(t, []byte("From: a@example.com\nMIME-Version: 1.0\n"+c.mail), "")
			equal(t, "attachments", names(mail), c.want)
			equal(t, "body", mail.Body, "Guten Tag")
			for _, a := range mail.Attachments {
				if a.Filename == "cv.pdf" {
					equal(t, "content", string(a.Content), "%PDF")
				}
			}
		})
	}
}

func TestHTMLAsPython(t *testing.T) {
	for _, c := range readTable[struct {
		HTML, Text string
		Links      []string
	}](t, "html.json", "html") {
		equal(t, "text of "+c.HTML, htmlToText(c.HTML), c.Text)
		equal(t, "links of "+c.HTML, listed(htmlLinks(c.HTML)), c.Links)
	}
}

func htmlLinks(page string) []string {
	links, _ := linksOf(page)
	return links
}

// The links of a signature are told apart by what the mail programs call its element.
func TestLinksOfASignature(t *testing.T) {
	links, signature := linksOf(`<div>Schau <a href="https://yousty.ch/1">hier</a></div>
		<span class="gmail_signature_prefix">-- </span><br>
		<div dir="ltr" class="gmail_signature"><div>Papa <a href="https://firma.ch/team">Firma</a></div><a href="https://firma.ch/blog">Blog</a></div>
		<div class="gmail_quote">Von: <a href="https://yousty.ch/2">weitergeleitet</a>
		<div id="ms-outlook-mobile-signature"><a href="https://aka.ms/x">Outlook</a></div></div><a href="https://yousty.ch/3">x</a>`)
	equal(t, "links", links, []string{"https://yousty.ch/1", "https://yousty.ch/2", "https://yousty.ch/3"})
	equal(t, "signature", signature, []string{"https://firma.ch/team", "https://firma.ch/blog", "https://aka.ms/x"})
}

// listed is a list as the table has it: never null.
func listed(s []string) []string { return append([]string{}, s...) }

// within runs a mail through the reader: it must neither panic nor take long.
func within(t *testing.T, raw []byte) (*Mail, error) {
	t.Helper()
	start := time.Now()
	mail, err := Parse(raw, "", zurich)
	// The limit is that of the plain build; the race detector makes all of it some times slower
	if took := time.Since(start); took > 5*time.Second*slowness {
		t.Errorf("took %v", took)
	}
	return mail, err
}

func TestHostileMails(t *testing.T) {
	big := func(s string, n int) string { return strings.Repeat(s, n) }
	head := "From: a@example.com\nContent-Type: multipart/mixed; boundary=b\n\n"
	nested := &strings.Builder{}
	nested.WriteString("From: a@example.com\n")
	for i := range 10_000 {
		boundary := "b" + strings.Repeat("x", i%7) + "-" + string(rune('a'+i%26))
		nested.WriteString("Content-Type: multipart/mixed; boundary=" + boundary + "\n\n--" + boundary + "\n")
	}
	const size = 20 << 20
	// wantError: whatever can't be read in full is refused, never cut short without saying so
	for name, c := range map[string]struct {
		raw       string
		wantError bool
	}{
		"100,000 parts":              {head + big("--b\nContent-Type: application/pdf\n\nx\n", 100_000) + "--b--\n", true},
		"nesting of 10,000":          {nested.String(), true},
		"nested mails":               {big("Content-Type: message/rfc822\n\n", 10_000), true},
		"a header of 20 MB":          {"Subject: " + big("a ", size/2) + "\n\nx", true},
		"a header of 20 MB folded":   {"To: a@example.com" + big(",\n a@example.com", size/17) + "\n\nx", true},
		"20 MB of encoded words":     {"Subject: " + big("=?utf-8?q?a?=", size/13) + "\n\nx", true},
		"a type of 20 MB":            {"Content-Type: text/plain; " + big("a=b; ", size/5) + "\n\nx", true},
		"a header nobody reads":      {"X-Spam: " + big("a ", size/2) + "\n\nx", false},
		"many headers":               {big("X: y\n", size/5) + "\nx", true},
		"many To headers":            {big("To: a@example.com\n", 19_000) + "\nx", false},
		"long To headers":            {big("To: a@example.com"+big(", a@example.com", 3000)+"\n", 400) + "\nx", true},
		"comments":                   {"From: " + big("(", 30_000) + "\n\nx", true},
		"comments in Delivered-To":   {"Delivered-To: " + big("(", 30_000) + big(")", 30_000) + "\n\nx", true},
		"groups in Delivered-To":     {"Delivered-To: " + big("a:", 30_000) + "\n\nx", true},
		"specials":                   {"To: " + big("<@,:;.\"[", 8000) + "\n\nx", false},
		"glued words":                {"Subject: " + big("=?utf-8?q?a?=", 5000) + "\n\nx", false},
		"delimiter-like lines":       {head + big("--c\n", size/4), false},
		"delimiter-like lines, deep": {"Content-Type: multipart/mixed; boundary=a\n\n" + big("--a\nContent-Type: multipart/mixed; boundary=a\n\n", 90) + big("--x\n", size/4), false},
		"one line":                   {head + "--b\n\n" + big("a", size), false},
		"unfinished tags":            {"Content-Type: text/html\n\n" + big("<a ", size/3), false},
		"ampersands":                 {"Content-Type: text/html\n\n" + big("&", size), false},
		"tags":                       {"Content-Type: text/html\n\n" + big("<p>", size/3), false},
		"comment openers":            {"Content-Type: text/html\n\n" + big("<!--", size/4), false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := within(t, []byte(c.raw))
			if c.wantError != (err != nil) {
				t.Errorf("error = %v, want one: %v", err, c.wantError)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	for _, c := range readTable[tableMail](f, "mails.json", "mails") {
		f.Add(c.Raw)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		mail, err := Parse(raw, "", zurich)
		if (mail == nil) == (err == nil) {
			t.Errorf("mail = %v, error = %v", mail, err)
		}
		// Every error is one the reader means: a crash of its own would show as one of Go's
		if err != nil && strings.Contains(err.Error(), "runtime error") {
			t.Errorf("%v", err)
		}
	})
}

// A mail with more parts than are read is an error as a whole, never a mail with some of its attachments.
func TestPartsLimit(t *testing.T) {
	mail := func(attachments int) []byte {
		return []byte("From: a@b.ch\nContent-Type: multipart/mixed; boundary=b\n\n" +
			strings.Repeat("--b\nContent-Type: application/pdf\n\nx\n", attachments) + "--b--\n")
	}
	// 500 parts: the mail itself and 499 attachments
	equal(t, "attachments", len(parse(t, mail(499), "").Attachments), 499)
	if got, err := Parse(mail(500), "", zurich); err == nil || got != nil {
		t.Errorf("501 parts: %v, %v", got, err)
	}
}

func TestAttachedMailAtTheEndOfACutOffMailKeepsItsBytes(t *testing.T) {
	inner := "From: hr@seeblick.example.com\r\nSubject: x\r\n\r\nletzte Zeile\r\n"
	outer := "From: lea@example.ch\r\nContent-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\n" +
		"Content-Type: message/rfc822\r\n\r\n"
	mail := parse(t, []byte(outer+inner), "")
	equal(t, "attachments", len(mail.Attachments), 1)
	equal(t, "content", string(mail.Attachments[0].Content), inner)
}
