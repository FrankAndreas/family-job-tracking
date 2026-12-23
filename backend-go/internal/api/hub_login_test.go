package api_test

// tests/test_hub_login.py: logging in through the family hub, and the people the hub gives the app. Invented people.

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/frankandreas/family-hub/go/hub"
	"github.com/frankandreas/family-hub/go/hub/fakehub"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

const admin = apitest.Admin

func me(w *apitest.World, headers ...apitest.Headers) *apitest.Response {
	w.T.Helper()
	return w.Client(headers...).Get("/api/me")
}

// names are the "name"s of a list of people.
func names(w *apitest.World, path string, headers apitest.Headers) []string {
	w.T.Helper()
	found := []string{}
	for _, u := range w.Client(headers).Get(path).Want(200).List() {
		found = append(found, u["name"].(string))
	}
	return found
}

// wantRefusal checks status and "detail".
func wantRefusal(t *testing.T, r *apitest.Response, status int, detail string) {
	t.Helper()
	if r.Status != status || r.Detail() != detail {
		t.Errorf("got %d %s, want %d %q", r.Status, r.Body, status, detail)
	}
}

// Logging in

func TestNoLogin401(t *testing.T) {
	w := apitest.New(t)
	response := me(w)
	wantRefusal(t, response, 401, "not_logged_in")
	if got := response.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate %q", got)
	}
}

func TestUnknownToken401(t *testing.T) {
	w := apitest.New(t)
	me(w, apitest.Bearer("tok-nobody")).Want(401)
}

func TestNoAccess403(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Max", "PARENT", fakehub.NoAccess())
	wantRefusal(t, me(w, apitest.Bearer(apitest.Token("Max"))), 403, "no_access")
}

func TestHubDown503(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Down(true)
	wantRefusal(t, me(w, apitest.Bearer(apitest.Token(admin))), 503, "hub_unavailable")
}

func TestNoHubLoginThroughTheTunnel(t *testing.T) {
	// Through the tunnel a hub token can only be a stolen home login: only Cloudflare Access's login counts there
	w := apitest.New(t)
	me(w, apitest.Bearer(apitest.Token(admin)), apitest.Headers{"Cf-Connecting-Ip": "203.0.113.7"}).Want(401)
}

func TestCookieLoginNeedsTheHeaderForChanges(t *testing.T) {
	w := apitest.New(t)
	browser := w.Client(apitest.Cookie(apitest.Token(admin)))
	if name := browser.Get("/api/me").Want(200).JSON()["name"]; name != admin {
		t.Errorf("name %v", name)
	}
	wantRefusal(t, browser.Post("/api/applications", map[string]any{"company": "Migros"}), 403, "csrf")
	browser.Post("/api/applications", map[string]any{"company": "Migros"},
		apitest.Headers{"X-Requested-With": "jobs"}).Want(201)
}

// From outside (through the Cloudflare tunnel) the Cloudflare Access login counts, passed on to the hub (2026-10-30)
var fromOutside = apitest.Headers{"Cf-Connecting-Ip": "203.0.113.7"}

func outside(name string, extra ...apitest.Headers) apitest.Headers {
	cloudflare := apitest.Headers{"Cf-Access-Jwt-Assertion": fakehub.CloudflareToken(name)}
	return fromOutside.With(append([]apitest.Headers{cloudflare}, extra...)...)
}

func TestCloudflareLoginFromOutside(t *testing.T) {
	w := apitest.New(t)
	if found := me(w, outside(admin)).Want(200).JSON(); found["name"] != admin {
		t.Errorf("%v", found)
	}
}

func TestChangesFromOutsideNeedTheHeader(t *testing.T) {
	w := apitest.New(t)
	refused := w.Client(outside(admin)).Post("/api/applications", map[string]any{"company": "Migros"})
	wantRefusal(t, refused, 403, "csrf")
	w.Client(outside(admin, apitest.Headers{"X-Requested-With": "jobs"})).
		Post("/api/applications", map[string]any{"company": "Migros"}).Want(201)
}

func TestUnknownToTheHubFromOutside(t *testing.T) {
	w := apitest.New(t)
	wantRefusal(t, me(w, outside("Nobody")), 403, "no_access")
}

func TestLogoutFromOutsideIsCloudflares(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("HUB_PUBLIC_URL", "https://home.local.example.ch")
	if got := w.Client(fromOutside).Get("/api/hub").Want(200).JSON()["logout_url"]; got != "/cdn-cgi/access/logout" {
		t.Errorf("%v", got)
	}
}

func TestHubLoginUrl(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("HUB_PUBLIC_URL", "https://home.local.example.ch")
	response := w.Client().Get("/api/hub").Want(200)
	want := `{"login_url":"https://home.local.example.ch","logout_url":"https://home.local.example.ch/logout"}`
	if got := strings.TrimSpace(string(response.Body)); got != want {
		t.Errorf("%s", got)
	}
}

