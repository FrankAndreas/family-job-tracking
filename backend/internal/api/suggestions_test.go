package api_test

// The routes of tests/test_suggestions.py and tests/test_pagetitle.py; the rules are in internal/suggestions and
// internal/pagetitle.

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/api"
	"github.com/frankandreas/family-job-tracking/backend/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend/internal/pagetitle"
	"github.com/frankandreas/family-job-tracking/backend/internal/pagetitle/fakeweb"
	"github.com/frankandreas/family-job-tracking/backend/internal/reminders"
)

const suggestions = "/api/suggestions"

func postSuggestion(c *apitest.Client, url string, fields map[string]any) map[string]any {
	body := map[string]any{"url": url}
	for name, value := range fields {
		body[name] = value
	}
	return c.Post(suggestions, body).Want(201).JSON()
}

func suggestionPath(s map[string]any) string { return suggestions + "/" + apitest.ID(s) }

func TestSuggestionsNeedLogin(t *testing.T) {
	apitest.New(t).Client().Get(suggestions).Want(401)
}

func TestCreateAndList(t *testing.T) {
	_, me := signedIn(t)
	created := postSuggestion(me, " https://yousty.ch/lehrstellen/1 ",
		map[string]any{"company": "Migros", "deadline": "2026-11-01", "note": "nah"})
	for key, want := range map[string]any{
		"url": "https://yousty.ch/lehrstellen/1", "status": "open", "source": "app", "created_by_name": "Admin",
		"deadline": "2026-11-01", "company": "Migros", "position": "", "location": "", "note": "nah",
		"decline_reason": "", "decided_at": nil, "decided_by_name": nil, "application": nil,
	} {
		if created[key] != want {
			t.Errorf("%s: %v, want %v", key, created[key], want)
		}
	}
	later := postSuggestion(me, "https://jobs.ch/2", nil)
	if listed := me.Get(suggestions).Want(200).List(); listed[0]["id"] != later["id"] || listed[1]["id"] != created["id"] {
		t.Errorf("not newest first: %v", listed)
	}
}

func TestCreateRefusesOtherLinks(t *testing.T) {
	w, me := signedIn(t)
	for _, url := range []string{"www.yousty.ch/x", "ftp://yousty.ch/x", "javascript:alert(1)", "",
		"https://" + strings.Repeat("a", 500), "https://", "http://a", "   https://   "} {
		me.Post(suggestions, map[string]any{"url": url}).Want(422)
	}
	for _, body := range []map[string]any{{}, {"url": nil}, {"url": "https://a.ch", "company": nil},
		{"url": "https://a.ch", "note": nil}, {"url": "https://a.ch", "deadline": ""},
		{"url": "https://a.ch", "deadline": "2026-02-30"}, {"url": "https://a.ch", "deadline": "0000-01-01"},
		{"url": "https://a.ch", "location": strings.Repeat("x", 201)}} {
		me.Post(suggestions, body).Want(422)
	}
	wantRows(t, w, "suggestions", 0)
	detail := me.Post(suggestions, map[string]any{"url": "www.yousty.ch/x"}).Want(422).Detail().([]any)[0].(map[string]any)
	if detail["msg"] != "Value error, Der Link muss mit http:// oder https:// beginnen" {
		t.Errorf("%v", detail)
	}
}

func TestPatchAndClearDeadline(t *testing.T) {
	_, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", map[string]any{"deadline": "2026-11-01", "note": "nah"})
	after := me.Patch(suggestionPath(s), map[string]any{"company": "Coop", "deadline": nil}).Want(200).JSON()
	if after["company"] != "Coop" || after["deadline"] != nil || after["note"] != "nah" {
		t.Errorf("%v", after)
	}
	me.Patch(suggestionPath(s), map[string]any{"deadline": "2026-12-01"}).Want(200)
	// Only the deadline is cleared by null, and what is left out stays
	after = me.Patch(suggestionPath(s), map[string]any{"url": nil, "company": nil, "position": nil, "location": nil,
		"note": nil}).Want(200).JSON()
	if after["company"] != "Coop" || after["deadline"] != "2026-12-01" || after["note"] != "nah" || after["url"] != s["url"] {
		t.Errorf("%v", after)
	}
	me.Patch(suggestionPath(s), map[string]any{"url": ""}).Want(422)
}

