package api_test

// tests/test_inbox.py, and what the Go backend's mail rules add to it. Invented mails only.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

func inbox(me *apitest.Client) []map[string]any {
	return me.Get("/api/inbox").Want(200).List()
}

func mailPath(email map[string]any, action string) string {
	return "/api/inbox/" + apitest.ID(email) + "/" + action
}

// untagged posts a mail to the address without a tag.
func untagged(w *apitest.World, m apitest.Mail) {
	w.T.Helper()
	m.To = "bewerbungen@example.ch"
	w.PostMail(apitest.BuildMail(m), "").Want(200)
}

func zeugnis() []apitest.File { return []apitest.File{pdf("Zeugnis.pdf", "x")} }

func inboxFiles(t *testing.T, w *apitest.World) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.FilesDir, "_posteingang"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestInboxNeedsLogin(t *testing.T) {
	apitest.New(t).Client().Get("/api/inbox").Want(401)
}

func TestInboxSuggestsApplicationBySenderDomain(t *testing.T) {
	// Two applications at the same company: no automatic assignment, but a suggestion
	w, headers, me := mailWorld(t)
	w.CreateApplication(headers, "Migros", map[string]any{"position": "Logistiker", "contact_email": "jobs@migros.ch"})
	migros := w.CreateApplication(headers, "Migros", map[string]any{"position": "Informatiker", "contact_email": "it@migros.ch"})
	w.CreateApplication(headers, "Coop", map[string]any{"contact_email": "jobs@coop.ch"})
	// The second one has the more recent activity
	w.Exec("UPDATE applications SET created_at = '2026-10-0' || id || ' 10:00:00.000000'")
	untagged(w, apitest.Mail{Sender: "hr@migros.ch"})
	items := inbox(me)
	if len(items) != 1 || items[0]["subject"] != "Ihre Bewerbung" {
		t.Fatalf("%v", items)
	}
	want := fmt.Sprint(map[string]any{"id": migros["id"], "company": "Migros", "position": "Informatiker"})
	if got := fmt.Sprint(items[0]["suggestion"]); got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// Of equal activity the first candidate: those of a contact address by id, then those of earlier mails.
func TestSuggestionOfEqualActivityIsTheFirstCandidate(t *testing.T) {
	w, headers, me := mailWorld(t)
	earlier := w.CreateApplication(headers, "Migros Bank", nil)
	first := w.CreateApplication(headers, "Migros", map[string]any{"contact_email": "a@migros.ch"})
	second := w.CreateApplication(headers, "Migros Genossenschaft", map[string]any{"contact_email": "b@migros.ch"})
	w.PostMail(apitest.BuildMail(apitest.Mail{MessageID: "<old@x>"}), tagged(earlier)).Want(200)
	w.Exec("UPDATE applications SET created_at = '2026-10-01 10:00:00.000000'")
	w.Exec("UPDATE events SET occurred_at = '2026-10-01 10:00:00.000000'")
	untagged(w, apitest.Mail{})
	suggested := func() any { return inbox(me)[0]["suggestion"].(map[string]any)["id"] }
	if got := suggested(); got != first["id"] {
		t.Errorf("%v, want %v of %v and %v", got, first["id"], second["id"], earlier["id"])
	}
	me.Patch(appPath(first), map[string]any{"archived": true}).Want(200)
	me.Patch(appPath(second), map[string]any{"archived": true}).Want(200)
	if got := suggested(); got != earlier["id"] {
		t.Errorf("%v, want %v", got, earlier["id"])
	}
}

func TestFreemailSenderGetsNoSuggestion(t *testing.T) {
	w, headers, me := mailWorld(t)
	w.CreateApplication(headers, "Garage Meier", map[string]any{"contact_email": "chef@gmail.com"})
	untagged(w, apitest.Mail{Sender: "chef@gmail.com"})
	if got := inbox(me)[0]["suggestion"]; got != nil {
		t.Errorf("%v", got)
	}
}

func events(me *apitest.Client, application map[string]any) []map[string]any {
	return list(detailOf(me, application)["events"])
}

func TestAssignMovesFilesAndCreatesEvent(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{Attachments: zeugnis()})
	email := inbox(me)[0]
	me.Post(mailPath(email, "assign"), map[string]any{"application_id": migros["id"]}).Want(200)
	if got := inbox(me); len(got) != 0 {
		t.Errorf("%v", got)
	}
	event := events(me, migros)[0]
	if event["type"] != "mail_received" || event["created_by_name"] != nil {
		t.Errorf("%v", event)
	}
	path := list(event["email"].(map[string]any)["attachments"])[0]["path"]
	if path != "migros/2026-10-15_migros_Zeugnis.pdf" {
		t.Errorf("%v", path)
	}
	wantContent(t, w, path, []byte("x"))
	if got := inboxFiles(t, w); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func TestAssignWithEventType(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{})
	email := inbox(me)[0]
	me.Post(mailPath(email, "assign"), map[string]any{"application_id": migros["id"], "event_type": "reply_received"}).Want(200)
	if got := eventsOf(me, migros); !slices.Equal(got, []string{"reply_received"}) {
		t.Errorf("%v", got)
	}
}

