package api_test

// tests/test_inbound.py, and what the Go backend's mail rules add to it. Invented mails only.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/api"
	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend/internal/files"
)

// mailWorld is a world that takes mails, with the parent Admin logged in.
func mailWorld(t *testing.T, options ...apitest.Option) (*apitest.World, apitest.Headers, *apitest.Client) {
	t.Helper()
	w := apitest.New(t, append([]apitest.Option{apitest.WithInbound}, options...)...)
	headers := w.Login(admin)
	return w, headers, w.Client(headers)
}

func tagged(application map[string]any) string {
	return "bewerbungen+" + application["mail_tag"].(string) + "@example.ch"
}

func detailOf(me *apitest.Client, application map[string]any) map[string]any {
	return me.Get(appPath(application)).Want(200).JSON()
}

// eventsOf are the event types, oldest first.
func eventsOf(me *apitest.Client, application map[string]any) []string {
	types := column(list(detailOf(me, application)["events"]), "type")
	slices.Reverse(types)
	return types
}

func pdf(name, content string) apitest.File {
	return apitest.File{Name: name, ContentType: "application/pdf", Content: []byte(content)}
}

// filesOfWorld are all files in the files folder, relative to it, sorted.
func filesOfWorld(t *testing.T, w *apitest.World) []string {
	t.Helper()
	found := []string{}
	err := filepath.WalkDir(w.FilesDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !entry.IsDir() {
			rel, err := filepath.Rel(w.FilesDir, path)
			found = append(found, filepath.ToSlash(rel))
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func wantContent(t *testing.T, w *apitest.World, path any, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(w.FilesDir, path.(string)))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("%v holds %q (%v), want %q", path, got, err, want)
	}
}

func text(t *testing.T, w *apitest.World, query string, args ...any) (value string) {
	t.Helper()
	if err := w.DB.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func wantStatus(t *testing.T, response *apitest.Response, status string) map[string]any {
	t.Helper()
	body := response.Want(200).JSON()
	if body["status"] != status {
		t.Fatalf("%v, want %s", body, status)
	}
	return body
}

func TestNotConfiguredIs503(t *testing.T) {
	w := apitest.New(t)
	w.PostMail(apitest.BuildMail(apitest.Mail{}), "").Want(503)
}

func TestWrongSecretIs401(t *testing.T) {
	w, _, _ := mailWorld(t)
	w.PostMail(apitest.BuildMail(apitest.Mail{}), "", apitest.Headers{"X-Inbound-Secret": "falsch"}).Want(401)
}

func TestTaggedMailCreatesEventAndFiles(t *testing.T) {
	w, headers, me := mailWorld(t)
	app := w.CreateApplication(headers, "Migros", nil)
	raw := apitest.BuildMail(apitest.Mail{To: tagged(app), Subject: "Einladung zum Gespräch",
		Attachments: []apitest.File{pdf("Lebenslauf Müller.pdf", "%PDF")}})
	answer := wantStatus(t, w.PostMail(raw, ""), "stored")
	if answer["application_id"] != app["id"] {
		t.Fatalf("%v", answer)
	}
	result := detailOf(me, app)
	if result["status"] != "in_contact" {
		t.Errorf("%v", result["status"])
	}
	event := list(result["events"])[0]
	if event["type"] != "mail_received" || event["note"] != "Einladung zum Gespräch" ||
		event["occurred_at"] != "2026-10-15T07:30:00Z" || event["created_by_name"] != nil {
		t.Errorf("%v", event)
	}
	attachment := list(event["email"].(map[string]any)["attachments"])[0]
	if attachment["filename"] != "Lebenslauf Müller.pdf" ||
		attachment["path"] != "migros/2026-10-15_migros_Lebenslauf-Mueller.pdf" {
		t.Errorf("%v", attachment)
	}
	wantContent(t, w, attachment["path"], []byte("%PDF"))
	want := []string{"migros/2026-10-15_migros_Lebenslauf-Mueller.pdf",
		"migros/2026-10-15_migros_mail-Einladung-zum-Gespraech.eml"}
	if got := filesOfWorld(t, w); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestBccUsesEnvelopeRecipient(t *testing.T) {
	w, headers, _ := mailWorld(t)
	app := w.CreateApplication(headers, "Migros", nil)
	raw := apitest.BuildMail(apitest.Mail{Sender: "sohn@example.ch", To: "hr@migros.ch"})
	if answer := w.PostMail(raw, tagged(app)).Want(200).JSON(); answer["application_id"] != app["id"] {
		t.Errorf("%v", answer)
	}
}

func sohn(w *apitest.World) {
	w.T.Helper()
	w.CreateUser("Sohn", false, map[string]any{"email": "sohn@example.ch"})
}

func TestFirstMailFromAUserIsTheApplication(t *testing.T) {
	// BCC'ing the app on the application mail must count as "Bewerbung gesendet", so the status becomes "Offen" and
	// the follow-up reminder can start
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", nil)
	w.PostMail(apitest.BuildMail(apitest.Mail{Sender: "Sohn <Sohn@Example.ch>", To: "hr@migros.ch", Cc: tagged(app)}), "").Want(200)
	if got := eventsOf(me, app); !slices.Equal(got, []string{"sent"}) {
		t.Errorf("%v", got)
	}
	if got := detailOf(me, app)["status"]; got != "open" {
		t.Errorf("%v", got)
	}
}

func TestLaterMailsFromAUserAreMailSent(t *testing.T) {
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", nil)
	for _, m := range []apitest.Mail{
		{MessageID: "<a@x>", Date: "Thu, 01 Oct 2026 09:00:00 +0200"},
		{MessageID: "<b@x>", Date: "Thu, 15 Oct 2026 09:00:00 +0200"},
	} {
		m.Sender, m.To, m.Cc = "sohn@example.ch", "hr@migros.ch", tagged(app)
		w.PostMail(apitest.BuildMail(m), "").Want(200)
	}
	if got := eventsOf(me, app); !slices.Equal(got, []string{"sent", "mail_sent"}) {
		t.Errorf("%v", got)
	}
}

const forwardedBody = `Hier die Antwort.

---------- Forwarded message ---------
Von: Personal Migros <HR@migros.ch>
Date: Mi., 14. Okt. 2026
Subject: Ihre Bewerbung

Gerne laden wir Sie ein ...
`

func TestReplyForwardedByAUserCountsAsReplyFromTheCompany(t *testing.T) {
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", nil)
	raw := apitest.BuildMail(apitest.Mail{Sender: "sohn@example.ch", To: tagged(app), Subject: "WG: Ihre Bewerbung",
		Body: forwardedBody})
	w.PostMail(raw, "").Want(200)
	if got := eventsOf(me, app); !slices.Equal(got, []string{"reply_received"}) {
		t.Errorf("%v", got)
	}
	if got := text(t, w, "SELECT from_addr FROM emails"); got != "hr@migros.ch" {
		t.Errorf("%q", got)
	}
	if got := detailOf(me, app)["status"]; got != "in_contact" {
		t.Errorf("%v", got)
	}
}

func TestForwardedReplyWithoutAReadableSenderIsStillAReply(t *testing.T) {
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", nil)
	w.PostMail(apitest.BuildMail(apitest.Mail{Sender: "sohn@example.ch", To: tagged(app), Subject: "Fwd: Einladung",
		Body: "siehe unten"}), "").Want(200)
	if got := eventsOf(me, app); !slices.Equal(got, []string{"reply_received"}) {
		t.Errorf("%v", got)
	}
	if got := text(t, w, "SELECT from_addr FROM emails"); got != "sohn@example.ch" {
		t.Errorf("%q", got)
	}
}

func TestForwardedOwnApplicationCountsAsSent(t *testing.T) {
	// Forgot the BCC and forwarded the sent application afterwards
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", nil)
	body := "Von: Sohn <sohn@example.ch>\nAn: hr@migros.ch\nBetreff: Bewerbung\n\nSehr geehrte Damen und Herren"
	w.PostMail(apitest.BuildMail(apitest.Mail{Sender: "sohn@example.ch", To: tagged(app), Subject: "WG: Bewerbung",
		Body: body}), "").Want(200)
	if got := eventsOf(me, app); !slices.Equal(got, []string{"sent"}) {
		t.Errorf("%v", got)
	}
}

func TestForwardedUntaggedReplyIsAssignedByTheCompanysDomain(t *testing.T) {
	w, headers, me := mailWorld(t)
	sohn(w)
	app := w.CreateApplication(headers, "Migros", map[string]any{"contact_email": "jobs@migros.ch"})
	raw := apitest.BuildMail(apitest.Mail{Sender: "sohn@example.ch", To: "bewerbungen@example.ch",
		Subject: "WG: Ihre Bewerbung", Body: forwardedBody})
	if answer := w.PostMail(raw, "").Want(200).JSON(); answer["application_id"] != app["id"] {
		t.Errorf("%v", answer)
	}
	if got := eventsOf(me, app); !slices.Equal(got, []string{"reply_received"}) {
		t.Errorf("%v", got)
	}
}

func TestUntaggedMailGoesToInbox(t *testing.T) {
	w, _, me := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{To: "bewerbungen@example.ch", Attachments: []apitest.File{pdf("Zeugnis.pdf", "x")}})
	if answer := w.PostMail(raw, "").Want(200).JSON(); answer["application_id"] != nil {
		t.Errorf("%v", answer)
	}
	wantRows(t, w, "emails", 1)
	got := text(t, w, "SELECT path FROM attachments WHERE email_id = (SELECT id FROM emails WHERE application_id IS NULL)")
	if got != "_posteingang/2026-10-15_migros-ch_Zeugnis.pdf" {
		t.Errorf("%q", got)
	}
	if count := me.Get("/api/dashboard").Want(200).JSON()["inbox_count"]; count != 1.0 {
		t.Errorf("%v", count)
	}
}

func TestDuplicateMessageIdIsIgnored(t *testing.T) {
	w, _, _ := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{})
	wantStatus(t, w.PostMail(raw, ""), "stored")
	files := filesOfWorld(t, w)
	w.Clock.Set(time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC))
	w.Exec("UPDATE settings SET last_inbound_error = 'old'")
	wantStatus(t, w.PostMail(raw, ""), "duplicate")
	wantRows(t, w, "emails", 1)
	if got := filesOfWorld(t, w); !slices.Equal(got, files) {
		t.Errorf("%v, want %v", got, files)
	}
	got := text(t, w, "SELECT CAST(last_inbound_at AS TEXT) || '/' || COALESCE(last_inbound_error, 'none') FROM settings")
	if got != "2026-12-24 08:00:00.000000/none" {
		t.Errorf("%q", got)
	}
}