func urlKey(t *testing.T, w *apitest.World, s map[string]any) (key string) {
	t.Helper()
	if err := w.DB.QueryRow("SELECT url_key FROM suggestions WHERE id = ?", s["id"]).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestPatchUrlUpdatesDuplicateKey(t *testing.T) {
	w, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", nil)
	me.Patch(suggestionPath(s), map[string]any{"url": "https://www.jobs.ch/z/"}).Want(200)
	if got := urlKey(t, w, s); got != "https://jobs.ch/z" {
		t.Errorf("%q", got)
	}
	// The key always follows the link, also one that an older rule made
	w.Exec("UPDATE suggestions SET url_key = 'old'")
	me.Patch(suggestionPath(s), map[string]any{"note": "x"}).Want(200)
	if got := urlKey(t, w, s); got != "https://jobs.ch/z" {
		t.Errorf("%q", got)
	}
}

func TestDelete(t *testing.T) {
	_, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", nil)
	me.Delete(suggestionPath(s)).Want(204)
	if listed := me.Get(suggestions).Want(200).List(); len(listed) != 0 {
		t.Errorf("%v", listed)
	}
}

func TestApplyCreatesApplication(t *testing.T) {
	w, me := signedIn(t)
	sohn := w.CreateUser("Sohn", false, nil)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1",
		map[string]any{"company": "Migros", "position": "Informatiker", "location": "Bern", "note": "toll"})
	answer := w.Client(w.Login("Sohn")).Post(suggestionPath(s)+"/apply", map[string]any{}).Want(201).JSON()
	application := me.Get(fmt.Sprintf("/api/applications/%v", answer["application_id"])).Want(200).JSON()
	if application["company"] != "Migros" || application["position"] != "Informatiker" || application["location"] != "Bern" ||
		application["posting_url"] != s["url"] || application["notes"] != "toll" || application["channel"] != "email" ||
		application["created_by_name"] != "Sohn" || len(application["mail_tag"].(string)) != 4 {
		t.Errorf("%v", application)
	}
	after := me.Get(suggestions).Want(200).List()[0]
	if after["status"] != "applied" || after["decided_by_name"] != sohn["name"] || after["decided_at"] == nil ||
		after["application"].(map[string]any)["id"] != application["id"] {
		t.Errorf("%v", after)
	}
}

func TestApplyNeedsACompany(t *testing.T) {
	w, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", map[string]any{"position": " Koch ", "location": "Bern"})
	for _, body := range []map[string]any{{}, {"company": "  "}, {"company": nil}} {
		if detail := me.Post(suggestionPath(s)+"/apply", body).Want(422).Detail(); detail != "Firma fehlt" {
			t.Errorf("%v: %v", body, detail)
		}
	}
	wantRows(t, w, "applications", 0)
	me.Post(suggestionPath(s)+"/apply", map[string]any{"company": " Coop ", "location": ""}).Want(201)
	after := me.Get(suggestions).Want(200).List()[0]
	if after["company"] != "Coop" || after["position"] != "Koch" || after["location"] != "" {
		t.Errorf("%v", after)
	}
}

func TestApplyTwiceIs409AndCreatesOneApplication(t *testing.T) {
	w, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", map[string]any{"company": "Migros"})
	me.Post(suggestionPath(s)+"/apply", map[string]any{}).Want(201)
	if detail := me.Post(suggestionPath(s)+"/apply", map[string]any{}).Want(409).Detail(); detail != "Über diesen Vorschlag ist schon entschieden" {
		t.Errorf("%v", detail)
	}
	wantRows(t, w, "applications", 1)
}

