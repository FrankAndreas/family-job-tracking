package api_test

// tests/test_applications.py.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
)

// signedIn is a world and the client of the parent Admin (the fixtures client and admin_headers).
func signedIn(t *testing.T) (*apitest.World, *apitest.Client) {
	t.Helper()
	w := apitest.New(t)
	return w, w.Client(w.Login(admin))
}

func ago(days int) string {
	return time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
}

func appPath(application map[string]any) string {
	return "/api/applications/" + apitest.ID(application)
}

func list(value any) []map[string]any {
	items := []map[string]any{}
	for _, item := range value.([]any) {
		items = append(items, item.(map[string]any))
	}
	return items
}

func column(items []map[string]any, key string) []string {
	found := []string{}
	for _, item := range items {
		found = append(found, fmt.Sprint(item[key]))
	}
	return found
}

func pdfFile(name, content string) apitest.File {
	return apitest.File{Name: name, ContentType: "application/pdf", Content: []byte(content)}
}

func wantNoFile(t *testing.T, w *apitest.World, path any) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(w.FilesDir, path.(string))); !os.IsNotExist(err) {
		t.Errorf("%v is there: %v", path, err)
	}
}

func TestEndpointsNeedLogin(t *testing.T) {
	w := apitest.New(t)
	w.Client().Get("/api/applications").Want(401)
	w.Client().Get("/api/dashboard").Want(401)
}

func TestCreateApplication(t *testing.T) {
	w, _ := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", map[string]any{"position": "Kaufmann EFZ", "channel": "portal"})
	if app["status"] != "draft" || app["channel"] != "portal" || len(app["mail_tag"].(string)) != 4 ||
		app["mail_address"] != nil || app["created_by_name"] != "Admin" || len(list(app["events"])) != 0 {
		t.Errorf("%v", app)
	}
}

func TestMailAddressUsesInboundAddress(t *testing.T) {
	w, _ := signedIn(t)
	w.Exec("UPDATE settings SET inbound_address = 'bewerbungen@example.ch'")
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	if want := fmt.Sprintf("bewerbungen+%s@example.ch", app["mail_tag"]); app["mail_address"] != want {
		t.Errorf("%v, want %s", app["mail_address"], want)
	}
}

func TestBlankCompanyIsRejected(t *testing.T) {
	_, me := signedIn(t)
	me.Post("/api/applications", map[string]any{"company": "   "}).Want(422)
}

func TestStatusFollowsEvents(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	for _, step := range []struct{ kind, at, status string }{
		{"sent", "2026-10-01T10:00:00+02:00", "open"},
		{"reply_received", "2026-10-03T10:00:00+02:00", "in_contact"},
		{"rejection", "2026-10-05T10:00:00+02:00", "closed_rejection"},
		{"offer", "2026-10-07T10:00:00+02:00", "closed_offer"},
	} {
		w.AddEvent(headers, app["id"], apitest.Event{Type: step.kind, OccurredAt: step.at})
		if got := me.Get(appPath(app)).Want(200).JSON()["status"]; got != step.status {
			t.Errorf("after %s: %v", step.kind, got)
		}
	}
	detail := me.Get(appPath(app)).Want(200).JSON()
	if got := column(list(detail["events"]), "type"); !slices.Equal(got, []string{"offer", "rejection", "reply_received", "sent"}) {
		t.Errorf("%v", got)
	}
}

func TestEventTimeIsConvertedToUtc(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	withOffset := w.AddEvent(headers, app["id"], apitest.Event{OccurredAt: "2026-10-01T10:00:00+02:00"})
	naiveLocal := w.AddEvent(headers, app["id"], apitest.Event{OccurredAt: "2026-10-01T10:00:00"})
	for _, event := range []map[string]any{withOffset, naiveLocal} {
		if event["occurred_at"] != "2026-10-01T08:00:00Z" {
			t.Errorf("%v", event["occurred_at"])
		}
	}
	bad := me.PostForm(appPath(app)+"/events", url.Values{"type": {"sent"}, "occurred_at": {"gestern"}})
	wantRefusal(t, bad, 422, "Ungültiges Datum")
}