func TestRemovedEndpoints(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	adminID := apitest.ID(me(w, headers).Want(200).JSON())
	client := w.Client()
	for _, r := range []*apitest.Response{
		client.Post("/api/token", map[string]any{"name": admin, "pin": "1234"}),
		client.Get("/api/users/public"),
		client.Post("/api/users", map[string]any{"name": "X", "pin": "1234"}, headers),
		client.Post("/api/me/pin", map[string]any{"current_pin": "1", "new_pin": "2"}, headers),
		client.Post("/api/users/"+adminID+"/pin", map[string]any{"pin": "9999"}, headers),
	} {
		if r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed {
			t.Errorf("got %d %s", r.Status, r.Body)
		}
	}
}

func TestOwnEmailAndReminders(t *testing.T) {
	w := apitest.New(t)
	client := w.Client(w.Login(admin))
	found := client.Patch("/api/me", map[string]any{"email": " Papa@Example.CH ", "wants_reminders": true}).Want(200).JSON()
	if found["email"] != "papa@example.ch" || found["wants_reminders"] != true {
		t.Errorf("%v", found)
	}
	found = client.Patch("/api/me", map[string]any{"email": ""}).Want(200).JSON()
	if email, sent := found["email"]; !sent || email != nil {
		t.Errorf("%v", found)
	}
	client.Patch("/api/me", map[string]any{"email": "keine-adresse"}).Want(422)
}

// The people from the hub: a parent there is admin here

func TestAdminFollowsTheHub(t *testing.T) {
	w := apitest.New(t)
	w.CreateUser("Mama", true, nil)
	w.Client(w.Login("Mama")).Get("/api/users").Want(200)
	w.Hub.SetRole("Mama", "CHILD")
	wantRefusal(t, w.Client(w.Login("Mama")).Get("/api/users"), 403, "admins_only")
}

func TestNamesAndAdminOnlyInTheHub(t *testing.T) {
	w := apitest.New(t)
	client := w.Client(w.Login(admin))
	path := "/api/users/" + apitest.ID(w.CreateUser("Sohn", false, nil))
	wantRefusal(t, client.Patch(path, map[string]any{"name": "Junior"}), 400, "from_hub")
	wantRefusal(t, client.Patch(path, map[string]any{"is_admin": true}), 400, "from_hub")
	changed := client.Patch(path, map[string]any{"email": "sohn@example.ch"}).Want(200).JSON()
	if changed["email"] != "sohn@example.ch" {
		t.Errorf("%v", changed)
	}
}

// E-mail addresses from the hub, when its tile for this app shares them (2026-10-30): one place to keep them

func TestAddressesComeFromTheHubWhenShared(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Edit(admin, func(p *hub.Person) { p.Email = "papa@example.ch" })
	w.Hub.ShareEmails(true)
	client := w.Client(w.Login(admin))
	found := client.Get("/api/me").Want(200).JSON()
	if found["email"] != "papa@example.ch" || found["email_from_hub"] != true {
		t.Errorf("%v", found)
	}
	wantRefusal(t, client.Patch("/api/me", map[string]any{"email": "other@example.ch"}), 400, "from_hub")
	client.Patch("/api/me", map[string]any{"wants_reminders": true}).Want(200)
}

func TestNoAddressInTheHubMeansNoneHere(t *testing.T) {
	w := apitest.New(t)
	w.Client(w.Login(admin)).Patch("/api/me", map[string]any{"email": "alt@example.ch"}).Want(200)
	w.Hub.ShareEmails(true)
	if found := me(w, w.Login(admin)).Want(200).JSON(); found["email"] != nil {
		t.Errorf("%v", found)
	}
}

func TestWithoutSharingTheAppKeepsItsOwn(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	w.Client(headers).Patch("/api/me", map[string]any{"email": "papa@example.ch"}).Want(200)
	found := me(w, headers).Want(200).JSON()
	if found["email"] != "papa@example.ch" || found["email_from_hub"] != false {
		t.Errorf("%v", found)
	}
}

// Removed in the hub: hidden with their data, until an admin deletes it

func TestRemovedPersonHiddenAndDeleted(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	client := w.Client(headers)
	path := "/api/users/" + apitest.ID(w.CreateUser("Sohn", false, nil))
	wantRefusal(t, client.Delete(path), 409, "still_in_hub")
	w.RemoveFromHub("Sohn")
	if got := names(w, "/api/users", headers); slices.Contains(got, "Sohn") {
		t.Errorf("%v", got)
	}
	if got := names(w, "/api/users/removed", headers); !slices.Equal(got, []string{"Sohn"}) {
		t.Errorf("%v", got)
	}
	if r := client.Delete(path).Want(204); len(r.Body) != 0 {
		t.Errorf("%s", r.Body)
	}
	if r := client.Get("/api/users/removed").Want(200); strings.TrimSpace(string(r.Body)) != "[]" {
		t.Errorf("%s", r.Body)
	}
}