func TestDeclineAndReopen(t *testing.T) {
	_, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", nil)
	declined := me.Post(suggestionPath(s)+"/decline", map[string]any{"reason": " zu weit "}).Want(200).JSON()
	if declined["status"] != "declined" || declined["decline_reason"] != "zu weit" || declined["decided_by_name"] != "Admin" {
		t.Errorf("%v", declined)
	}
	me.Post(suggestionPath(s)+"/decline", map[string]any{}).Want(409)
	reopened := me.Post(suggestionPath(s)+"/reopen", nil).Want(200).JSON()
	if reopened["status"] != "open" || reopened["decline_reason"] != "" || reopened["decided_by_name"] != nil ||
		reopened["decided_at"] != nil {
		t.Errorf("%v", reopened)
	}
	if detail := me.Post(suggestionPath(s)+"/reopen", nil).Want(409).Detail(); detail != "Der Vorschlag ist schon offen" {
		t.Errorf("%v", detail)
	}
	me.Post(suggestionPath(s)+"/decline", map[string]any{"reason": nil}).Want(422)
}

func TestReopenKeepsTheApplication(t *testing.T) {
	w, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", map[string]any{"company": "Migros"})
	me.Post(suggestionPath(s)+"/apply", map[string]any{}).Want(201)
	if reopened := me.Post(suggestionPath(s)+"/reopen", nil).Want(200).JSON(); reopened["application"] != nil {
		t.Errorf("%v", reopened)
	}
	wantRows(t, w, "applications", 1)
}

func TestDeletedApplicationLeavesTheSuggestionApplied(t *testing.T) {
	_, me := signedIn(t)
	s := postSuggestion(me, "https://yousty.ch/lehrstellen/1", map[string]any{"company": "Migros"})
	id := me.Post(suggestionPath(s)+"/apply", map[string]any{}).Want(201).JSON()["application_id"]
	me.Delete(fmt.Sprintf("/api/applications/%v", id)).Want(204)
	after := me.Get(suggestions).Want(200).List()[0]
	if after["status"] != "applied" || after["application"] != nil {
		t.Errorf("%v", after)
	}
}

func TestDeadlinePassed(t *testing.T) {
	_, me := signedIn(t)
	if s := postSuggestion(me, "https://yousty.ch/1", map[string]any{"deadline": "2020-01-01"}); s["deadline_passed"] != true {
		t.Errorf("%v", s)
	}
	if s := postSuggestion(me, "https://jobs.ch/2", map[string]any{"deadline": "2099-01-01"}); s["deadline_passed"] != false {
		t.Errorf("%v", s)
	}
}

func TestUnknownSuggestionIs404(t *testing.T) {
	_, me := signedIn(t)
	for _, answer := range []*apitest.Response{
		me.Post(suggestions+"/99/decline", map[string]any{}), me.Post(suggestions+"/99/apply", map[string]any{}),
		me.Post(suggestions+"/99/reopen", nil), me.Patch(suggestions+"/99", map[string]any{}), me.Delete(suggestions + "/99"),
	} {
		if detail := answer.Want(404).Detail(); detail != "Vorschlag nicht gefunden" {
			t.Errorf("%v", detail)
		}
	}
}

func TestDashboardCountsOpenSuggestions(t *testing.T) {
	_, me := signedIn(t)
	postSuggestion(me, "https://jobs.ch/1", nil)
	declined := postSuggestion(me, "https://jobs.ch/2", nil)
	me.Post(suggestionPath(declined)+"/decline", map[string]any{}).Want(200)
	if got := me.Get("/api/dashboard").Want(200).JSON()["suggestion_count"]; got != float64(1) {
		t.Errorf("%v", got)
	}
}