func TestEventWithFiles(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{OccurredAt: "2026-10-15T09:00:00+02:00", Files: []apitest.File{
		pdfFile("Lebenslauf.pdf", "%PDF-1"), pdfFile("Lebenslauf.pdf", "%PDF-2"),
	}})
	if event["created_by_name"] != "Admin" {
		t.Errorf("%v", event["created_by_name"])
	}
	attachments := list(event["attachments"])
	want := []string{"migros/2026-10-15_migros_Lebenslauf.pdf", "migros/2026-10-15_migros_Lebenslauf_2.pdf"}
	if got := column(attachments, "path"); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if attachments[0]["filename"] != "Lebenslauf.pdf" || attachments[0]["content_type"] != "application/pdf" ||
		attachments[0]["size"] != 6.0 {
		t.Errorf("%v", attachments[0])
	}
	download := me.Get("/api/attachments/" + apitest.ID(attachments[0])).Want(200)
	if string(download.Body) != "%PDF-1" || !strings.Contains(download.Header.Get("Content-Disposition"), "Lebenslauf.pdf") {
		t.Errorf("%q %v", download.Body, download.Header)
	}
}

func TestTooLargeUploadIs413(t *testing.T) {
	w, me := signedIn(t)
	limitUploads(t, 5)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	response := me.PostForm(appPath(app)+"/events",
		url.Values{"type": {"sent"}, "occurred_at": {"2026-10-01T10:00:00"}}, pdfFile("gross.pdf", "123456"))
	wantRefusal(t, response, 413, "gross.pdf ist grösser als 25 MB")
	wantNoFile(t, w, "migros")
	if events := list(me.Get(appPath(app)).Want(200).JSON()["events"]); len(events) != 0 {
		t.Errorf("%v", events)
	}
}

func TestUpdateAndDeleteEvent(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{})
	updated := me.Patch("/api/events/"+apitest.ID(event), map[string]any{"type": "followed_up", "note": " Telefon "}).
		Want(200).JSON()
	if updated["type"] != "followed_up" || updated["note"] != "Telefon" || updated["occurred_at"] != event["occurred_at"] {
		t.Errorf("%v", updated)
	}
	me.Delete("/api/events/" + apitest.ID(event)).Want(204)
	if events := list(me.Get(appPath(app)).Want(200).JSON()["events"]); len(events) != 0 {
		t.Errorf("%v", events)
	}
}

func TestDeleteAttachmentRemovesFile(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{Files: []apitest.File{pdfFile("cv.pdf", "x")}})
	attachment := list(event["attachments"])[0]
	me.Delete("/api/attachments/" + apitest.ID(attachment)).Want(204)
	wantNoFile(t, w, attachment["path"])
	left := list(me.Get(appPath(app)).Want(200).JSON()["events"])[0]["attachments"]
	if len(list(left)) != 0 {
		t.Errorf("%v", left)
	}
	wantRefusal(t, me.Delete("/api/attachments/"+apitest.ID(attachment)), 404, "Datei nicht gefunden")
}

func TestListFilters(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	migros := w.CreateApplication(headers, "Migros", nil)
	coop := w.CreateApplication(headers, "Coop", map[string]any{"position": "Logistiker EFZ"})
	w.AddEvent(headers, migros["id"], apitest.Event{})
	me.Patch(appPath(coop), map[string]any{"archived": true}).Want(200)

	companies := func(query string) []string {
		t.Helper()
		return column(me.Get("/api/applications"+query).Want(200).List(), "company")
	}
	for query, want := range map[string][]string{
		"": {"Migros"}, "?include_archived=true": {"Migros", "Coop"}, "?include_archived=true&q=logis": {"Coop"},
		"?status=open": {"Migros"}, "?status=nichts": {}, "?status=&q=": {"Migros"},
		"?include_archived=yes": {"Migros", "Coop"}, "?include_archived=0": {"Migros"},
	} {
		if got := companies(query); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", query, got, want)
		}
	}
	me.Get("/api/applications?include_archived=vielleicht").Want(422)
}

// The search is over company, position and location, with str.casefold.
func TestSearchFoldsCase(t *testing.T) {
	w, me := signedIn(t)
	w.CreateApplication(w.Login(admin), "Bäckerei Strauss", map[string]any{"location": "Gießen"})
	for _, q := range []string{"BÄCKEREI", "GIESSEN", "gieß"} {
		if found := me.Get("/api/applications?q=" + url.QueryEscape(q)).Want(200).List(); len(found) != 1 {
			t.Errorf("%q: %v", q, found)
		}
	}
}