func TestThePeopleListAsksTheHubNow(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	w.CreateUser("Sohn", false, nil)
	w.Hub.DiscardAccess("Sohn") // changed in the hub, without the app hearing about it
	if got := names(w, "/api/users", headers); slices.Contains(got, "Sohn") {
		t.Errorf("%v", got)
	}
}

func TestThemeFollowsTheHub(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Beat", "CHILD")
	if got := me(w, w.Login("Beat")).Want(200).JSON()["theme"]; got != "aurora" {
		t.Errorf("%v", got)
	}
	// Passed on as the hub sends it: the page decides what it can show
	w.Hub.SetTheme("Beat", "daely")
	if got := me(w, w.Login("Beat")).Want(200).JSON()["theme"]; got != "daely" {
		t.Errorf("%v", got)
	}
}

func TestOutsideWithoutCloudflaresLogin(t *testing.T) {
	w := apitest.New(t)
	w.Client(fromOutside).Get("/api/me").Want(401)
}

func TestAHubCookieBesideCloudflaresLoginCountsForNothing(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mia", "CHILD")
	cookie := apitest.Cookie(apitest.Token("Mia"))
	for _, headers := range []apitest.Headers{
		outside(admin, cookie),
		outside(admin, cookie, apitest.Bearer(apitest.Token("Mia"))),
	} {
		if found := me(w, headers).Want(200).JSON(); found["name"] != admin {
			t.Errorf("%v", found)
		}
	}
}

// Which login a request carries depends on where it came from, never on the token's text (security review
// 2026-10-31): at home Cloudflare's token goes to the hub as a hub login, which it is not
func TestACloudflareTokenAtHomeIsNoLogin(t *testing.T) {
	w := apitest.New(t)
	for _, text := range []string{fakehub.CloudflareToken(admin), "cf:" + fakehub.CloudflareToken(admin)} {
		me(w, apitest.Bearer(text)).Want(401)
		me(w, apitest.Cookie(text)).Want(401)
	}
}

// peopleRequests are the headers of every "people" request to the hub from here on.
func peopleRequests(w *apitest.World) func() []map[string]string {
	var mu sync.Mutex
	var seen []map[string]string
	real := w.HubClient.Transport
	w.HubClient.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			mu.Lock()
			seen = append(seen, headers)
			mu.Unlock()
		}
		return real(path, headers)
	}
	return func() []map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestThePeopleListFromOutsideAsksTheHubWithCloudflaresLogin(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mia", "CHILD")
	asked := peopleRequests(w)
	found := names(w, "/api/users", outside(admin, apitest.Bearer(apitest.Token("Mia"))))
	if !slices.Contains(found, "Mia") {
		t.Errorf("%v", found)
	}
	calls := asked()
	if len(calls) == 0 {
		t.Fatal("the hub wasn't asked")
	}
	for _, headers := range calls {
		if headers["Cf-Access-Jwt-Assertion"] != fakehub.CloudflareToken(admin) || headers["Cf-Connecting-Ip"] == "" {
			t.Errorf("asked with another login than Cloudflare's")
		}
	}
}

// A "not logged in" from outside may be a hub without Cloudflare's keys or a just-confirmed address: not kept
func TestSomeoneUnknownOutsideGetsInOnceTheHubKnowsThem(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mia", "CHILD", fakehub.ID(99))
	// The hub doesn't know her yet; she is added later without the app hearing about it (the fake's Add tells it)
	known := false
	real := w.HubClient.Transport
	w.HubClient.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if !known && headers["Cf-Access-Jwt-Assertion"] == fakehub.CloudflareToken("Mia") {
			return http.StatusOK, []byte(`{"valid":false,"person":null}`), nil
		}
		return real(path, headers)
	}
	me(w, outside("Mia")).Want(403)
	known = true
	me(w, outside("Mia")).Want(200)
}

// App integration review 2026-11-07: someone who only opens this app never opens the hub, which renews a login. In its
// last week the hub says so, and the page sends the browser through the hub once (frontend api.ts)
func TestALoginInItsLastWeekIsRenewedThroughTheHub(t *testing.T) {
	w := apitest.New(t)
	headers := apitest.Bearer(apitest.Token(admin))
	if got := me(w, headers).Want(200).Header.Get("X-Hub-Renew"); got != "" {
		t.Errorf("%q", got)
	}
	w.Hub.Renewing(admin)
	w.HubClient.Forget(nil)
	if got := me(w, headers).Want(200).Header.Get("X-Hub-Renew"); got != "1" {
		t.Errorf("%q", got)
	}
	// A login from outside is Cloudflare's: nothing for the hub to renew
	if got := me(w, outside(admin)).Want(200).Header.Get("X-Hub-Renew"); got != "" {
		t.Errorf("%q", got)
	}
}