func TestBrokenMailIsKeptAndReported(t *testing.T) {
	w, _, _ := mailWorld(t)
	wantStatus(t, w.PostMail([]byte(apitest.BrokenMail), ""), "stored")
	if got := text(t, w, "SELECT subject FROM emails WHERE parse_error != ''"); got != "(konnte nicht gelesen werden)" {
		t.Errorf("%q", got)
	}
	wantContent(t, w, text(t, w, "SELECT raw_path FROM emails"), []byte(apitest.BrokenMail))
	wantRows(t, w, "settings WHERE last_inbound_error != '' AND last_inbound_at IS NOT NULL", 1)
	// Delivered again, it is stored once
	wantStatus(t, w.PostMail([]byte(apitest.BrokenMail), ""), "duplicate")
	wantRows(t, w, "emails", 1)
	wantRows(t, w, "settings WHERE last_inbound_error != ''", 1)

	w.PostMail(apitest.BuildMail(apitest.Mail{}), "").Want(200)
	wantRows(t, w, "settings WHERE last_inbound_error IS NULL", 1)
}

// A charset nobody knows: the mail is read as UTF-8, else as Windows-1252, and goes where it belongs.
func TestMailInAnUnknownCharset(t *testing.T) {
	w, headers, _ := mailWorld(t)
	app := w.CreateApplication(headers, "Migros", nil)
	for i, body := range []string{"Gr\u00fcezi", "Gr\xfcezi"} {
		raw := fmt.Sprintf("From: hr@migros.ch\r\nTo: bewerbungen+%v@example.ch\r\nSubject: Einladung\r\n"+
			"Message-ID: <%d@migros.ch>\r\nContent-Type: text/plain; charset=x-unbekannt\r\n\r\n%s\r\n", app["mail_tag"], i, body)
		if got := wantStatus(t, w.PostMail([]byte(raw), ""), "stored"); got["application_id"] != app["id"] {
			t.Errorf("%v", got)
		}
	}
	wantRows(t, w, "emails WHERE body_text = 'Gr\u00fcezi' AND parse_error IS NULL AND subject = 'Einladung'", 2)
}