// Most recent activity first, applications without events last, equal ones as they are in the database. Python sorts
// the API's text, where a time with microseconds is before the same second without.
func TestListOrder(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	for _, c := range []struct{ company, at string }{
		{"Ohne 1", ""}, {"Alt", "2026-09-01T10:00:00Z"}, {"Gleich 1", "2026-10-01T10:00:00Z"},
		{"Bruchteil", "2026-10-01T10:00:00.500000Z"}, {"Gleich 2", "2026-10-01T10:00:00Z"}, {"Ohne 2", ""},
	} {
		app := w.CreateApplication(headers, c.company, nil)
		if c.at != "" {
			w.AddEvent(headers, app["id"], apitest.Event{OccurredAt: c.at})
		}
	}
	want := []string{"Gleich 1", "Gleich 2", "Bruchteil", "Alt", "Ohne 1", "Ohne 2"}
	if got := column(me.Get("/api/applications").Want(200).List(), "company"); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestUpdateApplication(t *testing.T) {
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	updated := me.Patch(appPath(app),
		map[string]any{"company": "Migros Aare", "contact_email": " Jobs@Migros.CH ", "position": nil}).Want(200).JSON()
	if updated["company"] != "Migros Aare" || updated["contact_email"] != "jobs@migros.ch" || updated["position"] != "" {
		t.Errorf("%v", updated)
	}
}

func TestApplicationFields(t *testing.T) {
	w, me := signedIn(t)
	long := func(n int) string { return strings.Repeat("ü", n) }
	app := me.Post("/api/applications", map[string]any{
		"company": "  Migros  ", "position": " Koch ", "location": long(200), "contact_name": "Frau Beispiel",
		"contact_email": " HR@Example.CH ", "contact_phone": long(50), "posting_url": long(500), "channel": "post",
		"notes": long(3000), "unknown": 1,
	}).Want(201).JSON()
	// Only company and contact_email are trimmed
	if app["company"] != "Migros" || app["position"] != " Koch " || app["contact_email"] != "hr@example.ch" ||
		app["channel"] != "post" || app["notes"] != long(3000) || app["archived"] != false {
		t.Errorf("%v", app)
	}
	if app := me.Post("/api/applications", map[string]any{"company": "Coop"}).Want(201).JSON(); app["channel"] != "email" {
		t.Errorf("%v", app)
	}
	for field, bad := range map[string][]any{
		"company": {nil, "", 5, long(201)}, "position": {nil, long(201), 5}, "location": {nil, long(201)},
		"contact_name": {nil, long(201)}, "contact_email": {nil, long(201)}, "contact_phone": {nil, long(51)},
		"posting_url": {nil, long(501)}, "channel": {nil, "fax"}, "notes": {nil},
	} {
		for _, value := range bad {
			body := map[string]any{"company": "Migros", field: value}
			if response := me.Post("/api/applications", body); response.Status != 422 {
				t.Errorf("%s = %.20v: %d", field, value, response.Status)
			} else if _, isList := response.Detail().([]any); !isList {
				t.Errorf("%s: %s", field, response.Body)
			}
		}
	}
	wantMessage(t, me.Post("/api/applications", map[string]any{"company": " "}), "Value error, Firma fehlt")
	wantMessage(t, me.Patch(appPath(app), map[string]any{"company": " "}), "Value error, Firma fehlt")
	me.Patch(appPath(app), map[string]any{"channel": "fax"}).Want(422)
	me.Patch(appPath(app), map[string]any{"position": long(201)}).Want(422)
	me.Post("/api/applications", nil).Want(422)
	// A null changes nothing
	before := me.Get(appPath(app)).Want(200).JSON()
	nulls := map[string]any{}
	for _, field := range []string{"company", "position", "location", "contact_name", "contact_email", "contact_phone",
		"posting_url", "channel", "notes", "archived"} {
		nulls[field] = nil
	}
	if after := me.Patch(appPath(app), nulls).Want(200).JSON(); !reflect.DeepEqual(after, before) {
		t.Errorf("%v\n%v", after, before)
	}
	// What is stored is as Python stores it
	var createdAt string
	var createdBy int
	var archived bool
	err := w.DB.QueryRow("SELECT CAST(created_at AS TEXT), created_by, archived FROM applications WHERE id = ?",
		app["id"]).Scan(&createdAt, &createdBy, &archived)
	if err != nil || len(createdAt) != len("2026-10-01 10:00:00.000000") || createdBy != 1 || archived {
		t.Errorf("%q %d %v %v", createdAt, createdBy, archived, err)
	}
}

func wantMessage(t *testing.T, r *apitest.Response, want string) {
	t.Helper()
	var body struct{ Detail []struct{ Msg string } }
	if r.Status != 422 || json.Unmarshal(r.Body, &body) != nil || len(body.Detail) != 1 || body.Detail[0].Msg != want {
		t.Errorf("got %d %s, want 422 %q", r.Status, r.Body, want)
	}
}

func TestNotThere(t *testing.T) {
	_, me := signedIn(t)
	wantRefusal(t, me.Get("/api/applications/99"), 404, "Bewerbung nicht gefunden")
	wantRefusal(t, me.Patch("/api/applications/99", map[string]any{}), 404, "Bewerbung nicht gefunden")
	wantRefusal(t, me.Delete("/api/applications/99"), 404, "Bewerbung nicht gefunden")
	wantRefusal(t, me.Patch("/api/events/99", map[string]any{}), 404, "Ereignis nicht gefunden")
	wantRefusal(t, me.Delete("/api/events/99"), 404, "Ereignis nicht gefunden")
	wantRefusal(t, me.Get("/api/attachments/99"), 404, "Datei nicht gefunden")
	me.Get("/api/applications/neu").Want(422)
}

// create_event's checks in Python's order: the form, the application, the date, the sizes; nothing is stored if any
// file is refused.
func TestCreateEventRefusalsInOrder(t *testing.T) {
	w, me := signedIn(t)
	limitUploads(t, 5)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	events := appPath(app) + "/events"
	form := func(kind, at string) url.Values { return url.Values{"type": {kind}, "occurred_at": {at}} }
	big := pdfFile("gross.pdf", "123456")

	for name, fields := range map[string]url.Values{
		"no type": {"occurred_at": {"gestern"}}, "no time": {"type": {"sent"}}, "empty time": form("sent", ""),
		"empty type": form("", "2026-10-01"), "unknown type": form("fax", "2026-10-01"),
	} {
		for _, files := range [][]apitest.File{nil, {big}} {
			// Also before an application that isn't there
			response := me.PostForm("/api/applications/99/events", fields, files...)
			if _, isList := response.Detail().([]any); response.Status != 422 || !isList {
				t.Errorf("%s: %d %s", name, response.Status, response.Body)
			}
		}
	}
	me.Post(events, map[string]any{"type": "sent", "occurred_at": "2026-10-01"}).Want(422)
	me.PostForm(events, form("sent", "2026-10-01"), apitest.File{Field: "type", Name: "x", Content: []byte("x")}).Want(422)
	text := url.Values{"type": {"sent"}, "occurred_at": {"2026-10-01"}, "files": {"kein Datei"}}
	me.PostForm(events, text).Want(422)

	wantRefusal(t, me.PostForm("/api/applications/99/events", form("sent", "gestern"), big), 404,
		"Bewerbung nicht gefunden")
	wantRefusal(t, me.PostForm(events, form("sent", "gestern"), big), 422, "Ungültiges Datum")
	wantRefusal(t, me.PostForm(events, form("sent", "2026-10-01"), pdfFile("klein.pdf", "12345"), big,
		pdfFile("auch.pdf", "123456")), 413, "gross.pdf ist grösser als 25 MB")
	wantNoFile(t, w, "migros")
	wantRows(t, w, "events", 0)
	wantRows(t, w, "attachments", 0)
}

func wantRows(t *testing.T, w *apitest.World, table string, want int) {
	t.Helper()
	var rows int
	if err := w.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&rows); err != nil || rows != want {
		t.Errorf("%s has %d rows, want %d (%v)", table, rows, want, err)
	}
}