func TestAssignTwiceIs409(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{})
	email := inbox(me)[0]
	body := map[string]any{"application_id": migros["id"]}
	me.Post(mailPath(email, "assign"), body).Want(200)
	me.Post(mailPath(email, "assign"), body).Want(409)
}

func TestInboxRefusals(t *testing.T) {
	w, headers, me := mailWorld(t)
	untagged(w, apitest.Mail{})
	email := inbox(me)[0]
	w.CreateApplication(headers, "Coop", nil)
	for _, c := range []struct {
		response *apitest.Response
		status   int
		detail   string
	}{
		{me.Post("/api/inbox/99/assign", map[string]any{"application_id": 1}), 404, "Mail nicht gefunden"},
		{me.Post(mailPath(email, "assign"), map[string]any{"application_id": 99}), 404, "Bewerbung nicht gefunden"},
		{me.Post("/api/inbox/99/create-application", map[string]any{"company": "Coop"}), 404, "Mail nicht gefunden"},
		{me.Post("/api/inbox/99/dismiss", nil), 404, "Mail nicht gefunden"},
		{me.Get("/api/emails/99"), 404, "Mail nicht gefunden"},
		{me.Get("/api/emails/99/raw"), 404, "Mail nicht gefunden"},
	} {
		if got := c.response.Want(c.status).Detail(); got != c.detail {
			t.Errorf("%v, want %v", got, c.detail)
		}
	}
	for _, body := range []map[string]any{{}, {"application_id": "1"}, {"application_id": 1, "event_type": "nix"}} {
		me.Post(mailPath(email, "assign"), body).Want(422)
	}
	for _, body := range []map[string]any{{}, {"company": "  "}, {"company": "Coop", "position": nil},
		{"company": strings.Repeat("x", 201)}} {
		me.Post(mailPath(email, "create-application"), body).Want(422)
	}
	wantRows(t, w, "applications", 1)
	wantRows(t, w, "events", 0)
}