func TestMailWithoutDateUsesArrivalTime(t *testing.T) {
	w, _, _ := mailWorld(t)
	before := time.Now().UTC().Add(-time.Second)
	w.PostMail(apitest.BuildMail(apitest.Mail{Date: "-"}), "").Want(200)
	var received string
	if err := w.DB.QueryRow("SELECT CAST(received_at AS TEXT) FROM emails").Scan(&received); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse("2006-01-02 15:04:05.000000", received)
	if err != nil || at.Before(before) || at.After(time.Now().UTC()) {
		t.Errorf("%q (%v)", received, err)
	}
}

func smallMails(limit int64) apitest.Option { return func(d *api.Deps) { d.MaxMailBytes = limit } }

func TestOversizeMailIs413(t *testing.T) {
	w, _, _ := mailWorld(t, smallMails(10))
	w.PostMail(apitest.BuildMail(apitest.Mail{}), "").Want(413)
}

func TestUntaggedMailFromAKnownCompanyIsAssigned(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", map[string]any{"contact_email": "jobs@migros.ch"})
	w.CreateApplication(headers, "Coop", map[string]any{"contact_email": "jobs@coop.ch"})
	raw := apitest.BuildMail(apitest.Mail{To: "sohn@example.ch", Sender: "hr@migros.ch",
		Attachments: []apitest.File{pdf("Einladung.pdf", "x")}})
	if answer := w.PostMail(raw, "bewerbungen@example.ch").Want(200).JSON(); answer["application_id"] != migros["id"] {
		t.Errorf("%v", answer)
	}
	if got := eventsOf(me, migros); !slices.Equal(got, []string{"mail_received"}) {
		t.Errorf("%v", got)
	}
	if got := text(t, w, "SELECT path FROM attachments"); !strings.HasPrefix(got, "migros/") {
		t.Errorf("%q", got)
	}
}