// Of the open ones, those whose deadline is today or within the next seven days, as in the reminder.
func TestDashboardCountsDeadlinesSoon(t *testing.T) {
	w := apitest.New(t, func(d *api.Deps) {
		d.Now = func() time.Time { return time.Date(2026, 10, 15, 22, 30, 0, 0, time.UTC) } // the 16th at home
	})
	me := w.Client(w.Login(admin))
	for i, deadline := range []any{nil, "2026-10-15", "2026-10-16", "2026-10-23", "2026-10-24"} {
		postSuggestion(me, fmt.Sprintf("https://jobs.ch/%d", i), map[string]any{"deadline": deadline})
	}
	declined := postSuggestion(me, "https://jobs.ch/declined", map[string]any{"deadline": "2026-10-20"})
	me.Post(suggestionPath(declined)+"/decline", map[string]any{}).Want(200)
	if got := me.Get("/api/dashboard").Want(200).JSON(); got["suggestion_count"] != 5.0 || got["deadline_soon_count"] != 2.0 {
		t.Errorf("%v of %v", got["deadline_soon_count"], got["suggestion_count"])
	}
}

// withWeb is a signed-in world whose titles come from a fake web.
func withWeb(t *testing.T) (*apitest.World, *apitest.Client, *fakeweb.Web) {
	t.Helper()
	web := fakeweb.New(t)
	w := apitest.New(t, func(d *api.Deps) { d.Titles = web.Fetcher() })
	return w, w.Client(w.Login(admin)), web
}

const check = suggestions + "/check"

func duplicates(answer map[string]any) []string {
	found := []string{}
	for _, d := range list(answer["duplicates"]) {
		found = append(found, fmt.Sprint(d["kind"], " ", d["label"]))
	}
	return found
}

func TestCheckEndpoint(t *testing.T) {
	w, me, web := withWeb(t)
	web.Pages[[2]string{"yousty.ch", "/a"}] = fakeweb.Page{Status: 200, ContentType: "text/html", Body: []byte("<title>Informatiker EFZ</title>")}
	w.CreateApplication(w.Login(admin), "Migros", map[string]any{"posting_url": "https://www.yousty.ch/a/"})
	answer := me.Post(check, map[string]any{"url": "https://yousty.ch/a"}).Want(200).JSON()
	if answer["title"] != "Informatiker EFZ" || !slices.Equal(duplicates(answer), []string{"application Migros"}) {
		t.Errorf("%v", answer)
	}
	found := list(answer["duplicates"])[0]
	if _, status := found["status"]; status || len(found) != 4 {
		t.Errorf("an application has no status: %v", found)
	}
	postSuggestion(me, "https://yousty.ch/a?utm_source=x", nil)
	answer = me.Post(check, map[string]any{"url": "https://yousty.ch/a"}).Want(200).JSON()
	if !slices.Equal(duplicates(answer), []string{"suggestion yousty.ch", "application Migros"}) ||
		list(answer["duplicates"])[0]["status"] != "open" {
		t.Errorf("%v", answer)
	}
}

func TestCheckEndpointRefusesNonLinks(t *testing.T) {
	_, me := signedIn(t)
	me.Post(check, map[string]any{"url": "yousty.ch"}).Want(422)
}

// Without a title and without duplicates the answer is still whole.
func TestCheckWithoutATitle(t *testing.T) {
	_, me, _ := withWeb(t)
	answer := me.Post(check, map[string]any{"url": "https://yousty.ch/gone"}).Want(200).JSON()
	title, there := answer["title"]
	if !there || title != nil || len(list(answer["duplicates"])) != 0 {
		t.Errorf("%v", answer)
	}
}

func TestCheckHoldsNoDatabaseConnectionWhileFetching(t *testing.T) {
	var w *apitest.World
	var seen []int
	w = apitest.New(t, func(d *api.Deps) {
		d.Titles = &pagetitle.Fetcher{Resolve: func(context.Context, string) ([]netip.Addr, error) {
			seen = append(seen, w.DB.Stats().InUse)
			return nil, nil
		}}
	})
	w.Client(w.Login(admin)).Post(check, map[string]any{"url": "https://yousty.ch/a"}).Want(200)
	if !slices.Equal(seen, []int{0}) {
		t.Errorf("%v", seen)
	}
}

