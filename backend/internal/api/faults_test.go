// From the budget's backend-go, c6e67bc.
package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Every 500 answers as Starlette does, whatever the handler had to say; also after a panic.
func TestFaultsAreStarlettes(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"a 500": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"detail":"the database is on fire"}`))
		},
		"a panic": func(http.ResponseWriter, *http.Request) { panic("oops") },
	} {
		rec := httptest.NewRecorder()
		faults(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != 500 || rec.Body.String() != "Internal Server Error" ||
			rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s: %d %q %q", name, rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
		}
	}
}