func TestUntaggedMailMatchesEarlierMailsOfTheSenderDomain(t *testing.T) {
	w, headers, _ := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	w.PostMail(apitest.BuildMail(apitest.Mail{Sender: "hr@migros.ch", MessageID: "<m1@migros.ch>"}), tagged(migros)).Want(200)
	raw := apitest.BuildMail(apitest.Mail{Sender: "chefin@migros.ch", To: "bewerbungen@example.ch", MessageID: "<m2@migros.ch>"})
	if answer := w.PostMail(raw, "").Want(200).JSON(); answer["application_id"] != migros["id"] {
		t.Errorf("%v", answer)
	}
}

func TestUntaggedMailStaysInInboxUnlessTheMatchIsUnique(t *testing.T) {
	// two_applications: ambiguous, which one? archived: finished applications get no new mails automatically.
	// freemail: gmail.com says nothing about the company
	for _, setup := range []string{"two_applications", "archived", "freemail"} {
		t.Run(setup, func(t *testing.T) {
			w, headers, me := mailWorld(t)
			sender := "hr@migros.ch"
			contact := func(company, address string) map[string]any {
				return w.CreateApplication(headers, company, map[string]any{"contact_email": address})
			}
			switch setup {
			case "two_applications":
				contact("Migros", "a@migros.ch")
				contact("Migros Bank", "b@migros.ch")
			case "archived":
				me.Patch(appPath(contact("Migros", "a@migros.ch")), map[string]any{"archived": true}).Want(200)
			default:
				sender = "chef@gmail.com"
				contact("Garage Meier", sender)
			}
			raw := apitest.BuildMail(apitest.Mail{Sender: sender, To: "bewerbungen@example.ch"})
			if answer := w.PostMail(raw, "").Want(200).JSON(); answer["application_id"] != nil {
				t.Errorf("%v", answer)
			}
		})
	}
}

