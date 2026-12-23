package api_test

// tests/test_settings.py.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

func TestSettingsDefaultsAndAdminUpdate(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	want := map[string]any{"followup_days": 10.0, "reminder_time": "07:00", "inbound_address": ""}
	if got := me.Get("/api/settings").Want(200).JSON(); !maps.Equal(got, want) {
		t.Errorf("defaults %v", got)
	}
	got := me.Patch("/api/settings", map[string]any{
		"followup_days": 7, "reminder_time": "18:30", "inbound_address": " Bewerbungen@Example.ch ",
	}).Want(200).JSON()
	want = map[string]any{"followup_days": 7.0, "reminder_time": "18:30", "inbound_address": "bewerbungen@example.ch"}
	if !maps.Equal(got, want) {
		t.Errorf("after the change %v", got)
	}
	// Null and left out stay; an empty address takes it away
	got = me.Patch("/api/settings", map[string]any{"followup_days": nil, "inbound_address": nil}).Want(200).JSON()
	if !maps.Equal(got, want) {
		t.Errorf("after nulls %v", got)
	}
	want["inbound_address"] = ""
	if got = me.Patch("/api/settings", map[string]any{"inbound_address": "  "}).Want(200).JSON(); !maps.Equal(got, want) {
		t.Errorf("after an empty address %v", got)
	}
}

func TestSettingsValidationAndPermissions(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	for _, body := range []map[string]any{
		{"followup_days": 0}, {"followup_days": 366}, {"reminder_time": "25:00"}, {"reminder_time": "7:00"},
		{"inbound_address": "keine-adresse"},
	} {
		me.Patch("/api/settings", body).Want(422)
	}
	w.CreateUser("Sohn", false, nil)
	son := w.Client(w.Login("Sohn"))
	son.Get("/api/settings").Want(200)
	wantRefusal(t, son.Patch("/api/settings", map[string]any{"followup_days": 5}), 403, "admins_only")
}

func integrations(t *testing.T, c *apitest.Client) (inbound, reminder map[string]any) {
	t.Helper()
	found := c.Get("/api/integrations").Want(200).JSON()
	return found["inbound"].(map[string]any), found["reminders"].(map[string]any)
}

func details(integration map[string]any) map[string]any {
	return integration["details"].(map[string]any)
}

func warned(integration map[string]any, part string) bool {
	return slices.ContainsFunc(integration["warnings"].([]any), func(w any) bool { return strings.Contains(w.(string), part) })
}

// configureResend is the environment with Resend set up, and this in the place of its API.
func configureResend(send reminders.Send) apitest.Option {
	return func(d *api.Deps) {
		d.Settings.ResendAPIKey, d.Settings.MailFrom = "re_test", "bewerbungen@example.ch"
		d.Reminders = &reminders.Service{Send: send}
	}
}

func TestAppStartsWithoutOptionalIntegrations(t *testing.T) {
	apitest.New(t).Client().Get("/health").Want(200)
}

func TestIntegrationsNotConfigured(t *testing.T) {
	w := apitest.New(t)
	inbound, reminder := integrations(t, w.Client(w.Login(admin)))
	if inbound["state"] != "not_configured" || reminder["state"] != "not_configured" || details(reminder)["next_run"] != nil {
		t.Errorf("%v %v", inbound, reminder)
	}
}

func TestInboundIntegrationStates(t *testing.T) {
	w := apitest.New(t, apitest.WithInbound)
	me := w.Client(w.Login(admin))
	state := func() map[string]any {
		inbound, _ := integrations(t, me)
		return inbound
	}
	if got := state(); got["state"] != "waiting" {
		t.Errorf("%v", got)
	}
	w.PostMail([]byte(apitest.BrokenMail), "")
	if got := state(); got["state"] != "error" || got["details"].(map[string]any)["last_error"] == nil {
		t.Errorf("%v", got)
	}
	w.PostMail(apitest.BuildMail(apitest.Mail{}), "")
	if got := state(); got["state"] != "ok" || details(got)["last_received_at"] == nil {
		t.Errorf("%v", got)
	}
}

func TestReminderIntegrationStates(t *testing.T) {
	failing := func(context.Context, string, []string, string, string, string) error {
		return errors.New("Resend 401: bad key")
	}
	w := apitest.New(t, configureResend(failing))
	me := w.Client(w.Login(admin))
	_, reminder := integrations(t, me)
	if reminder["state"] != "ok" || details(reminder)["mail_from"] != "bewerbungen@example.ch" ||
		details(reminder)["next_run"] == nil || !warned(reminder, "APP_URL") || !warned(reminder, "Niemand") {
		t.Errorf("%v", reminder)
	}
	me.Patch("/api/me", map[string]any{"email": "papa@example.ch", "wants_reminders": true}).Want(200)
	answer := me.Post("/api/integrations/reminders/test", nil).Want(502)
	if detail := answer.Detail(); detail != "Versand fehlgeschlagen: Resend 401: bad key" {
		t.Errorf("%v", detail)
	}
	_, reminder = integrations(t, me)
	if reminder["state"] != "error" || details(reminder)["last_error"] != "Resend 401: bad key" ||
		!slices.Equal(details(reminder)["recipients"].([]any), []any{"papa@example.ch"}) {
		t.Errorf("%v", reminder)
	}
}

