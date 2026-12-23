// The Go side of tests/test_health.py, and what holds for every path.
package api_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
)

func get(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func database(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestHealth(t *testing.T) {
	rec := get(api.New(api.Deps{}), http.MethodGet, "/health")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` ||
		rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("GET /health = %d %s (%s)", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
	}
}

func TestSettingsRowIsCreatedOnce(t *testing.T) {
	conn := database(t)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	var id, days, rows int
	var at string
	err := conn.QueryRow("SELECT id, followup_days, reminder_time, (SELECT count(*) FROM settings) FROM settings").
		Scan(&id, &days, &at, &rows)
	if err != nil || id != 1 || days != 10 || at != "07:00" || rows != 1 {
		t.Errorf("id %d, %d days, %q, %d rows, %v", id, days, at, rows, err)
	}
}

func TestNaiveInputIsLocalTime(t *testing.T) {
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	// 10:00 in Zurich (summer time, UTC+2) is 08:00 UTC
	if got := localtime.ISO(localtime.ToUTC(time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC), zurich)); got != "2026-07-01T08:00:00Z" {
		t.Errorf("= %s", got)
	}
}

func TestDeletingAUserNullsCreatedBy(t *testing.T) {
	conn := database(t)
	for _, statement := range []string{
		`INSERT INTO users (id, name, is_admin, wants_reminders, is_active, email_from_hub, created_at)
			VALUES (5, 'Sohn', 0, 0, 1, 0, '2026-10-01 10:00:00.000000')`,
		`INSERT INTO applications (company, position, location, contact_name, contact_email, contact_phone, posting_url,
			channel, notes, mail_tag, archived, created_at, created_by)
			VALUES ('Migros', '', '', '', '', '', '', 'email', '', 'abcd', 0, '2026-10-01 10:00:00.000000', 5)`,
		"DELETE FROM users WHERE id = 5",
	} {
		if _, err := conn.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var creator sql.NullInt64
	if err := conn.QueryRow("SELECT created_by FROM applications").Scan(&creator); err != nil || creator.Valid {
		t.Errorf("created_by = %v, %v", creator, err)
	}
}

// FastAPI's own answers: {"detail": "Not Found"} and {"detail": "Method Not Allowed"} with Allow.
func TestUnknownPathsAndMethods(t *testing.T) {
	h := api.New(api.Deps{})
	// The API's own pages and a slash at a path's end don't exist
	for _, path := range []string{"/", "/nope", "/api/nope", "/docs", "/redoc", "/schemas/x.json", "/openapi.yaml", "/health/"} {
		rec := get(h, http.MethodGet, path)
		if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `{"detail":"Not Found"}` ||
			rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("GET %s = %d %q %q", path, rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
		}
	}
	rec := get(h, http.MethodPost, "/health")
	if rec.Code != http.StatusMethodNotAllowed || strings.TrimSpace(rec.Body.String()) != `{"detail":"Method Not Allowed"}` ||
		rec.Header().Get("Content-Type") != "application/json" || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Errorf("POST /health = %d %q, Allow %q", rec.Code, rec.Body.String(), rec.Header().Get("Allow"))
	}
}

// FastAPI's document stays at its address.
func TestTheDocumentIsTheJobsAPI(t *testing.T) {
	rec := get(api.New(api.Deps{}), http.MethodGet, "/openapi.json")
	for _, want := range []string{`"title":"Family Job Tracking API"`, `"/health":`} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET /openapi.json = %d, lacks %s: %s", rec.Code, want, rec.Body)
		}
	}
}