func TestUntaggedMailFromAUserStaysInInbox(t *testing.T) {
	// A forwarded mail comes from the user, not from the company
	w, headers, _ := mailWorld(t)
	w.CreateUser("Sohn", false, map[string]any{"email": "sohn@firma-papa.ch"})
	w.CreateApplication(headers, "Firma Papa", map[string]any{"contact_email": "hr@firma-papa.ch"})
	raw := apitest.BuildMail(apitest.Mail{Sender: "sohn@firma-papa.ch", To: "bewerbungen@example.ch"})
	if answer := w.PostMail(raw, "").Want(200).JSON(); answer["application_id"] != nil {
		t.Errorf("%v", answer)
	}
}

// Beyond the Python tests

// A domain is compared as text: "_" and "%" stand for themselves, and only ASCII letters count in either case.
func TestSenderDomainIsTakenLiterally(t *testing.T) {
	for _, c := range []struct {
		contact, sender string
		matches         bool
	}{
		{"jobs@meier-bau.ch", "hr@meier_bau.ch", false},
		{"jobs@meier_bau.ch", "hr@meier_bau.ch", true},
		{"jobs@meier-bau.ch", "hr@%.ch", false},
		{"jobs@sub.migros.ch", "hr@migros.ch", false},
		{"jobs@migros.ch", "HR@MIGROS.CH", true},
		{"jobs@MIGROS.ch", "hr@migros.ch", true},
		{"jobs@zürich.ch", "hr@zürich.ch", true},
		{"jobs@zÜrich.ch", "hr@zürich.ch", false},
	} {
		w, headers, _ := mailWorld(t)
		app := w.CreateApplication(headers, "Meier", nil)
		// As stored: the API would lower it
		w.Exec("UPDATE applications SET contact_email = ?", c.contact)
		raw := apitest.BuildMail(apitest.Mail{Sender: c.sender, To: "bewerbungen@example.ch"})
		answer := w.PostMail(raw, "").Want(200).JSON()
		if got := answer["application_id"] == app["id"]; got != c.matches {
			t.Errorf("%s for %s: %v, want matched %v", c.sender, c.contact, answer, c.matches)
		}
	}
}

func TestSameMailTwiceAtOnce(t *testing.T) {
	w, _, _ := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{To: "bewerbungen@example.ch"})
	var statuses [2]string
	var group sync.WaitGroup
	for i := range statuses {
		group.Go(func() {
			status, _ := w.PostMail(raw, "").JSON()["status"].(string)
			statuses[i] = status
		})
	}
	group.Wait()
	slices.Sort(statuses[:])
	if statuses != [2]string{"duplicate", "stored"} {
		t.Errorf("%v", statuses)
	}
	wantRows(t, w, "emails", 1)
	if got := filesOfWorld(t, w); len(got) != 1 || !strings.HasSuffix(got[0], ".eml") {
		t.Errorf("%v", got)
	}
}

// readOnly takes the right to write in the folder away for the test.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	notAsRoot(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// failOn makes the next statement of this kind on the table fail.
func failOn(w *apitest.World, statement, table string) {
	w.Exec("CREATE TRIGGER fail BEFORE " + statement + " ON " + table + " BEGIN SELECT RAISE(ABORT, 'no'); END")
}

// logged collects what is logged while the test runs.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	out, previous := &bytes.Buffer{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return out
}

func TestMailThatCannotBeStored(t *testing.T) {
	raw := apitest.BuildMail(apitest.Mail{To: "bewerbungen@example.ch", Sender: "personalchefin@geheim-ag.ch",
		Subject: "Vertraulich", Body: "streng geheimer Text",
		Attachments: []apitest.File{pdf("Zeugnis.pdf", "x"), pdf("Brief.pdf", "y")}})
	broken := []byte(strings.Replace(apitest.BrokenMail, "kaputt", "Vertraulich", 1))
	for name, breakIt := range map[string]func(*apitest.World){
		"folder":     func(w *apitest.World) { readOnly(w.T.(*testing.T), filepath.Join(w.FilesDir, "_posteingang")) },
		"email":      func(w *apitest.World) { failOn(w, "INSERT", "emails") },
		"attachment": func(w *apitest.World) { failOn(w, "INSERT", "attachments") },
		"settings":   func(w *apitest.World) { failOn(w, "UPDATE", "settings") },
	} {
		t.Run(name, func(t *testing.T) {
			log := logged(t)
			w, _, _ := mailWorld(t)
			breakIt(w)
			w.PostMail(raw, "").Want(500)
			if name != "attachment" {
				w.PostMail(broken, "").Want(500)
			}
			wantRows(t, w, "emails", 0)
			wantRows(t, w, "attachments", 0)
			wantRows(t, w, "settings WHERE last_inbound_at IS NOT NULL", 0)
			if got := filesOfWorld(t, w); len(got) != 0 {
				t.Errorf("files without a row: %v", got)
			}
			for _, secret := range []string{"geheim", "Vertraulich", "Zeugnis", "migros"} {
				if strings.Contains(log.String(), secret) {
					t.Errorf("the log says %q: %s", secret, log)
				}
			}
		})
	}
}

