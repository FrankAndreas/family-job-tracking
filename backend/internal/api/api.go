// Package api builds the HTTP handler: the job tracking's routes, served with Huma on net/http.
//
// From the budget's backend-go, c6e67bc.
package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-hub/go/hub"

	_ "github.com/frankandreas/family-job-tracking/backend/internal/apierr" // its init makes Huma's own failures answer in the contract's shape
	"github.com/frankandreas/family-job-tracking/backend/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend/internal/config"
	"github.com/frankandreas/family-job-tracking/backend/internal/dossier"
	"github.com/frankandreas/family-job-tracking/backend/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend/internal/pagetitle"
	"github.com/frankandreas/family-job-tracking/backend/internal/reminders"
)

// Deps is what the handlers need. Its fields come with the parts that use them.
type Deps struct {
	DB       *sql.DB
	Settings config.Settings
	// Hub is the hub's client (nil: NewHubClient), Auth the logins (nil: auth.New with it); a test gives its own.
	Hub  *hub.Client
	Auth *auth.Auth
	// Titles fetches the title of a suggested link (nil: the real web); a test gives a fake one.
	Titles *pagetitle.Fetcher
	// MaxMailBytes is the largest mail taken (0: 25 MiB); a test makes it small.
	MaxMailBytes int64
	// Dossier makes the dossier's PDFs (nil: one with the usual temporary folder); serve gives its own.
	Dossier *dossier.Builder
	// Reminders sends the reminders (nil: one that asks Resend); serve gives its own, which its loop uses too.
	Reminders *reminders.Service
	// Now is the clock of the app's rules (nil: the real one); tests fix it.
	Now func() time.Time
}

// NewHubClient is the job tracking's hub client: its app key at the hub is "jobs" unless HUB_APP_KEY says otherwise
// (hub.py).
func NewHubClient() *hub.Client { return &hub.Client{DefaultAppKey: "jobs"} }

type server struct {
	Deps
	api huma.API
	// mail takes e-mails in and moves them
	mail *inbound.Service
	// routes are all of them, "GET /path"
	routes []string
	// exporting holds a token while an export is written: each takes as much room as all files
	exporting chan struct{}
}

// handle registers a route beside Huma, the only way to do so.
func (s *server) handle(mux *http.ServeMux, pattern string, handler http.HandlerFunc) {
	s.routes = append(s.routes, pattern)
	mux.HandleFunc(pattern, handler)
}

// recorder notes the routes Huma registers, the hidden ones of its document too.
type recorder struct {
	huma.Adapter
	routes *[]string
}

func (r recorder) Handle(op *huma.Operation, handler func(huma.Context)) {
	*r.routes = append(*r.routes, op.Method+" "+op.Path)
	r.Adapter.Handle(op, handler)
}

// New returns the API handler.
func New(deps Deps) http.Handler {
	s, mux := build(deps)
	return s.handler(mux)
}

// handler is what answers a request: the routes of mux, and around them what holds for every path.
func (s *server) handler(mux *http.ServeMux) http.Handler { return faults(unmatched(mux)) }

// build is the server with all its routes on mux.
func build(deps Deps) (*server, *http.ServeMux) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Hub == nil {
		deps.Hub = NewHubClient()
	}
	if deps.Auth == nil {
		deps.Auth = auth.New(deps.DB, deps.Hub)
	}
	if deps.Titles == nil {
		deps.Titles = &pagetitle.Fetcher{}
	}
	if deps.MaxMailBytes == 0 {
		deps.MaxMailBytes = maxMailBytes
	}
	if deps.Reminders == nil {
		deps.Reminders = &reminders.Service{DB: deps.DB, Settings: deps.Settings, Now: deps.Now}
	}
	mux := http.NewServeMux()
	s := &server{Deps: deps, exporting: make(chan struct{}, 1)}
	if s.Dossier == nil {
		s.Dossier = NewDossier(deps.Settings)
	}
	s.mail = &inbound.Service{DB: deps.DB, Files: s.files(), Now: deps.Now, Zone: deps.Settings.Zone}
	s.api = huma.NewAPI(newConfig(), recorder{humago.NewAdapter(mux, ""), &s.routes})
	s.api.UseMiddleware(s.onlyKnownKeys)

	huma.Register(s.api, huma.Operation{OperationID: "health", Method: http.MethodGet, Path: "/health"},
		func(context.Context, *struct{}) (*healthOutput, error) {
			out := &healthOutput{}
			out.Body.Status = "ok"
			return out, nil
		})
	s.userRoutes()
	s.applicationRoutes()
	s.eventRoutes()
	s.attachmentRoutes()
	s.dashboardRoutes()
	s.settingsRoutes()
	s.integrationRoutes()
	s.exportRoutes()
	s.suggestionRoutes()
	s.inboundRoutes()
	s.inboxRoutes()
	s.emailRoutes()
	s.documentRoutes()
	s.calendarRoutes(mux)
	allowUnknownProperties(s.api.OpenAPI().Components.Schemas)

	// Registered beside Huma, which would add the document in other versions and formats, too
	document, err := json.Marshal(s.api.OpenAPI())
	if err != nil {
		panic(err) // a type of a route can't be described: every test fails
	}
	s.handle(mux, "GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(document)
	})
	return s, mux
}

type healthOutput struct {
	Body struct {
		Status string `json:"status"`
	}
}

func newConfig() huma.Config {
	cfg := huma.DefaultConfig("Family Job Tracking API", "0.1.0")
	// No "$schema" property in response bodies: the answers are plain JSON
	cfg.CreateHooks = nil
	cfg.Transformers = append(cfg.Transformers, emptyLists)
	// No /docs, /schemas or other forms of the document
	cfg.DocsPath, cfg.SchemasPath, cfg.OpenAPIPath = "", "", ""
	return cfg
}

// unmatched answers a path no route has as FastAPI does: 404 {"detail": "Not Found"}, and a path with other methods
// only 405 {"detail": "Method Not Allowed"} with the methods in Allow. ServeMux's own answers are plain text.
func unmatched(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler, pattern := mux.Handler(r)
		if pattern != "" {
			// The mux itself, which sets the path's values for the handler
			mux.ServeHTTP(w, r)
			return
		}
		// What the mux would say: its status and, for a 405, the Allow header
		probe := &probeWriter{header: http.Header{}, status: http.StatusOK}
		handler.ServeHTTP(probe, r)
		if probe.status != http.StatusNotFound && probe.status != http.StatusMethodNotAllowed {
			// A redirect to the clean path, say: as it is
			handler.ServeHTTP(w, r)
			return
		}
		text := http.StatusText(probe.status)
		if allow := probe.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(probe.status)
		_, _ = w.Write([]byte(`{"detail":"` + text + `"}`))
	})
}

type probeWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (p *probeWriter) Header() http.Header         { return p.header }
func (p *probeWriter) Write(b []byte) (int, error) { return p.body.Write(b) }
func (p *probeWriter) WriteHeader(status int)      { p.status = status }