// What a browser sends: of a field sent twice the last counts, an empty file input counts for none, a file without a
// name is "datei", and one without a type a stream of bytes.
func TestEventForm(t *testing.T) {
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	events := appPath(app) + "/events"
	fields := url.Values{"type": {"call", "sent"}, "occurred_at": {" 2026-10-01T23:30:00Z "}, "note": {"  Grüße \n"}}
	event := me.PostForm(events, fields, apitest.File{Name: ""}, apitest.File{Name: "", Content: []byte("ab")}).Want(201).JSON()
	attachments := list(event["attachments"])
	if event["type"] != "sent" || event["note"] != "Grüße" || len(attachments) != 1 {
		t.Fatalf("%v", event)
	}
	// The day of the file's name is the family's, not UTC's
	if got := attachments[0]; got["filename"] != "datei" || got["content_type"] != "application/octet-stream" ||
		got["path"] != "migros/2026-10-02_migros_datei" || got["size"] != 2.0 {
		t.Errorf("%v", got)
	}
	// The same without files, urlencoded
	event = me.PostForm(events, fields).Want(201).JSON()
	if event["note"] != "Grüße" || event["occurred_at"] != "2026-10-01T23:30:00Z" {
		t.Errorf("%v", event)
	}
}

func TestUpdateEventTime(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	path := "/api/events/" + apitest.ID(w.AddEvent(headers, app["id"], apitest.Event{Note: "Brief"}))
	got := me.Patch(path, map[string]any{"occurred_at": "2026-07-01T10:00"}).Want(200).JSON()
	if got["occurred_at"] != "2026-07-01T08:00:00Z" || got["note"] != "Brief" || got["type"] != "sent" {
		t.Errorf("%v", got)
	}
	nulls := map[string]any{"type": nil, "occurred_at": nil, "note": nil}
	if after := me.Patch(path, nulls).Want(200).JSON(); !reflect.DeepEqual(after, got) {
		t.Errorf("%v", after)
	}
	for _, body := range []map[string]any{{"occurred_at": "gestern"}, {"occurred_at": 5}, {"type": "fax"}, {"note": 5}} {
		// Also of an event that isn't there: the body is checked first
		me.Patch("/api/events/99", body).Want(422)
	}
}