// Where Python answers 500, because urlsplit raises, the link counts as text here.
func TestLinksPythonCannotSplit(t *testing.T) {
	w, me := signedIn(t)
	w.CreateApplication(w.Login(admin), "Coop", map[string]any{"posting_url": "https://[abc"})
	s := postSuggestion(me, "https://[abc", nil)
	me.Patch(suggestionPath(s), map[string]any{"note": "x"}).Want(200)
	answer := me.Post(check, map[string]any{"url": "https://[ABC"}).Want(200).JSON()
	if !slices.Equal(duplicates(answer), []string{"suggestion https://[abc", "application Coop"}) {
		t.Errorf("%v", answer)
	}
}

const suggestionAddress = "bewerbungen+vorschlag@example.ch"

// papa is a world that takes mails, with a parent who may send suggestions in.
func papa(t *testing.T) (*apitest.World, *apitest.Client) {
	t.Helper()
	w, _, me := mailWorld(t)
	w.CreateUser("Papa", false, map[string]any{"email": "papa@example.ch"})
	return w, me
}

func TestMailFromAUserCreatesSuggestions(t *testing.T) {
	w, _ := papa(t)
	raw := apitest.BuildMail(apitest.Mail{Sender: "Papa <papa@example.ch>", To: suggestionAddress, Auth: apitest.Proved,
		Subject: "Fwd: Lehrstelle Informatiker EFZ", Body: "Schau mal https://www.yousty.ch/x?utm_source=share"})
	wantStatus(t, w.PostMail(raw, ""), "suggestions")
	wantRows(t, w, "suggestions", 1)
	got := text(t, w, `SELECT s.url || '|' || s.position || '|' || s.source || '|' || u.name
		FROM suggestions s JOIN users u ON u.id = s.created_by`)
	if got != "https://www.yousty.ch/x?utm_source=share|Lehrstelle Informatiker EFZ|mail|Papa" {
		t.Errorf("%q", got)
	}
	wantRows(t, w, "emails", 0)
	wantRows(t, w, "settings WHERE last_inbound_at IS NOT NULL AND last_inbound_error IS NULL", 1)
	if files := filesOfWorld(t, w); len(files) != 0 {
		t.Errorf("%v", files)
	}
}

func TestMailWithSeveralLinksAndDuplicates(t *testing.T) {
	w, me := papa(t)
	postSuggestion(me, "https://jobs.ch/1", nil)
	links := []string{}
	for i := range 12 {
		links = append(links, fmt.Sprintf("https://yousty.ch/%d", i))
	}
	raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: suggestionAddress, Auth: apitest.Proved, Subject: "Ideen",
		Body: "https://jobs.ch/1/ " + strings.Join(links, " ")})
	answer := w.PostMail(raw, "").Want(200).JSON()
	if ids := answer["suggestion_ids"].([]any); len(ids) != 9 { // 10 links read, the first is a duplicate
		t.Errorf("%v", ids)
	}
	// Several links: the subject says nothing about each
	wantRows(t, w, "suggestions WHERE source = 'mail' AND position = ''", 9)
	wantRows(t, w, "suggestions WHERE source = 'mail'", 9)
	// Every link known already: still a suggestion mail, with none new
	again := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: suggestionAddress, Auth: apitest.Proved, MessageID: "<2@x>",
		Body: "https://jobs.ch/1"})
	got := wantStatus(t, w.PostMail(again, ""), "suggestions")
	if ids, ok := got["suggestion_ids"].([]any); !ok || len(ids) != 0 {
		t.Errorf("%v", got)
	}
}