// fillDisk lets the disk fill up while the second file is written; the returned func gives it space again.
func fillDisk(t *testing.T) func() {
	t.Helper()
	writer := files.Writer
	restore := func() { files.Writer = writer }
	t.Cleanup(restore)
	written := 0
	files.Writer = func(file *os.File) io.Writer {
		if written++; written == 2 {
			return fullWriter{}
		}
		return writer(file)
	}
	return restore
}

type fullWriter struct{}

func (fullWriter) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestDiskFullWhileASecondFileIsWritten(t *testing.T) {
	w, _, _ := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{To: "bewerbungen@example.ch", Attachments: zeugnis()})
	restore := fillDisk(t)
	w.PostMail(raw, "").Want(500)
	wantRows(t, w, "emails", 0)
	wantRows(t, w, "attachments", 0)
	if got := filesOfWorld(t, w); len(got) != 0 {
		t.Errorf("files without a row: %v", got)
	}
	// The worker delivers it again
	restore()
	wantStatus(t, w.PostMail(raw, ""), "stored")
	wantRows(t, w, "emails", 1)
	wantRows(t, w, "attachments", 1)
	if got := filesOfWorld(t, w); len(got) != 2 {
		t.Errorf("%v", got)
	}
}

// The log of a download that fails names no file: a mail's file has its sender and its name.
func TestLogOfAFailedDownloadNamesNoFile(t *testing.T) {
	log := logged(t)
	w, _, me := mailWorld(t)
	untagged(w, apitest.Mail{Attachments: zeugnis()})
	attachment := list(inbox(me)[0]["attachments"])[0]
	path := filepath.Join(w.FilesDir, attachment["path"].(string))
	download := "/api/attachments/" + apitest.ID(attachment)
	// A folder in the file's place, then a name too long to be looked at
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o755)); err != nil {
		t.Fatal(err)
	}
	me.Get(download).Want(500)
	w.Exec("UPDATE attachments SET path = ?", "migros-"+strings.Repeat("x", 300))
	me.Get(download).Want(500)
	if strings.Contains(log.String(), "Zeugnis") || strings.Contains(log.String(), "migros") {
		t.Errorf("the log names the file: %s", log)
	}
}

func TestMailOfAnApplicationThatCannotBeStored(t *testing.T) {
	w, headers, _ := mailWorld(t)
	app := w.CreateApplication(headers, "Migros", nil)
	failOn(w, "INSERT", "events")
	w.PostMail(apitest.BuildMail(apitest.Mail{To: tagged(app), Attachments: []apitest.File{pdf("Zeugnis.pdf", "x")}}), "").Want(500)
	wantRows(t, w, "emails", 0)
	wantRows(t, w, "attachments", 0)
	if got := filesOfWorld(t, w); len(got) != 0 {
		t.Errorf("files without a row: %v", got)
	}
}

func TestLogOfAnUnreadableMailNamesNothingOfIt(t *testing.T) {
	log := logged(t)
	w, _, _ := mailWorld(t)
	raw := strings.Replace(apitest.BrokenMail, "Frau", "geheim", 1)
	wantStatus(t, w.PostMail([]byte(raw), ""), "stored")
	if !strings.Contains(log.String(), "unreadable") {
		t.Errorf("not logged: %q", log)
	}
	for _, secret := range []string{"geheim", "kaputt", "migros"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log says %q: %s", secret, log)
		}
	}
}