func TestCreateApplicationFromMail(t *testing.T) {
	w, _, me := mailWorld(t)
	untagged(w, apitest.Mail{Sender: "hr@coop.ch", Attachments: zeugnis()})
	email := inbox(me)[0]
	answer := me.Post(mailPath(email, "create-application"),
		map[string]any{"company": " Coop ", "position": "Logistiker EFZ"}).Want(201).JSON()
	application := me.Get(fmt.Sprintf("/api/applications/%v", answer["application_id"])).Want(200).JSON()
	if application["company"] != "Coop" || application["position"] != "Logistiker EFZ" ||
		application["contact_email"] != "hr@coop.ch" || application["status"] != "in_contact" ||
		application["channel"] != "email" || application["created_by_name"] != "Admin" {
		t.Errorf("%v", application)
	}
	if got := column(list(application["events"]), "type"); !slices.Equal(got, []string{"mail_received"}) {
		t.Errorf("%v", got)
	}
	want := []string{"coop/2026-10-15_coop_Zeugnis.pdf", "coop/2026-10-15_coop_mail-Ihre-Bewerbung.eml"}
	if got := filesOfWorld(t, w); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestDismiss(t *testing.T) {
	w, _, me := mailWorld(t)
	untagged(w, apitest.Mail{})
	email := inbox(me)[0]
	me.Post(mailPath(email, "dismiss"), nil).Want(204)
	if got := inbox(me); len(got) != 0 {
		t.Errorf("%v", got)
	}
	if got := me.Get("/api/dashboard").Want(200).JSON()["inbox_count"]; got != 0.0 {
		t.Errorf("%v", got)
	}
}

func TestReadEmailAndRaw(t *testing.T) {
	w, _, me := mailWorld(t)
	raw := apitest.BuildMail(apitest.Mail{To: "bewerbungen@example.ch"})
	w.PostMail(raw, "").Want(200)
	id := apitest.ID(inbox(me)[0])
	if got := me.Get("/api/emails/" + id).Want(200).JSON()["body_text"]; got != "Guten Tag" {
		t.Errorf("%v", got)
	}
	response := me.Get("/api/emails/" + id + "/raw").Want(200)
	if !bytes.Equal(response.Body, raw) {
		t.Errorf("%q", response.Body)
	}
	disposition := response.Header.Get("Content-Disposition")
	if disposition != `attachment; filename="2026-10-15_migros-ch_mail-Ihre-Bewerbung.eml"` {
		t.Errorf("%q", disposition)
	}
	if err := os.Remove(filepath.Join(w.FilesDir, text(t, w, "SELECT raw_path FROM emails"))); err != nil {
		t.Fatal(err)
	}
	if got := me.Get("/api/emails/" + id + "/raw").Want(404).Detail(); got != "Originalmail fehlt auf dem NAS" {
		t.Errorf("%v", got)
	}
}

func TestAssignWithAMissingFileStillWorks(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{Attachments: []apitest.File{pdf("Zeugnis.pdf", "x"), pdf("Brief.pdf", "y")}})
	email := inbox(me)[0]
	// Someone deleted one attachment in File Station
	gone := list(email["attachments"])[0]["path"].(string)
	if err := os.Remove(filepath.Join(w.FilesDir, gone)); err != nil {
		t.Fatal(err)
	}
	response := me.Post(mailPath(email, "assign"), map[string]any{"application_id": migros["id"]}).Want(200).JSON()
	got := column(list(response["attachments"]), "path")
	if !slices.Equal(got, []string{gone, "migros/2026-10-15_migros_Brief.pdf"}) {
		t.Errorf("%v", got)
	}
	me.Get("/api/emails/" + apitest.ID(email) + "/raw").Want(200)
}

func TestFailedAssignMovesFilesBack(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{Attachments: zeugnis()})
	email := inbox(me)[0]
	// The second move fails: its row names a path that leaves the files folder
	w.Exec("UPDATE attachments SET path = '../weg'")
	me.Post(mailPath(email, "assign"), map[string]any{"application_id": migros["id"]}).Want(500)
	want := []string{"2026-10-15_migros-ch_Zeugnis.pdf", "2026-10-15_migros-ch_mail-Ihre-Bewerbung.eml"}
	if got := inboxFiles(t, w); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	if got := inbox(me); len(got) != 1 {
		t.Errorf("%v", got)
	}
}