// App integration review 2026-11-07: a hub that stops answering just as someone's role changed is a 503, not an error
func TestHubGoneWhileTheRoleChanges(t *testing.T) {
	w := apitest.New(t)
	w.CreateUser("Mama", true, nil)
	w.Hub.SetRole("Mama", "CHILD")
	if _, err := w.Auth.People.Refresh(t.Context(), hub.Login{Token: apitest.Token(admin)}, false); err != nil {
		t.Fatal(err)
	}
	real := w.HubClient.Transport
	w.HubClient.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			return 0, nil, hub.ErrUnavailable
		}
		return real(path, headers)
	}
	w.Exec("UPDATE users SET is_admin = 1 WHERE name = 'Mama'")
	wantRefusal(t, me(w, apitest.Bearer(apitest.Token("Mama"))), 503, "hub_unavailable")
}

// runningRefresh is another request's refresh, running: it has the hub's answer of now and waits for release before it
// writes it. done returns once it has ended.
func runningRefresh(w *apitest.World, login hub.Login) (release, done func()) {
	w.T.Helper()
	real := w.HubClient.Transport
	fetched, gate, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var first sync.Once
	w.HubClient.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		status, body, err := real(path, headers)
		if strings.HasSuffix(path, "/people") {
			first.Do(func() {
				close(fetched)
				<-gate
			})
		}
		return status, body, err
	}
	go func() {
		_, err := w.Auth.People.Refresh(w.T.Context(), login, true)
		ended <- err
	}()
	<-fetched
	release = sync.OnceFunc(func() { close(gate) })
	return release, func() {
		release()
		if err := <-ended; err != nil {
			w.T.Error(err)
		}
	}
}

// inBackground sends the request of who is logged in as headers say, and gives its answer when there is one.
func inBackground(w *apitest.World, headers apitest.Headers) <-chan *apitest.Response {
	answer := make(chan *apitest.Response, 1)
	go func() { answer <- me(w, headers) }()
	return answer
}

// waitsFor runs the request while the other refresh is running: it must not answer before that one has ended. For
// synctest.Test only, where synctest.Wait returns once every other goroutine waits for something.
func waitsFor(w *apitest.World, headers apitest.Headers, release func()) *apitest.Response {
	w.T.Helper()
	answer := inBackground(w, headers)
	synctest.Wait()
	select {
	case r := <-answer:
		w.T.Fatalf("answered %d %s while the other refresh was running", r.Status, r.Body)
	default:
	}
	release()
	synctest.Wait()
	select {
	case r := <-answer:
		return r
	default:
		w.T.Fatal("no answer after the other refresh ended")
		return nil
	}
}

// App integration review 2026-11-07 (as in the budget app): the first requests of someone given access come together;
// the one that finds another refreshing waits for it instead of answering "no access"
func TestANewPersonsRequestsAtTheSameMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := apitest.New(t)
		w.Hub.Add("Mia", "CHILD")
		release, done := runningRefresh(w, hub.Login{Token: apitest.Token("Mia")})
		defer done()
		waitsFor(w, apitest.Bearer(apitest.Token("Mia")), release).Want(200)
	})
}

// The person's look (light themes design 2026-11-29)

func setThemeQuietly(w *apitest.World, name, theme string) {
	w.Hub.Edit(name, func(p *hub.Person) { p.Theme = theme })
}

// keepTheme writes the theme into the row kept here, as a refresh would have.
func keepTheme(w *apitest.World, name, theme string) {
	w.T.Helper()
	w.Exec("UPDATE users SET theme = ? WHERE name = ?", theme, name)
}

func theme(w *apitest.World, headers apitest.Headers) any {
	w.T.Helper()
	return me(w, headers).Want(200).JSON()["theme"]
}

func wantTheme(t *testing.T, w *apitest.World, headers apitest.Headers, want string) {
	t.Helper()
	if got := theme(w, headers); got != want {
		t.Errorf("theme %v, want %s", got, want)
	}
}

// A person picks another look in the hub and comes back: the login is asked anew, but the people kept here are
// younger than their refresh interval. Their stored theme must not win
func TestThemeChangeInTheHubIsSeenAtOnce(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	wantTheme(t, w, headers, "aurora")
	setThemeQuietly(w, admin, "pastel")
	w.HubClient.Forget(nil)
	wantTheme(t, w, headers, "pastel")
}

// The kept login (or its grace answer while the hub is down) can carry an older theme than the people kept here:
// during an outage that must not turn into "hub can't be reached"
func TestALookThatDiffersDuringAnOutageKeepsThePersonIn(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	keepTheme(w, admin, "pastel")
	w.Hub.Down(true)
	wantTheme(t, w, headers, "pastel")
}