func TestDashboardCountsAndDue(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	migros := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, migros["id"], apitest.Event{OccurredAt: ago(20)})
	coop := w.CreateApplication(headers, "Coop", nil)
	w.AddEvent(headers, coop["id"], apitest.Event{OccurredAt: ago(2)})
	dashboard := me.Get("/api/dashboard").Want(200).JSON()
	counts := dashboard["counts"].(map[string]any)
	if counts["open"] != 2.0 || counts["draft"] != 0.0 || len(counts) != 6 {
		t.Errorf("%v", counts)
	}
	due := list(dashboard["due"])
	if got := column(due, "company"); !slices.Equal(got, []string{"Migros"}) || due[0]["days_since_last"].(float64) < 19 {
		t.Errorf("%v", due)
	}
	if dashboard["inbox_count"] != 0.0 || dashboard["suggestion_count"] != 0.0 {
		t.Errorf("%v", dashboard)
	}
}

func TestSnooze(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	migros := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, migros["id"], apitest.Event{OccurredAt: ago(20)})
	due := func() int { return len(list(me.Get("/api/dashboard").Want(200).JSON()["due"])) }
	if before := me.Get(appPath(migros)).Want(200).JSON(); before["snoozed_until"] != nil || before["due"] != true || due() != 1 {
		t.Errorf("%v", before)
	}
	later := time.Now().AddDate(0, 0, 5).Format(time.DateOnly)
	snoozed := me.Patch(appPath(migros), map[string]any{"snoozed_until": later}).Want(200).JSON()
	if snoozed["snoozed_until"] != later || snoozed["due"] != false || due() != 0 {
		t.Errorf("%v", snoozed)
	}
	// Another change leaves it alone
	if other := me.Patch(appPath(migros), map[string]any{"notes": "x"}).Want(200).JSON(); other["snoozed_until"] != later {
		t.Errorf("%v", other)
	}
	me.Patch(appPath(migros), map[string]any{"snoozed_until": "bald"}).Want(422)
	if after := me.Patch(appPath(migros), map[string]any{"snoozed_until": nil}).Want(200).JSON(); after["snoozed_until"] != nil ||
		after["due"] != true || due() != 1 {
		t.Errorf("%v", after)
	}
}

