package api

// Every route there is, asked without a login.
//
// From the budget's backend-go, c6e67bc.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// openRoutes answer without a login (spec "Logins"; /openapi.json as in FastAPI).
var openRoutes = []string{"GET /health", "GET /openapi.json", "GET /api/hub"}

// inboundRoute has no login either, but a secret of its own: without one configured it answers 503.
const inboundRoute = "POST /api/inbound"

// calendarRoute has the secret in its path: any other is not found.
const calendarRoute = "GET /api/calendar/{file}"

var parameter = regexp.MustCompile(`\{[^}$]+\}`)

func TestRoutesWithoutALogin(t *testing.T) {
	s, mux := build(Deps{})
	handler := s.handler(mux)
	for _, route := range s.routes {
		method, path, _ := strings.Cut(route, " ")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, parameter.ReplaceAllString(path, "1"), nil))
		open := slices.Contains(openRoutes, route)
		want := http.StatusUnauthorized
		switch {
		case open:
			want = http.StatusOK
		case route == inboundRoute:
			want = http.StatusServiceUnavailable
		case route == calendarRoute:
			want = http.StatusNotFound
		}
		if rec.Code != want {
			t.Errorf("%s answers %d without a login", route, rec.Code)
		}
	}
	for _, want := range append(openRoutes, inboundRoute, calendarRoute, "GET /api/me/calendar", "POST /api/me/calendar",
		"DELETE /api/me/calendar", "GET /api/inbox", "POST /api/inbox/{email_id}/assign",
		"POST /api/inbox/{email_id}/create-application", "POST /api/inbox/{email_id}/dismiss",
		"GET /api/emails/{email_id}", "GET /api/emails/{email_id}/raw", "GET /api/me", "PATCH /api/me", "GET /api/users", "GET /api/users/removed",
		"PATCH /api/users/{user_id}", "DELETE /api/users/{user_id}", "GET /api/applications", "POST /api/applications",
		"GET /api/applications/{application_id}", "PATCH /api/applications/{application_id}",
		"DELETE /api/applications/{application_id}", "POST /api/applications/{application_id}/events",
		"PATCH /api/events/{event_id}", "DELETE /api/events/{event_id}", "GET /api/attachments/{attachment_id}",
		"DELETE /api/attachments/{attachment_id}", "GET /api/dashboard", "GET /api/settings", "PATCH /api/settings",
		"GET /api/integrations", "POST /api/integrations/reminders/test", "GET /api/export") {
		if !slices.Contains(s.routes, want) {
			t.Errorf("%s is not among the routes %v", want, s.routes)
		}
	}
}

// A route put on the mux past server.handle and Huma would not be among s.routes above.
func TestNoRouteIsRegisteredUnseen(t *testing.T) {
	entries, err := fs.Glob(os.DirFS("."), "*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range entries {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name == "handle" {
				continue
			}
			ast.Inspect(function, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				receiver, isName := selector.X.(*ast.Ident)
				if isName && receiver.Name == "mux" && (selector.Sel.Name == "Handle" || selector.Sel.Name == "HandleFunc") {
					t.Errorf("%s: a route on the mux itself: use server.handle", set.Position(call.Pos()))
				}
				return true
			})
		}
	}
}