// The people kept here already have the new theme, the login the client keeps (up to a minute, or its grace answer
// during an outage) still the old one: one forced refresh can't settle that, so it isn't repeated on every request
func TestALookTheKeptLoginLagsBehindIsRefreshedOnce(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	setThemeQuietly(w, admin, "pastel")
	keepTheme(w, admin, "pastel")
	asked := peopleRequests(w)
	for range 3 {
		me(w, headers).Want(200)
	}
	if calls := len(asked()); calls > 1 {
		t.Errorf("%d calls", calls)
	}
}

// A parent changes the look A to B in the hub: the login the person keeps still says A, one refresh is forced. When
// they pick A again themselves, that must be forced anew, not mistaken for the old A
func TestALookSetBackIsSeenAtOnce(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	wantTheme(t, w, headers, "aurora")
	setThemeQuietly(w, admin, "pastel")
	keepTheme(w, admin, "pastel")
	me(w, headers).Want(200) // kept login lags: forced once
	w.HubClient.Forget(nil)
	wantTheme(t, w, headers, "pastel") // login and people agree
	setThemeQuietly(w, admin, "aurora")
	w.HubClient.Forget(nil)
	wantTheme(t, w, headers, "aurora")
}

// Another refresh was running and may have fetched the people from before the change: the skipped, forced one must not
// count as done
func TestASkippedForcedRefreshIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := apitest.New(t)
		headers := w.Login(admin)
		wantTheme(t, w, headers, "aurora")
		release, done := runningRefresh(w, hub.Login{Token: apitest.Token(admin)})
		defer done()
		setThemeQuietly(w, admin, "pastel")
		w.HubClient.Forget(nil)
		// Skipped: the other one's answer is from before the change
		if got := waitsFor(w, headers, release).Want(200).JSON()["theme"]; got != "aurora" {
			t.Errorf("theme %v, want aurora", got)
		}
		wantTheme(t, w, headers, "pastel")
	})
}

// Phone and tablet: the phone's login says the look the people kept here have, the tablet's kept login an older one.
// The phone's requests must not make the tablet's force a hub call again each time, not even with the hub down
func TestTwoLoginsOfOnePersonDontTakeTurns(t *testing.T) {
	w := apitest.New(t)
	wantTheme(t, w, w.Login(admin), "aurora")
	setThemeQuietly(w, admin, "pastel")
	keepTheme(w, admin, "pastel")
	w.HubClient.Forget(nil)
	calls := 0
	real := w.HubClient.Transport
	w.HubClient.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if headers["Authorization"] != "Bearer tablet-tok" {
			return real(path, headers)
		}
		if strings.HasSuffix(path, "/people") {
			calls++
		}
		status, body, err := real(path, map[string]string{"Authorization": "Bearer " + apitest.Token(admin)})
		if strings.HasPrefix(path, "/api/session") {
			body = []byte(strings.ReplaceAll(string(body), `"pastel"`, `"aurora"`))
		}
		return status, body, err
	}
	phone, tablet := apitest.Bearer(apitest.Token(admin)), apitest.Bearer("tablet-tok")
	both := func() {
		t.Helper()
		for range 6 {
			me(w, phone).Want(200)
			me(w, tablet).Want(200)
		}
		if calls > 1 {
			t.Errorf("%d calls", calls)
		}
	}
	both()
	w.Auth.Forget()
	calls = 0
	w.Hub.Down(true)
	both()
}

// Beyond the Python file

// Changes with the cookie, and all from outside, need the header (the Python tests of this post applications and
// documents: pending).
func TestAChangeNeedsTheHeader(t *testing.T) {
	w := apitest.New(t)
	body := map[string]any{"wants_reminders": true}
	with := apitest.Headers{"X-Requested-With": "jobs"}
	wrong := apitest.Headers{"X-Requested-With": "budget"}
	cookie := apitest.Cookie(apitest.Token(admin))
	for _, headers := range []apitest.Headers{cookie, cookie.With(wrong), outside(admin), outside(admin, wrong)} {
		wantRefusal(t, w.Client(headers).Patch("/api/me", body), 403, "csrf")
		me(w, headers).Want(200) // reading needs no header
	}
	w.Client(cookie, with).Patch("/api/me", body).Want(200)
	w.Client(outside(admin, with)).Patch("/api/me", body).Want(200)
	// A token sent as Authorization is no cookie
	w.Client(apitest.Bearer(apitest.Token(admin)), cookie).Patch("/api/me", body).Want(200)
}