// A mail that brings nothing new is answered, once: also when it is delivered again, or was stored for an application.
func TestAMailWithKnownLinksIsAnswered(t *testing.T) {
	answers := make(chan reminders.Mail, 10)
	w := apitest.New(t, configureResend(func(_ context.Context, mail reminders.Mail) error {
		answers <- mail
		return nil
	}), apitest.WithInbound)
	me := w.Client(w.Login(admin))
	w.CreateUser("Papa", false, map[string]any{"email": "papa@example.ch"})
	postSuggestion(me, "https://jobs.ch/1", map[string]any{"company": "Migros"})
	send := func(id, from, auth, body, status string) {
		t.Helper()
		raw := apitest.BuildMail(apitest.Mail{Sender: from, To: suggestionAddress, Auth: auth, MessageID: id, Body: body})
		wantStatus(t, w.PostMail(raw, ""), status)
	}
	const papa = "papa@example.ch"
	send("<new@x>", papa, apitest.Proved, "https://jobs.ch/2 https://jobs.ch/1", "suggestions")
	send("<new@x>", papa, apitest.Proved, "https://jobs.ch/2 https://jobs.ch/1", "suggestions") // delivered again
	send("<forged@x>", papa, "", "https://jobs.ch/1", "stored")
	send("<stranger@x>", "fremd@spam.example", apitest.Proved, "https://jobs.ch/1", "stored")
	send("<known@x>", papa, apitest.Proved, "https://jobs.ch/1/", "suggestions")
	send("<known@x>", papa, apitest.Proved, "https://jobs.ch/1/", "suggestions")
	select {
	case mail := <-answers:
		if !slices.Equal(mail.To, []string{papa}) || !strings.Contains(mail.Text, "Migros: am ") || mail.Key == "" {
			t.Errorf("%+v", mail)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
	// The others would have come by now, one after the other
	time.Sleep(50 * time.Millisecond)
	if n := len(answers); n != 0 {
		t.Errorf("%d more, first %+v", n, <-answers)
	}
}

// The signature's link is none, so the subject names the position.
func TestMailWithASignature(t *testing.T) {
	w, _ := papa(t)
	raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: suggestionAddress, Auth: apitest.Proved, Subject: "Koch EFZ",
		Body: "https://yousty.ch/a\n\n-- \nPapa\nhttps://firma.ch/team"})
	wantStatus(t, w.PostMail(raw, ""), "suggestions")
	if got := text(t, w, "SELECT group_concat(url || '|' || position) FROM suggestions"); got != "https://yousty.ch/a|Koch EFZ" {
		t.Errorf("%q", got)
	}
}

func TestHtmlOnlyMailUsesTheLinksBehindTheText(t *testing.T) {
	w, _ := papa(t)
	raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: suggestionAddress, Auth: apitest.Proved, NoBody: true,
		HTML: `<p><a href="https://www.yousty.ch/lehrstelle/42">Lehrstelle ansehen</a></p>`})
	wantStatus(t, w.PostMail(raw, ""), "suggestions")
	if got := text(t, w, "SELECT url FROM suggestions"); got != "https://www.yousty.ch/lehrstelle/42" {
		t.Errorf("%q", got)
	}
}

func TestBccToTheSuggestionAddressCounts(t *testing.T) {
	w, _ := papa(t)
	raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: "sohn@example.ch", Auth: apitest.Proved, Body: "https://yousty.ch/a"})
	wantStatus(t, w.PostMail(raw, suggestionAddress), "suggestions")
}

