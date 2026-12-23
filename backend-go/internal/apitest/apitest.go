// Package apitest is the world every API test runs in (tests/conftest.py and tests/helpers.py): a fresh database, a
// fake family hub with the parent Admin, a clock, and requests straight into the handler. The users table starts empty:
// Admin's row appears with the first login (linking rows from before the hub by name isn't ported). Invented people
// only.
//
// From the budget's backend-go, c6e67bc.
package apitest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"net/url"
	"path/filepath"
	"slices"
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
	"github.com/frankandreas/family-job-tracking/backend-go/internal/dossier"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pagetitle"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/qpdf"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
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
	// Dossier makes the app's dossiers, in temporary files of the test's own.
	Dossier *dossier.Builder
	// deps is what Handler was built from.
	deps api.Deps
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
	// No test reaches the real web: every name is unknown until a test gives a fake one
	titles := &pagetitle.Fetcher{Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return nil, errors.New("apitest: no web")
	}}
	w.Dossier = &dossier.Builder{
		Files: files.Store{Dir: w.FilesDir}, Runner: &qpdf.Runner{}, TempDir: filepath.Join(t.TempDir(), "dossier"),
	}
	deps := api.Deps{DB: conn, Settings: settings, Now: w.Clock.Now, Hub: client, Auth: login, Titles: titles,
		Dossier: w.Dossier}
	w.deps = deps
	w.Restart(options...)
	return w
}

// Restart builds the app again on the same database and files, with these changes to what it was built from: as after
// a start with another environment. Without a Send of the test's own no reminder reaches the real Resend.
func (w *World) Restart(options ...Option) {
	for _, option := range options {
		option(&w.deps)
	}
	w.Settings = w.deps.Settings
	service := &reminders.Service{}
	if w.deps.Reminders != nil {
		service.Send, service.URL = w.deps.Reminders.Send, w.deps.Reminders.URL
	}
	service.DB, service.Settings, service.Now = w.DB, w.deps.Settings, w.deps.Now
	if service.Send == nil && service.URL == "" {
		service.URL = "http://127.0.0.1:1/emails"
	}
	w.deps.Reminders = service
	w.Handler = api.New(w.deps)
}

// Reminders is the service the app sends its reminders with.
func (w *World) Reminders() *reminders.Service { return w.deps.Reminders }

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

// CreateApplication is helpers.create_application: a new application, with more fields than the company if given.
func (w *World) CreateApplication(headers Headers, company string, fields map[string]any) map[string]any {
	w.T.Helper()
	body := map[string]any{"company": company}
	maps.Copy(body, fields)
	return w.Client(headers).Post("/api/applications", body).Want(http.StatusCreated).JSON()
}

// Event is what helpers.add_event takes: left empty, it is something sent on 1 October 2026 at 10:00, with no note.
type Event struct {
	Type, OccurredAt, Note string
	Files                  []File
}

// AddEvent is helpers.add_event.
func (w *World) AddEvent(headers Headers, applicationID any, event Event) map[string]any {
	w.T.Helper()
	form := url.Values{"type": {"sent"}, "occurred_at": {"2026-10-01T10:00:00+02:00"}, "note": {event.Note}}
	if event.Type != "" {
		form.Set("type", event.Type)
	}
	if event.OccurredAt != "" {
		form.Set("occurred_at", event.OccurredAt)
	}
	path := fmt.Sprintf("/api/applications/%v/events", applicationID)
	return w.Client(headers).PostForm(path, form, event.Files...).Want(http.StatusCreated).JSON()
}

// File is a file of a form. Field is "files" unless it says otherwise.
type File struct {
	Field, Name, ContentType string
	Content                  []byte
}

// Form is a form's body and its Content-Type, as httpx sends it: urlencoded without files, else multipart.
func Form(t testing.TB, fields url.Values, files ...File) (body []byte, contentType string) {
	t.Helper()
	if len(files) == 0 {
		return []byte(fields.Encode()), "application/x-www-form-urlencoded"
	}
	var out bytes.Buffer
	form := multipart.NewWriter(&out)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		for _, value := range fields[name] {
			if err := form.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, file := range files {
		field := file.Field
		if field == "" {
			field = "files"
		}
		quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "%0D", "\n", "%0A")
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition",
			fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoted.Replace(field), quoted.Replace(file.Name)))
		if file.ContentType != "" {
			header.Set("Content-Type", file.ContentType)
		}
		part, err := form.CreatePart(header)
		if err == nil {
			_, err = part.Write(file.Content)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes(), form.FormDataContentType()
}

// PostForm posts a form (see Form).
func (c *Client) PostForm(path string, fields url.Values, files ...File) *Response {
	c.w.T.Helper()
	body, contentType := Form(c.w.T, fields, files...)
	return c.Do(http.MethodPost, path, Raw(body), Headers{"Content-Type": contentType})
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