// The guards answer before the body is read, in their order.
func TestGuardComesBeforeTheBody(t *testing.T) {
	w := apitest.New(t)
	broken := apitest.Raw(`{"email":`)
	wantRefusal(t, w.Client().Patch("/api/me", broken), 401, "not_logged_in")
	wantRefusal(t, w.Client().Patch("/api/users/x", broken), 401, "not_logged_in")
	wantRefusal(t, w.Client(apitest.Cookie(apitest.Token(admin))).Patch("/api/me", broken), 403, "csrf")
	w.CreateUser("Sohn", false, nil)
	wantRefusal(t, w.Client(w.Login("Sohn")).Patch("/api/users/x", broken), 403, "admins_only")
	w.Hub.Add("Max", "CHILD", fakehub.NoAccess())
	wantRefusal(t, w.Client(apitest.Bearer(apitest.Token("Max"))).Patch("/api/me", broken), 403, "no_access")
	// With a login, the body is looked at
	w.Client(w.Login(admin)).Patch("/api/me", broken).Want(422)
	w.Hub.Down(true)
	wantRefusal(t, w.Client(apitest.Bearer("tok-new")).Patch("/api/me", broken), 503, "hub_unavailable")
}

// Two people swap names in the hub: the rows follow their hub ids.
func TestSwappedNames(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	lena := apitest.ID(w.CreateUser("Lena", false, map[string]any{"email": "lena@example.ch"}))
	max := apitest.ID(w.CreateUser("Max", false, nil))
	w.Hub.Rename("Lena", "Tmp")
	w.Hub.Rename("Max", "Lena")
	w.Hub.Rename("Tmp", "Max")
	got := map[string]string{}
	for _, u := range w.Client(headers).Get("/api/users").Want(200).List() {
		got[apitest.ID(u)] = u["name"].(string)
		if apitest.ID(u) == lena && u["email"] != "lena@example.ch" {
			t.Errorf("the address didn't stay with the row: %v", u)
		}
	}
	if len(got) != 3 || got[lena] != "Max" || got[max] != "Lena" {
		t.Errorf("%v", got)
	}
}

// A hidden person's name taken by someone new: the old row steps aside.
func TestANewPersonTakesAHiddenPersonsName(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	old := apitest.ID(w.CreateUser("Sohn", false, nil))
	w.RemoveFromHub("Sohn")
	w.Client(headers).Get("/api/users").Want(200)
	w.Hub.Drop("Sohn")
	w.Hub.Add("sohn", "CHILD") // the same name to the app's eyes, another person in the hub
	if got := names(w, "/api/users", headers); !slices.Equal(got, []string{admin, "sohn"}) {
		t.Errorf("%v", got)
	}
	if got := names(w, "/api/users/removed", headers); !slices.Equal(got, []string{"Sohn (" + old + ")"}) {
		t.Errorf("%v", got)
	}
}

// What users_api.py does with null, and with names and ids it refuses.
func TestNullAndRefusedValues(t *testing.T) {
	w := apitest.New(t)
	client := w.Client(w.Login(admin))
	path := "/api/users/" + apitest.ID(w.CreateUser("Sohn", false, map[string]any{
		"email": "sohn@example.ch", "wants_reminders": true,
	}))

	// An admin: a null address takes it away, null reminders are ignored; a null name or admin is another one
	found := client.Patch(path, map[string]any{"email": nil, "wants_reminders": nil}).Want(200).JSON()
	if found["email"] != nil || found["wants_reminders"] != true {
		t.Errorf("%v", found)
	}
	wantRefusal(t, client.Patch(path, map[string]any{"name": nil}), 400, "from_hub")
	wantRefusal(t, client.Patch(path, map[string]any{"is_admin": nil}), 400, "from_hub")
	client.Patch(path, map[string]any{"name": " Sohn ", "is_admin": false}).Want(200)
	for body, msg := range map[string]string{
		`{"name":"  "}`: "Value error, Name fehlt", `{"email":"@x"}`: "Value error, Ungültige E-Mail-Adresse",
		`{"email":"x@"}`: "Value error, Ungültige E-Mail-Adresse",
		`{"name":"` + strings.Repeat("x", 51) + `"}`: "expected length <= 50",
	} {
		r := client.Patch(path, apitest.Raw(body)).Want(422)
		list, _ := r.Detail().([]any)
		if len(list) != 1 || list[0].(map[string]any)["msg"] != msg {
			t.Errorf("%s: %s", body, r.Body)
		}
	}
	client.Patch(path, map[string]any{"wants_reminders": "yes"}).Want(422)
	wantRefusal(t, client.Patch("/api/users/99", map[string]any{}), 404, "Benutzer nicht gefunden")
	wantRefusal(t, client.Delete("/api/users/99"), 404, "Benutzer nicht gefunden")

	// One's own: null reminders can't be stored, and nothing of the change is (500, as in Python)
	client.Patch("/api/me", map[string]any{"wants_reminders": nil, "email": "papa@example.ch"}).Want(500)
	if mine := client.Get("/api/me").Want(200).JSON(); mine["email"] != nil || mine["wants_reminders"] != false {
		t.Errorf("%v", mine)
	}
}

