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

	_ "github.com/frankandreas/family-job-tracking/backend-go/internal/apierr" // its init makes Huma's own failures answer in the contract's shape
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
)

// Deps is what the handlers need. Its fields come with the parts that use them.
type Deps struct {
	DB       *sql.DB
	Settings config.Settings
	// Now is the clock of the app's rules (nil: the real one); tests fix it.
	Now func() time.Time
}

type server struct {
	Deps
	api huma.API
}

// New returns the API handler.
func New(deps Deps) http.Handler {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	mux := http.NewServeMux()
	s := &server{Deps: deps, api: huma.NewAPI(newConfig(), humago.NewAdapter(mux, ""))}

	huma.Register(s.api, huma.Operation{OperationID: "health", Method: http.MethodGet, Path: "/health"},
		func(context.Context, *struct{}) (*healthOutput, error) {
			out := &healthOutput{}
			out.Body.Status = "ok"
			return out, nil
		})

	// Registered beside Huma, which would add the document in other versions and formats, too
	document, err := json.Marshal(s.api.OpenAPI())
	if err != nil {
		panic(err) // a type of a route can't be described: every test fails
	}
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(document)
	})
	return faults(unmatched(mux))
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
