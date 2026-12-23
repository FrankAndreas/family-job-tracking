// Package apitest is the world every API test runs in (tests/conftest.py and tests/helpers.py): a fresh database, a
// fake family hub with the parent Admin, a clock, and requests straight into the handler. The users table starts empty:
// Admin's row appears with the first login (linking rows from before the hub by name isn't ported). Invented people
// only.
//
// From the budget's backend-go, c6e67bc.
package apitest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/frankandreas/family-hub/go/hub"
	"github.com/frankandreas/family-hub/go/hub/fakehub"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
)

// Admin is the parent every test starts with.
const Admin = "Admin"

// Headers are request headers.
type Headers map[string]string

// With is a copy of h with more headers (later ones win).
func (h Headers) With(more ...Headers) Headers {
	out := Headers{}
	for _, part := range append([]Headers{h}, more...) {
		for name, value := range part {
			out[name] = value
		}
	}
	return out
}

// Bearer logs in with a hub token as Authorization: Bearer.
func Bearer(token string) Headers { return Headers{"Authorization": "Bearer " + token} }

// Cookie logs in with a hub token as the hub_session cookie, as the browser does.
func Cookie(token string) Headers { return Headers{"Cookie": auth.CookieName + "=" + token} }

// Token is the hub token of the person in the fake hub.
func Token(name string) string { return fakehub.Token(name) }

// Clock is the app's clock (api.Deps.Now): the real one until a test sets it.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// Set fixes the clock.
func (c *Clock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// Now is the moment Set fixed, or the real time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now.IsZero() {
		return time.Now()
	}
	return c.now
}

// World is one test's app.
type World struct {
	T        testing.TB
	DB       *sql.DB
	Settings config.Settings
	// FilesDir is where the app keeps its files.
	FilesDir string
	// Hub is the fake family hub; HubClient is the app's client, whose Transport goes to Hub (a test may wrap it).
	Hub       *fakehub.Hub
	HubClient *hub.Client
	Auth      *auth.Auth
	Clock     *Clock
	Handler   http.Handler
}

// Option changes the app's Deps before New builds it.
type Option func(*api.Deps)

// New is the setup every test starts with.
func New(t testing.TB, options ...Option) *World {
	t.Helper()
	for _, name := range []string{"HUB_URL", "HUB_PUBLIC_URL", "HUB_APP_KEY"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	url := "sqlite:///" + filepath.Join(dir, "test.db")
	conn, err := db.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	settings, err := config.FromEnv(func(name string) (string, bool) {
		switch name {
		case "DATABASE_URL":
			return url, true
		case "DATA_DIR":
			return dir, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	client := api.NewHubClient()
	login := auth.New(conn, client)
	login.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	w := &World{
		T: t, DB: conn, Settings: settings, FilesDir: settings.FilesDir(), HubClient: client, Auth: login,
		Clock: &Clock{}, Hub: fakehub.New(client, login.People.Forget),
	}
	w.Hub.Add(Admin, "PARENT")
	deps := api.Deps{DB: conn, Settings: settings, Now: w.Clock.Now, Hub: client, Auth: login}
	for _, option := range options {
		option(&deps)
	}
	w.Handler = api.New(deps)
	return w
}

// Exec runs a statement on the world's database.
func (w *World) Exec(query string, args ...any) {
	w.T.Helper()
	if _, err := w.DB.Exec(query, args...); err != nil {
		w.T.Fatalf("%s: %v", query, err)
	}
}

// Login is helpers.login: the headers of a person the hub lists, after their first request.
func (w *World) Login(name string) Headers {
	w.T.Helper()
	headers := Bearer(Token(name))
	w.Client(headers).Get("/api/me").Want(http.StatusOK)
	return headers
}

// CreateUser is helpers.create_user: a family member added in the hub with access to the app (a parent there is admin
// here), with the app's own settings (extra: e-mail, reminders) set by an admin. It answers the person as the list of
// people shows them.
func (w *World) CreateUser(name string, isAdmin bool, extra map[string]any) map[string]any {
	w.T.Helper()
	role := "CHILD"
	if isAdmin {
		role = "PARENT"
	}
	w.Hub.Add(name, role)
	w.Login(name)
	var user map[string]any
	for _, found := range w.Client(w.Login(Admin)).Get("/api/users").Want(http.StatusOK).List() {
		if found["name"] == name {
			user = found
		}
	}
	if user == nil {
		w.T.Fatalf("%q is not among the people", name)
	}
	if len(extra) > 0 {
		path := "/api/users/" + ID(user)
		user = w.Client(w.Login(Admin)).Patch(path, extra).Want(http.StatusOK).JSON()
	}
	return user
}

// ID is the "id" of an answer's object, as a path has it.
func ID(object map[string]any) string {
	id, _ := object["id"].(float64)
	raw, _ := json.Marshal(int64(id))
	return string(raw)
}

// RemoveFromHub: the hub no longer lists the person for this app; their data stays, hidden.
func (w *World) RemoveFromHub(name string) { w.Hub.RemoveAccess(name) }

// Client sends requests with its headers.
type Client struct {
	w       *World
	headers Headers
}

// Client is a client that sends these headers with every request.
func (w *World) Client(headers ...Headers) *Client { return &Client{w, Headers{}.With(headers...)} }

// Raw is a request body sent as it is, as JSON unless a header says otherwise.
type Raw string

// Do sends a request; body (unless nil) goes as JSON, headers add to the client's.
func (c *Client) Do(method, path string, body any, headers ...Headers) *Response {
	c.w.T.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case Raw:
		reader = strings.NewReader(string(b))
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			c.w.T.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range c.headers.With(headers...) {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	c.w.Handler.ServeHTTP(rec, req)
	return &Response{t: c.w.T, Status: rec.Code, Header: rec.Result().Header, Body: rec.Body.Bytes()}
}

// Get is Do with GET.
func (c *Client) Get(path string, headers ...Headers) *Response {
	c.w.T.Helper()
	return c.Do(http.MethodGet, path, nil, headers...)
}

// Post is Do with POST.
func (c *Client) Post(path string, body any, headers ...Headers) *Response {
	c.w.T.Helper()
	return c.Do(http.MethodPost, path, body, headers...)
}

// Patch is Do with PATCH.
func (c *Client) Patch(path string, body any, headers ...Headers) *Response {
	c.w.T.Helper()
	return c.Do(http.MethodPatch, path, body, headers...)
}

// Delete is Do with DELETE.
func (c *Client) Delete(path string, headers ...Headers) *Response {
	c.w.T.Helper()
	return c.Do(http.MethodDelete, path, nil, headers...)
}

// Response is an answer of the app.
type Response struct {
	t      testing.TB
	Status int
	Header http.Header
	Body   []byte
}

// Want fails the test unless the answer has the status.
func (r *Response) Want(status int) *Response {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("got %d %s, want %d", r.Status, r.Body, status)
	}
	return r
}

// Decode reads the JSON body into v.
func (r *Response) Decode(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("answer %d is not the JSON expected (%v): %s", r.Status, err, r.Body)
	}
}

// JSON is the body as a JSON object.
func (r *Response) JSON() map[string]any {
	r.t.Helper()
	var m map[string]any
	r.Decode(&m)
	return m
}

// List is the body as a JSON list of objects.
func (r *Response) List() []map[string]any {
	r.t.Helper()
	var l []map[string]any
	r.Decode(&l)
	return l
}

// Detail is the body's "detail".
func (r *Response) Detail() any {
	r.t.Helper()
	return r.JSON()["detail"]
}