func TestTestReminder(t *testing.T) {
	var sent [][]string
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	wantRefusal(t, me.Post("/api/integrations/reminders/test", nil), 400,
		"Erinnerungen sind nicht konfiguriert (RESEND_API_KEY und MAIL_FROM fehlen)")
	w.Restart(configureResend(func(_ context.Context, _ string, to []string, _, _, _ string) error {
		sent = append(sent, to)
		return nil
	}))
	wantRefusal(t, me.Post("/api/integrations/reminders/test", nil), 400, "Bitte zuerst eine E-Mail-Adresse speichern")
	me.Patch("/api/me", map[string]any{"email": "papa@example.ch"}).Want(200)
	me.Post("/api/integrations/reminders/test", nil).Want(204)
	if len(sent) != 1 || !slices.Equal(sent[0], []string{"papa@example.ch"}) {
		t.Errorf("sent to %v", sent)
	}
}

func export(t *testing.T, c *apitest.Client) *zip.Reader {
	t.Helper()
	body := c.Get("/api/export").Want(200).Body
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

func entryNames(archive *zip.Reader) []string {
	var out []string
	for _, file := range archive.File {
		out = append(out, file.Name)
	}
	return out
}

func entry(t *testing.T, archive *zip.Reader, name string) []byte {
	t.Helper()
	file, err := archive.Open(name)
	if err != nil {
		t.Fatalf("%s: %v in %v", name, err, entryNames(archive))
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func readCSV(t *testing.T, archive *zip.Reader, name string) [][]string {
	t.Helper()
	raw, found := bytes.CutPrefix(entry(t, archive, name), []byte("\ufeff"))
	if !found {
		t.Fatalf("%s needs a BOM so Excel reads it as UTF-8", name)
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.Comma, reader.FieldsPerRecord = ';', -1
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// byHeader is dict(zip(header, row)).
func byHeader(header, row []string) map[string]string {
	out := map[string]string{}
	for i, name := range header {
		out[name] = row[i]
	}
	return out
}

var fiveTables = []string{"users.csv", "applications.csv", "events.csv", "emails.csv", "attachments.csv"}

func TestExportZip(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, apitest.ID(app), apitest.Event{Files: []apitest.File{{Name: "cv.pdf", ContentType: "application/pdf", Content: []byte("x")}}})
	archive := export(t, w.Client(headers))
	names := entryNames(archive)
	for _, name := range fiveTables {
		if !slices.Contains(names, name) {
			t.Errorf("%s is not in %v", name, names)
		}
	}
	if !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "files/migros/") }) {
		t.Errorf("no file in %v", names)
	}
	users := string(entry(t, archive, "users.csv"))
	if !strings.Contains(users, "Admin") || strings.Contains(users, "pin_hash") {
		t.Errorf("%q", users)
	}
}

func TestExportIsExcelFriendly(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	w.CreateApplication(headers, "Bäckerei Zürich", nil)
	archive := export(t, w.Client(headers))
	for _, name := range fiveTables {
		if rows := readCSV(t, archive, name); len(rows[0]) <= 1 {
			t.Errorf("%s must be split on semicolons", name)
		}
	}
	if !slices.ContainsFunc(readCSV(t, archive, "applications.csv"), func(row []string) bool {
		return slices.Contains(row, "Bäckerei Zürich")
	}) {
		t.Error("the company is missing")
	}
}

func TestExportOverviewOneRowPerApplication(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	migros := w.CreateApplication(headers, "Migros", map[string]any{"position": "Lehrstelle Informatiker"})
	w.AddEvent(headers, apitest.ID(migros), apitest.Event{Type: "sent", OccurredAt: "2026-09-01T10:00:00+02:00"})
	w.AddEvent(headers, apitest.ID(migros), apitest.Event{Type: "interview", OccurredAt: "2026-09-20T14:30:00+02:00"})
	w.CreateApplication(headers, "Coop", nil)
	rows := readCSV(t, export(t, w.Client(headers)), "uebersicht.csv")
	byCompany := map[string]map[string]string{}
	for _, row := range rows[1:] {
		found := byHeader(rows[0], row)
		byCompany[found["Firma"]] = found
	}
	if len(byCompany) != 2 {
		t.Fatalf("%v", byCompany)
	}
	for name, want := range map[string]string{
		"Stelle": "Lehrstelle Informatiker", "Status": "In Kontakt", "Beworben am": "01.09.2026",
		"Letztes Ereignis": "Vorstellungsgespräch", "Letzter Kontakt": "20.09.2026", "Nachfassen ab": "30.09.2026",
		"Ereignisse": "2",
	} {
		if got := byCompany["Migros"][name]; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if coop := byCompany["Coop"]; coop["Status"] != "Entwurf" || coop["Beworben am"] != "" {
		t.Errorf("%v", coop)
	}
}

func TestExportTimelineReadable(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	migros := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, apitest.ID(migros), apitest.Event{Type: "followed_up", OccurredAt: "2026-09-10T09:15:00+02:00",
		Note: "Telefonisch", Files: []apitest.File{{Name: "brief.pdf", ContentType: "application/pdf", Content: []byte("x")}}})
	rows := readCSV(t, export(t, w.Client(headers)), "zeitleiste.csv")
	row := byHeader(rows[0], rows[1])
	want := map[string]string{"Datum": "10.09.2026 09:15", "Firma": "Migros", "Ereignis": "Nachgefragt",
		"Notiz": "Telefonisch", "Erfasst von": "Admin", "Anhänge": "brief.pdf"}
	for name, value := range want {
		if row[name] != value {
			t.Errorf("%s: %q, want %q", name, row[name], value)
		}
	}
}

func TestExportSuggestions(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	s := me.Post("/api/suggestions", map[string]any{
		"url": "https://yousty.ch/1", "company": "Bäckerei Zürich", "deadline": "2026-11-01",
	}).Want(201).JSON()
	me.Post("/api/suggestions/"+apitest.ID(s)+"/decline", map[string]any{"reason": "zu früh"}).Want(200)
	archive := export(t, me)
	rows := readCSV(t, archive, "vorschlaege.csv")
	row := byHeader(rows[0], rows[1])
	for name, value := range map[string]string{"Status": "Nicht interessiert", "Firma": "Bäckerei Zürich",
		"Frist": "01.11.2026", "Link": "https://yousty.ch/1", "Vorgeschlagen von": "Admin", "Grund": "zu früh"} {
		if row[name] != value {
			t.Errorf("%s: %q, want %q", name, row[name], value)
		}
	}
	if header := readCSV(t, archive, "suggestions.csv")[0]; !slices.Contains(header, "url_key") {
		t.Errorf("%v", header)
	}
}

func TestInboundWarnsAboutUsersWithoutAnAddress(t *testing.T) {
	w := apitest.New(t, apitest.WithInbound)
	me := w.Client(w.Login(admin))
	w.CreateUser("Sohn", false, nil)
	w.CreateUser("Mama", false, map[string]any{"email": "mama@example.ch"})
	inbound, _ := integrations(t, me)
	if !warned(inbound, "Admin, Sohn") || warned(inbound, "Mama") {
		t.Errorf("%v", inbound["warnings"])
	}
}

func TestExportDocuments(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	me.PostForm("/api/documents", map[string][]string{"category": {"report"}, "title": {"Zeugnis Sommer"},
		"issued_on": {"2026-07-01"}}, apitest.File{Field: "file", Name: "z.pdf", ContentType: "application/pdf",
		Content: bytes.Repeat([]byte("%PDF-1.4 x"), 200)}).Want(201)
	archive := export(t, me)
	rows := readCSV(t, archive, "unterlagen.csv")
	row := byHeader(rows[0], rows[1])
	for name, value := range map[string]string{"Kategorie": "Zeugnis", "Titel": "Zeugnis Sommer", "Datum": "01.07.2026",
		"Datei": "z.pdf", "Grösse (KB)": "2", "Im Dossier": "Ja", "Veraltet": "Nein", "Hochgeladen von": "Admin",
		"Pfad": "files/_unterlagen/zeugnis/2026-07-01_zeugnis_Zeugnis-Sommer.pdf"} {
		if row[name] != value {
			t.Errorf("%s: %q, want %q", name, row[name], value)
		}
	}
	if !slices.Contains(entryNames(archive), row["Pfad"]) {
		t.Errorf("%q is not in %v", row["Pfad"], entryNames(archive))
	}
	if header := readCSV(t, archive, "documents.csv")[0]; !slices.Contains(header, "in_dossier") {
		t.Errorf("%v", header)
	}
}

func TestExportOverviewNamesTheKindOfRejectionAndItsReason(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	app := w.CreateApplication(headers, "Migros", nil)
	w.AddEvent(headers, apitest.ID(app), apitest.Event{Type: "no_position", Note: "Bilden 2027 nicht aus"})
	archive := export(t, w.Client(headers))
	rows := readCSV(t, archive, "uebersicht.csv")
	row := byHeader(rows[0], rows[1])
	if row["Status"] != "Keine Lehrstelle" || row["Grund"] != "Bilden 2027 nicht aus" {
		t.Errorf("%v", row)
	}
	timeline := readCSV(t, archive, "zeitleiste.csv")
	if got := byHeader(timeline[0], timeline[1])["Ereignis"]; got != "Keine Lehrstelle angeboten" {
		t.Errorf("%q", got)
	}
}