// The people from the hub are rows as Python writes them.
func TestAPersonFromTheHubAsStored(t *testing.T) {
	w := apitest.New(t)
	w.Login(admin)
	var row struct {
		admin, reminders, active, fromHub, hubID int
		email                                    *string
		theme, created                           string
	}
	err := w.DB.QueryRow(`SELECT is_admin + 0, wants_reminders + 0, is_active + 0, email_from_hub + 0, hub_id, email, theme,
		created_at FROM users WHERE name = 'Admin'`).Scan(&row.admin, &row.reminders, &row.active, &row.fromHub,
		&row.hubID, &row.email, &row.theme, &row.created)
	if err != nil {
		t.Fatal(err)
	}
	if row.admin != 1 || row.reminders != 0 || row.active != 1 || row.fromHub != 0 || row.hubID != 1 ||
		row.email != nil || row.theme != "aurora" {
		t.Errorf("%+v", row)
	}
	var at string
	if err := w.DB.QueryRow("SELECT CAST(created_at AS TEXT) FROM users").Scan(&at); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse("2006-01-02 15:04:05.000000", at); err != nil || len(at) != 26 {
		t.Errorf("created_at %q", at)
	}
}

// Logins never reach a log.
func TestAHubOutageIsLoggedWithoutTheLogin(t *testing.T) {
	w := apitest.New(t)
	var logged strings.Builder
	w.Auth.Log = slog.New(slog.NewTextHandler(&logged, nil))
	w.Hub.Down(true)
	me(w, outside(admin)).Want(503)
	me(w, apitest.Cookie(apitest.Token(admin))).Want(503)
	text := logged.String()
	if !strings.Contains(text, "The family hub can't be reached") {
		t.Fatalf("log: %q", text)
	}
	for _, secret := range []string{apitest.Token(admin), fakehub.CloudflareToken(admin), "203.0.113.7"} {
		if strings.Contains(text, secret) {
			t.Errorf("the log has %q: %s", secret, text)
		}
	}
}

// The header alone says outside, also when it is empty: a hub cookie is no login then.
func TestAnEmptyTunnelHeaderIsOutsideToo(t *testing.T) {
	w := apitest.New(t)
	empty := apitest.Headers{"Cf-Connecting-Ip": ""}
	wantRefusal(t, me(w, apitest.Cookie(apitest.Token(admin)), empty), 401, "not_logged_in")
	wantRefusal(t, me(w, apitest.Bearer(apitest.Token(admin)), empty), 401, "not_logged_in")
	me(w, apitest.Headers{"Cf-Access-Jwt-Assertion": fakehub.CloudflareToken(admin)}, empty).Want(200)
}

// As Starlette reads them.
func TestOfTwoHubCookiesTheLastCounts(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mia", "CHILD")
	cookies := func(first, last string) apitest.Headers {
		return apitest.Headers{"Cookie": "hub_session=" + apitest.Token(first) + "; hub_session=" + apitest.Token(last)}
	}
	for _, c := range [][2]string{{"Mia", admin}, {admin, "Mia"}} {
		if got := me(w, cookies(c[0], c[1])).Want(200).JSON()["name"]; got != c[1] {
			t.Errorf("%v: %v", c, got)
		}
	}
}

func TestAnEmptyAnswerOfTheHubChangesNobody(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	w.CreateUser("Sohn", false, nil)
	real := w.HubClient.Transport
	w.HubClient.Transport = func(path string, sent map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			return http.StatusOK, []byte("[]"), nil
		}
		return real(path, sent)
	}
	if got := names(w, "/api/users", headers); !slices.Equal(got, []string{admin, "Sohn"}) {
		t.Errorf("%v", got)
	}
}

// After the hub failed, the next try waits 10 seconds (the clock of the bubble moves only by sleeping).
func TestAfterTheHubFailedTheNextRefreshWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := apitest.New(t)
		login := hub.Login{Token: apitest.Token(admin)}
		refresh := func() (bool, error) { return w.Auth.People.Refresh(t.Context(), login, false) }
		w.Hub.Down(true)
		if ran, err := refresh(); !ran || !errors.Is(err, hub.ErrUnavailable) {
			t.Fatalf("ran %v, %v", ran, err)
		}
		w.Hub.Down(false)
		time.Sleep(10*time.Second - time.Nanosecond)
		if ran, err := refresh(); ran || err != nil {
			t.Errorf("before the 10 seconds: ran %v, %v", ran, err)
		}
		time.Sleep(time.Nanosecond)
		if ran, err := refresh(); !ran || err != nil {
			t.Errorf("after the 10 seconds: ran %v, %v", ran, err)
		}
	})
}

// The request that started a refresh hangs up while the hub answers: the people are written.
func TestARefreshIsStoredThoughTheClientHungUp(t *testing.T) {
	w := apitest.New(t)
	ctx, hangUp := context.WithCancel(t.Context())
	hangUp()
	if _, err := w.Auth.People.Refresh(ctx, hub.Login{Token: apitest.Token(admin)}, true); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := w.DB.QueryRow("SELECT count(*) FROM users").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d people, %v", rows, err)
	}
}