func TestDashboardOrderAndCounts(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	for _, c := range []struct {
		company string
		days    int
	}{{"Zwanzig", 20}, {"Dreissig 1", 30}, {"Dreissig 2", 30}, {"Weg", 40}} {
		app := w.CreateApplication(headers, c.company, nil)
		w.AddEvent(headers, app["id"], apitest.Event{OccurredAt: ago(c.days)})
		if c.company == "Weg" {
			me.Patch(appPath(app), map[string]any{"archived": true}).Want(200)
		}
	}
	w.Exec(`INSERT INTO emails (message_id, from_addr, to_addrs, subject, body_text, received_at, dismissed, created_at)
		VALUES ('a', '', '', '', '', '2026-10-01 10:00:00.000000', 0, '2026-10-01 10:00:00.000000'),
		('b', '', '', '', '', '2026-10-01 10:00:00.000000', 1, '2026-10-01 10:00:00.000000')`)
	for _, status := range []string{"open", "declined"} {
		w.Exec(`INSERT INTO suggestions (url, url_key, company, position, location, note, status, decline_reason, source,
			created_at) VALUES ('u', 'u', '', '', '', '', ?, '', 'app', '2026-10-01 10:00:00.000000')`, status)
	}
	dashboard := me.Get("/api/dashboard").Want(200).JSON()
	want := []string{"Dreissig 1", "Dreissig 2", "Zwanzig"}
	if got := column(list(dashboard["due"]), "company"); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	if dashboard["inbox_count"] != 1.0 || dashboard["suggestion_count"] != 1.0 ||
		dashboard["counts"].(map[string]any)["open"] != 3.0 {
		t.Errorf("%v", dashboard)
	}
}

func TestDeleteApplicationRemovesFiles(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{Files: []apitest.File{pdfFile("cv.pdf", "x")}})
	me.Delete(appPath(app)).Want(204)
	me.Get(appPath(app)).Want(404)
	wantNoFile(t, w, list(event["attachments"])[0]["path"])
	wantRows(t, w, "events", 0)
	wantRows(t, w, "attachments", 0)
}