// Rows that can't be saved: the files are moved back, and no row changes.
func TestFilesMoveBackWhenTheRowsCannotBeSaved(t *testing.T) {
	for _, c := range []struct{ name, statement, table string }{
		{"assign", "INSERT", "events"}, {"create", "INSERT", "events"}, {"delete event", "DELETE", "events"},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := logged(t)
			w, headers, me := mailWorld(t)
			migros := w.CreateApplication(headers, "Migros", nil)
			untagged(w, apitest.Mail{Attachments: zeugnis()})
			email := inbox(me)[0]
			assign := map[string]any{"application_id": migros["id"]}
			if c.name == "delete event" {
				me.Post(mailPath(email, "assign"), assign).Want(200)
			}
			before := filesOfWorld(t, w)
			paths := func() string {
				return text(t, w, `SELECT group_concat(p, ',') FROM (SELECT raw_path p FROM emails
					UNION ALL SELECT path FROM attachments)`)
			}
			rows := paths()
			failOn(w, c.statement, c.table)
			switch c.name {
			case "assign":
				me.Post(mailPath(email, "assign"), assign).Want(500)
			case "create":
				me.Post(mailPath(email, "create-application"), map[string]any{"company": "Coop"}).Want(500)
				wantRows(t, w, "applications", 1)
			default:
				me.Delete("/api/events/" + apitest.ID(events(me, migros)[0])).Want(500)
				wantRows(t, w, "events", 1)
				wantRows(t, w, "emails WHERE application_id IS NOT NULL", 1)
			}
			if got := filesOfWorld(t, w); !slices.Equal(got, before) {
				t.Errorf("%v, want %v", got, before)
			}
			if got := paths(); got != rows {
				t.Errorf("%s, want %s", got, rows)
			}
			if strings.Contains(log.String(), "Zeugnis") || strings.Contains(log.String(), "migros") {
				t.Errorf("the log names the mail: %s", log)
			}
		})
	}
}

func TestDeletingTheMailEventReturnsTheMailToTheInbox(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	untagged(w, apitest.Mail{Attachments: zeugnis()})
	email := inbox(me)[0]
	me.Post(mailPath(email, "assign"), map[string]any{"application_id": migros["id"]}).Want(200)
	event := events(me, migros)[0]
	me.Delete("/api/events/" + apitest.ID(event)).Want(204)

	items := inbox(me)
	if len(items) != 1 || items[0]["id"] != email["id"] {
		t.Fatalf("%v", items)
	}
	path := list(items[0]["attachments"])[0]["path"]
	if path != "_posteingang/2026-10-15_migros-ch_Zeugnis.pdf" {
		t.Errorf("%v", path)
	}
	wantContent(t, w, path, []byte("x"))
}

func TestRacingAssigns(t *testing.T) {
	w, headers, me := mailWorld(t)
	applications := []map[string]any{w.CreateApplication(headers, "Migros", nil), w.CreateApplication(headers, "Coop", nil)}
	untagged(w, apitest.Mail{Attachments: zeugnis()})
	email := inbox(me)[0]
	var statuses [2]int
	var group sync.WaitGroup
	for i := range statuses {
		group.Go(func() {
			statuses[i] = me.Post(mailPath(email, "assign"), map[string]any{"application_id": applications[i]["id"]}).Status
		})
	}
	group.Wait()
	sorted := statuses
	slices.Sort(sorted[:])
	if sorted != [2]int{200, 409} {
		t.Fatalf("%v", statuses)
	}
	folder := "migros/"
	if statuses[1] == 200 {
		folder = "coop/"
	}
	found := filesOfWorld(t, w)
	if len(found) != 2 || !strings.HasPrefix(found[0], folder) || !strings.HasPrefix(found[1], folder) {
		t.Errorf("%v, want two in %s", found, folder)
	}
	wantRows(t, w, "events", 1)
}

func TestDeletingAnApplicationDeletesItsMails(t *testing.T) {
	w, headers, me := mailWorld(t)
	migros := w.CreateApplication(headers, "Migros", nil)
	w.PostMail(apitest.BuildMail(apitest.Mail{Attachments: zeugnis()}), tagged(migros)).Want(200)
	me.Delete(appPath(migros)).Want(204)
	wantRows(t, w, "emails", 0)
	wantRows(t, w, "attachments", 0)
	if got := filesOfWorld(t, w); len(got) != 0 {
		t.Errorf("%v", got)
	}
}