// hungUp is a body whose sender goes away as soon as it is read: the guards have passed, the write is still to come.
type hungUp struct {
	io.Reader
	hangUp context.CancelFunc
}

func (b hungUp) Read(p []byte) (int, error) {
	b.hangUp()
	return b.Reader.Read(p)
}

func TestAChangeIsStoredThoughTheClientHungUp(t *testing.T) {
	w := apitest.New(t)
	w.Login(admin)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	body := hungUp{strings.NewReader(`{"email":"papa@example.ch"}`), hangUp}
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, "/api/me", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apitest.Token(admin))
	w.Handler.ServeHTTP(httptest.NewRecorder(), req)
	if ctx.Err() == nil {
		t.Fatal("the client didn't hang up")
	}
	var email sql.NullString
	if err := w.DB.QueryRow("SELECT email FROM users").Scan(&email); err != nil || email.String != "papa@example.ch" {
		t.Errorf("%v, %v", email, err)
	}
}

func TestAPersonWhoComesBackGetsTheSameRow(t *testing.T) {
	w := apitest.New(t)
	headers := w.Login(admin)
	before := w.CreateUser("Sohn", false, map[string]any{"email": "sohn@example.ch", "wants_reminders": true})
	w.RemoveFromHub("Sohn")
	if got := names(w, "/api/users/removed", headers); !slices.Equal(got, []string{"Sohn"}) {
		t.Fatalf("removed: %v", got)
	}
	w.Hub.GiveAccess("Sohn")
	people := w.Client(headers).Get("/api/users").Want(200).List()
	if len(people) != 2 || !maps.Equal(people[1], before) {
		t.Errorf("%v, want %v among them", people, before)
	}
	if got := names(w, "/api/users/removed", headers); len(got) != 0 {
		t.Errorf("removed: %v", got)
	}
}

func TestSuggestionLinksOnlyFromActivePeople(t *testing.T) {
	w := apitest.New(t, apitest.WithInbound)
	headers := w.Login(admin)
	w.CreateUser("Sohn", false, map[string]any{"email": "sohn@example.ch"})
	w.RemoveFromHub("Sohn")
	w.Client(headers).Get("/api/users").Want(200)
	raw := apitest.BuildMail(apitest.Mail{Sender: "Sohn <sohn@example.ch>", To: "bewerbungen+vorschlag@example.ch",
		Body: "https://www.yousty.ch/x"})
	if answer := w.PostMail(raw, "").Want(200).JSON(); answer["status"] == "suggestions" {
		t.Errorf("%v", answer)
	}
	wantRows(t, w, "suggestions", 0)
}

func TestChangesFromOutsideNeedTheHeaderForUploadsAndDeletesToo(t *testing.T) {
	w := apitest.New(t)
	refused := w.Client(outside(admin)).PostForm("/api/documents", url.Values{"category": {"cv"}},
		apitest.File{Field: "file", Name: "cv.pdf", ContentType: "application/pdf", Content: []byte("%PDF")})
	wantRefusal(t, refused, 403, "csrf")
	wantRefusal(t, w.Client(outside(admin)).Delete("/api/documents/1"), 403, "csrf")
}

func TestRemovedPersonGetsNoReminders(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	w.CreateUser("Sohn", false, map[string]any{"email": "sohn@example.ch", "wants_reminders": true})
	w.RemoveFromHub("Sohn")
	me.Get("/api/users").Want(200)
	var found []string
	err := db.InTx(t.Context(), w.DB, func(tx *q.Queries) (err error) {
		found, err = reminders.Recipients(t.Context(), tx)
		return err
	})
	if err != nil || slices.Contains(found, "sohn@example.ch") {
		t.Errorf("recipients %v %v", found, err)
	}
}

func TestMissingAddressHintPointsToTheHub(t *testing.T) {
	w := apitest.New(t)
	w.Login(admin)
	w.CreateUser("Sohn", false, nil)
	w.RemoveFromHub("Sohn")
	w.Hub.ShareEmails(true)
	w.Login(admin)
	me := w.Client(w.Login(admin))
	me.Get("/api/users").Want(200)
	inbound, _ := integrations(t, me)
	var warnings []string
	for _, warning := range inbound["warnings"].([]any) {
		warnings = append(warnings, warning.(string))
	}
	all := strings.Join(warnings, " ")
	// Someone removed in the hub isn't listed; the address is added (and confirmed) in the hub
	if !strings.Contains(all, "Ohne E-Mail-Adresse: Admin.") || !strings.Contains(all, "Familien-Hub") ||
		strings.Contains(all, "Sohn") {
		t.Errorf("%q", all)
	}
}