// withMail puts a mail of the application into the database and its files, and its event, as inbound.py does.
func withMail(t *testing.T, w *apitest.World, applicationID any) (paths []string) {
	t.Helper()
	paths = []string{"migros/2026-10-01_migros_mail.eml", "migros/2026-10-01_migros_Zusage.pdf"}
	if err := os.MkdirAll(filepath.Join(w.FilesDir, "migros"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if err := os.WriteFile(filepath.Join(w.FilesDir, path), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const at = "2026-10-01 10:00:00.000000"
	w.Exec(`INSERT INTO emails (id, message_id, from_addr, to_addrs, subject, body_text, received_at, raw_path,
		application_id, dismissed, created_at) VALUES (7, '<1@example.ch>', 'jobs@migros.ch', 'b@example.ch', 'Zusage',
		'Hallo', ?, ?, ?, 0, ?)`, at, paths[0], applicationID, at)
	w.Exec(`INSERT INTO attachments (email_id, filename, path, content_type, size, created_at)
		VALUES (7, 'Zusage.pdf', ?, 'application/pdf', 1, ?)`, paths[1], at)
	w.Exec(`INSERT INTO events (application_id, occurred_at, type, note, email_id, created_at)
		VALUES (?, ?, 'mail_received', 'Zusage', 7, ?)`, applicationID, at, at)
	return paths
}

func TestEventOfAMail(t *testing.T) {
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	paths := withMail(t, w, app["id"])
	event := list(me.Get(appPath(app)).Want(200).JSON()["events"])[0]
	mail := event["email"].(map[string]any)
	attachment := list(mail["attachments"])[0]
	want := map[string]any{"id": 7.0, "message_id": "<1@example.ch>", "from_addr": "jobs@migros.ch",
		"to_addrs": "b@example.ch", "subject": "Zusage", "body_text": "Hallo", "received_at": "2026-10-01T10:00:00Z",
		"application_id": app["id"], "parse_error": nil, "attachments": mail["attachments"]}
	if !reflect.DeepEqual(mail, want) || attachment["path"] != paths[1] || event["created_by_name"] != nil ||
		len(list(event["attachments"])) != 0 {
		t.Errorf("%v", event)
	}
}

func TestDeleteApplicationRemovesItsMailsFiles(t *testing.T) {
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	paths := withMail(t, w, app["id"])
	me.Delete(appPath(app)).Want(204)
	for _, path := range paths {
		wantNoFile(t, w, path)
	}
	for _, table := range []string{"emails", "events", "attachments"} {
		wantRows(t, w, table, 0)
	}
}

// If the rows can't be deleted, their files stay.
func TestFilesGoAfterTheRows(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{Files: []apitest.File{pdfFile("cv.pdf", "x")}})
	attachment := list(event["attachments"])[0]
	document := uploaded(t, me, upload{category: "cv", name: "cv.pdf", contentType: "application/pdf", content: []byte("y")})
	paths := []string{"/api/attachments/" + apitest.ID(attachment), "/api/events/" + apitest.ID(event), appPath(app),
		"/api/documents/" + apitest.ID(document)}
	for _, table := range []string{"attachments", "documents"} {
		w.Exec("CREATE TRIGGER keep_" + table + " BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(ABORT, 'no'); END")
	}
	for _, path := range paths {
		me.Delete(path).Want(500)
	}
	if got := me.Get(paths[0]).Want(200).Body; string(got) != "x" {
		t.Errorf("the attachment is %q", got)
	}
	if got := me.Get(paths[3] + "/file").Want(200).Body; string(got) != "y" {
		t.Errorf("the document is %q", got)
	}
}

// removed adds Sohn with an application and an event, and deletes him as an admin does: first the hub, then here.
func removed(t *testing.T) (w *apitest.World, me *apitest.Client, app map[string]any) {
	t.Helper()
	w, me = signedIn(t)
	w.CreateUser("Sohn", false, nil)
	son := w.Login("Sohn")
	app = w.CreateApplication(son, "Migros", nil)
	w.AddEvent(son, app["id"], apitest.Event{})
	var id string
	for _, user := range me.Get("/api/users").Want(200).List() {
		if user["name"] == "Sohn" {
			id = apitest.ID(user)
		}
	}
	// Only someone the family hub no longer lists is deleted here
	w.RemoveFromHub("Sohn")
	me.Get("/api/users").Want(200)
	me.Delete("/api/users/" + id).Want(204)
	return w, me, app
}

func TestDeletingUserKeepsTheirEvents(t *testing.T) {
	_, me, app := removed(t)
	detail := me.Get(appPath(app)).Want(200).JSON()
	events := list(detail["events"])
	if name, there := detail["created_by_name"]; !there || name != nil || len(events) != 1 {
		t.Fatalf("%v", detail)
	}
	if name, there := events[0]["created_by_name"]; !there || name != nil {
		t.Errorf("%v", events[0])
	}
}

func TestClosingKindAndReasonInListAndDetail(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, app["id"], apitest.Event{})
	w.AddEvent(headers, app["id"], apitest.Event{Type: "position_filled", OccurredAt: "2026-10-05T10:00:00+02:00",
		Note: "Stelle seit Juli besetzt"})
	wantClosed := func(item map[string]any) {
		t.Helper()
		if item["closed_by"] != "position_filled" || item["closed_note"] != "Stelle seit Juli besetzt" {
			t.Errorf("%v", item)
		}
	}
	detail := me.Get(appPath(app)).Want(200).JSON()
	if detail["status"] != "closed_rejection" {
		t.Errorf("%v", detail["status"])
	}
	wantClosed(detail)
	wantClosed(me.Get("/api/applications").Want(200).List()[0])
	counts := me.Get("/api/dashboard").Want(200).JSON()["counts"].(map[string]any)
	if counts["closed_rejection"] != 1.0 {
		t.Errorf("%v", counts)
	}
}

func TestOpenApplicationHasNoClosingKind(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Coop", nil)
	w.AddEvent(headers, app["id"], apitest.Event{})
	detail := me.Get(appPath(app)).Want(200).JSON()
	if detail["closed_by"] != nil || detail["closed_note"] != nil {
		t.Errorf("%v", detail)
	}
}

func TestAnOldRejectionCanBeTurnedIntoAnotherKind(t *testing.T) {
	w, me := signedIn(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	event := w.AddEvent(headers, app["id"], apitest.Event{Type: "rejection"})
	me.Patch("/api/events/"+apitest.ID(event), map[string]any{"type": "no_position", "note": "Kein Lehrbetrieb"}).Want(200)
	detail := me.Get(appPath(app)).Want(200).JSON()
	if detail["closed_by"] != "no_position" || detail["closed_note"] != "Kein Lehrbetrieb" {
		t.Errorf("%v", detail)
	}
}