// A mail to the suggestions and to an application is both, also when it is delivered once for each address.
func TestMailToTheSuggestionsAndAnApplication(t *testing.T) {
	const link = "Schau https://yousty.ch/a"
	for name, c := range map[string]struct {
		to        func(application string) string
		envelopes func(application string) []string
	}{
		"both in To":            {func(a string) string { return suggestionAddress + ", " + a }, func(a string) []string { return []string{suggestionAddress, a} }},
		"suggestions in BCC":    {func(a string) string { return a }, func(a string) []string { return []string{suggestionAddress, a} }},
		"suggestions BCC later": {func(a string) string { return a }, func(a string) []string { return []string{a, suggestionAddress} }},
	} {
		t.Run(name, func(t *testing.T) {
			w, me := papa(t)
			app := me.Post("/api/applications", map[string]any{"company": "Migros"}).Want(201).JSON()
			address := fmt.Sprintf("bewerbungen+%v@example.ch", app["mail_tag"])
			raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", To: c.to(address), Auth: apitest.Proved, Body: link})
			for _, envelope := range c.envelopes(address) {
				w.PostMail(raw, envelope).Want(200)
			}
			wantRows(t, w, "suggestions WHERE url = 'https://yousty.ch/a'", 1)
			wantRows(t, w, fmt.Sprintf("emails WHERE application_id = %v", app["id"]), 1)
			wantRows(t, w, "events", 1)
		})
	}
}

// Nothing is half done: without the mail there is no suggestion either.
func TestNoSuggestionWhenTheMailOfBothCannotBeStored(t *testing.T) {
	w, me := papa(t)
	app := me.Post("/api/applications", map[string]any{"company": "Migros"}).Want(201).JSON()
	failOn(w, "INSERT", "emails")
	raw := apitest.BuildMail(apitest.Mail{Sender: "papa@example.ch", Auth: apitest.Proved, Body: "https://yousty.ch/a",
		To: fmt.Sprintf("%s, bewerbungen+%v@example.ch", suggestionAddress, app["mail_tag"])})
	w.PostMail(raw, "").Want(500)
	wantRows(t, w, "suggestions", 0)
}

func TestOtherSuggestionMailsLandInTheInbox(t *testing.T) {
	for _, c := range [][2]string{{"fremd@spam.example", "https://yousty.ch/a"}, {"papa@example.ch", "Keine Links hier"}} {
		w, _ := papa(t)
		raw := apitest.BuildMail(apitest.Mail{Sender: c[0], To: suggestionAddress, Auth: apitest.Proved, Body: c[1]})
		if answer := wantStatus(t, w.PostMail(raw, ""), "stored"); answer["application_id"] != nil {
			t.Errorf("%v", answer)
		}
		wantRows(t, w, "suggestions", 0)
		wantRows(t, w, "emails", 1)
	}
}

func TestForgedSenderCreatesNoSuggestion(t *testing.T) {
	for _, auth := range []string{"", "mx.cloudflare.net; dkim=pass header.d=evil.example; dmarc=fail header.from=example.ch"} {
		w, _ := papa(t)
		raw := apitest.BuildMail(apitest.Mail{Sender: "Papa <papa@example.ch>", To: suggestionAddress, Auth: auth,
			Body: "https://yousty.ch/a"})
		wantStatus(t, w.PostMail(raw, ""), "stored")
		wantRows(t, w, "suggestions", 0)
		wantRows(t, w, "emails WHERE application_id IS NULL", 1)
	}
}

const htmlWithUnknownCharset = "From: hr@migros.ch\r\nTo: bewerbungen@example.ch\r\nSubject: Einladung\r\nMessage-ID: <odd@migros.ch>\r\n" +
	"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nGuten Tag\r\n" +
	"--b\r\nContent-Type: text/html; charset=x-bogus\r\n\r\n<p>Guten Tag</p>\r\n--b--\r\n"

func TestOddHtmlCharsetDoesNotMakeAnOrdinaryMailUnreadable(t *testing.T) {
	w, _, _ := mailWorld(t)
	wantStatus(t, w.PostMail([]byte(htmlWithUnknownCharset), ""), "stored")
	if got := text(t, w, "SELECT subject || '|' || COALESCE(parse_error, 'none') FROM emails"); got != "Einladung|none" {
		t.Errorf("%q", got)
	}
}