// unread is a request body that tells whether it was read.
type unread struct {
	io.Reader
	read bool
}

func (u *unread) Read(p []byte) (int, error) {
	u.read = true
	return u.Reader.Read(p)
}

func TestInboundRefusalsInOrder(t *testing.T) {
	raw := apitest.BuildMail(apitest.Mail{})
	post := func(w *apitest.World, secret string, length int64) (int, bool) {
		body := &unread{Reader: bytes.NewReader(raw)}
		req := httptest.NewRequest(http.MethodPost, "/api/inbound", body)
		req.ContentLength = length
		req.Header.Set("X-Inbound-Secret", secret)
		rec := httptest.NewRecorder()
		w.Handler.ServeHTTP(rec, req)
		return rec.Code, body.read
	}
	for _, c := range []struct {
		name    string
		options []apitest.Option
		secret  string
		length  int64
		status  int
		read    bool
	}{
		{"not configured", []apitest.Option{smallMails(10)}, "falsch", int64(len(raw)), 503, false},
		{"wrong secret", []apitest.Option{apitest.WithInbound, smallMails(10)}, "falsch", int64(len(raw)), 401, false},
		{"no secret", []apitest.Option{apitest.WithInbound}, "", int64(len(raw)), 401, false},
		{"too large by its length", []apitest.Option{apitest.WithInbound, smallMails(10)}, apitest.InboundSecret, int64(len(raw)), 413, false},
		{"too large without a length", []apitest.Option{apitest.WithInbound, smallMails(10)}, apitest.InboundSecret, -1, 413, true},
		{"just fits", []apitest.Option{apitest.WithInbound, smallMails(int64(len(raw)))}, apitest.InboundSecret, -1, 200, true},
		{"one byte too many", []apitest.Option{apitest.WithInbound, smallMails(int64(len(raw)) - 1)}, apitest.InboundSecret, -1, 413, true},
	} {
		w := apitest.New(t, c.options...)
		if status, read := post(w, c.secret, c.length); status != c.status || read != c.read {
			t.Errorf("%s: %d, read %v; want %d, %v", c.name, status, read, c.status, c.read)
		}
		if c.status != 200 {
			wantRows(t, w, "emails", 0)
		}
	}
}

func TestMailOfTheFullSizeLimit(t *testing.T) {
	w, _, _ := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{})
	full := append(raw, bytes.Repeat([]byte("\n"), 25*1024*1024-len(raw))...)
	w.PostMail(append(full, '\n'), "").Want(413)
	wantStatus(t, w.PostMail(full, ""), "stored")
	wantContent(t, w, text(t, w, "SELECT raw_path FROM emails"), full)
}

// A body that breaks off is not a mail: nothing is stored, and the worker is told.
func TestMailCutOffIsNotStored(t *testing.T) {
	w, _, _ := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{})
	req := httptest.NewRequest(http.MethodPost, "/api/inbound",
		io.MultiReader(bytes.NewReader(raw[:len(raw)/2]), failingReader{}))
	req.Header.Set("X-Inbound-Secret", apitest.InboundSecret)
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	wantRows(t, w, "emails", 0)
	if got := filesOfWorld(t, w); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestRawMailIsKeptByteForByte(t *testing.T) {
	w, _, me := mailWorld(t)
	raw := []byte("From: hr@migros.ch\r\nTo: x@example.ch\nSubject: Gr\xfc\xdfe\r\n\r\nZeile\r\nnoch eine\rund\x00\xff\n\n\n")
	answer := wantStatus(t, w.PostMail(raw, ""), "stored")
	wantContent(t, w, text(t, w, "SELECT raw_path FROM emails"), raw)
	got := me.Get("/api/emails/" + apitest.ID(map[string]any{"id": answer["email_id"]}) + "/raw").Want(200)
	if !bytes.Equal(got.Body, raw) {
		t.Errorf("%q", got.Body)
	}
	if kind := got.Header.Get("Content-Type"); kind != "message/rfc822" {
		t.Errorf("%q", kind)
	}
}

// Root may write everywhere; CI and scripts/go-dev.sh run as a user
func notAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes into every folder")
	}
}
