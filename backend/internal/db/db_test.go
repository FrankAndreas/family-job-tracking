// From the budget's backend-go, c6e67bc.
package db_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
)

// url is the URL of data/jobs.db below dir, with the data folder, which Open doesn't make.
func url(dir string) string {
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		panic(err)
	}
	return "sqlite:///" + filepath.Join(dir, "data", "jobs.db")
}

// opened is an empty database.
func opened(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.Open(url(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// ready is a database after db.Setup.
func ready(t *testing.T) *sql.DB {
	t.Helper()
	conn := opened(t)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

func exec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// person adds a parent of this name, linked to the hub.
func person(t *testing.T, conn *sql.DB, name string) {
	t.Helper()
	exec(t, conn, `INSERT INTO users (name, is_admin, wants_reminders, is_active, email_from_hub, created_at, hub_id)
		SELECT ?, 1, 0, 1, 0, '2026-10-01 10:00:00.000000', COALESCE(MAX(hub_id), 0) + 1 FROM users`, name)
}

func count(t *testing.T, conn *sql.DB, table string) (n int) {
	t.Helper()
	if err := conn.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// python are the statements scripts/python-values.py found in a database Python made: "fresh" or "upgraded".
func python(t *testing.T, which string) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var found map[string][]string
	if err := json.Unmarshal(raw, &found); err != nil || len(found[which]) == 0 {
		t.Fatalf("%s: %v", which, err)
	}
	return found[which]
}

// statements are the statements a database was made with, as SQLite keeps them.
func statements(t *testing.T, conn *sql.DB) (found []string) {
	t.Helper()
	rows, err := conn.Query(`SELECT sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		found = append(found, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// wantSettings: one settings row, with models.Settings' defaults.
func wantSettings(t *testing.T, conn *sql.DB) {
	t.Helper()
	var id, days, rows int
	var at, address string
	err := conn.QueryRow(`SELECT id, followup_days, reminder_time, inbound_address,
		(SELECT count(*) FROM settings) FROM settings`).Scan(&id, &days, &at, &address, &rows)
	if err != nil || id != 1 || days != 10 || at != "07:00" || address != "" || rows != 1 {
		t.Errorf("settings: id %d, %d days, %q, %q, %d rows, %v", id, days, at, address, rows, err)
	}
	var others int
	err = conn.QueryRow(`SELECT count(*) FROM settings WHERE coalesce(last_reminder_date, last_reminder_attempt_at,
		last_reminder_sent_at, last_reminder_error, last_inbound_at, last_inbound_error) IS NOT NULL`).Scan(&others)
	if err != nil || others != 0 {
		t.Errorf("the settings' other columns: %d, %v", others, err)
	}
}

// The database Go makes is the one SQLAlchemy's create_all makes, with the settings row.
func TestFreshSchemaMatchesPython(t *testing.T) {
	conn := ready(t)
	want := python(t, "fresh")
	// What this backend has added since
	for i, s := range want {
		if strings.HasPrefix(s, "CREATE TABLE applications ") {
			want[i] = strings.Replace(s, "created_by INTEGER,", "created_by INTEGER,\n\tsnoozed_until DATE,", 1)
		}
		if strings.HasPrefix(s, "CREATE TABLE users ") {
			want[i] = strings.Replace(s, "created_at DATETIME NOT NULL,", "created_at DATETIME NOT NULL,\n\tlast_reminder_sent_at DATETIME,\n\tcalendar_token VARCHAR(43),", 1)
		}
	}
	if got := statements(t, conn); !slices.Equal(got, want) {
		t.Errorf("schema differs from Python's\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	wantSettings(t, conn)
}

// A database upgrade.py has brought up to date has its columns in another order and hub_id unique by an index.
func TestOpensAnUpgradedDatabase(t *testing.T) {
	conn := opened(t)
	for _, s := range python(t, "upgraded") {
		exec(t, conn, s)
	}
	exec(t, conn, `INSERT INTO users (name, is_admin, email, wants_reminders, created_at, hub_id)
		VALUES ('Papa', 1, 'papa@example.ch', 1, '2026-10-01 10:00:00', 7)`)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	before := statements(t, conn)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	if after := statements(t, conn); !slices.Equal(after, before) {
		t.Errorf("the schema changed: %q", after)
	}
	wantSettings(t, conn)
	if n := count(t, conn, "users"); n != 1 {
		t.Errorf("%d users", n)
	}
}

// A database of before the snooze gets its column at the start, and keeps its applications.
func TestSetupAddsTheAddedColumns(t *testing.T) {
	conn := opened(t)
	for _, s := range python(t, "fresh") {
		exec(t, conn, s)
	}
	exec(t, conn, `INSERT INTO applications (company, position, location, contact_name, contact_email, contact_phone,
		posting_url, channel, notes, mail_tag, archived, created_at)
		VALUES ('Migros', '', '', '', '', '', '', 'email', '', 'abcd', 0, '2026-10-01 10:00:00.000000')`)
	for range 2 {
		if err := db.Setup(conn); err != nil {
			t.Fatal(err)
		}
		if n := count(t, conn, "applications WHERE company = 'Migros' AND snoozed_until IS NULL"); n != 1 {
			t.Errorf("%d applications", n)
		}
		if n := count(t, conn, "pragma_table_info('users') WHERE name = 'last_reminder_sent_at'"); n != 1 {
			t.Errorf("%d columns for the last reminder", n)
		}
		if n := count(t, conn, "pragma_table_info('users') WHERE name = 'calendar_token'"); n != 1 {
			t.Errorf("%d columns for the calendar's link", n)
		}
	}
}

// refused: Setup says no, names each of these, and writes nothing.
func refused(t *testing.T, conn *sql.DB, names ...string) {
	t.Helper()
	before := statements(t, conn)
	err := db.Setup(conn)
	if err == nil {
		t.Errorf("Setup took it, want an error naming %q", names)
		return
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Setup = %v, want it to name %q", err, name)
		}
	}
	if after := statements(t, conn); !slices.Equal(after, before) {
		t.Errorf("the refused database changed: %q", after)
	}
}

func TestSetupRefusesAnotherSchema(t *testing.T) {
	for _, c := range []struct {
		name    string
		changes []string
		names   []string
	}{
		{"the PIN days", []string{"ALTER TABLE users ADD COLUMN pin_hash VARCHAR"}, []string{"users", "pin_hash"}},
		{"without theme", []string{"ALTER TABLE users DROP COLUMN theme"}, []string{"users", "theme"}},
		{"a missing table", []string{"DROP TABLE suggestions"}, []string{"suggestions"}},
		{"without theme and snooze", []string{"ALTER TABLE users DROP COLUMN theme",
			"ALTER TABLE applications DROP COLUMN snoozed_until"}, []string{"users", "theme"}},
		{"an unknown table", []string{"CREATE TABLE things (id INTEGER)"}, []string{"things"}},
		{"an unknown column", []string{"ALTER TABLE applications ADD COLUMN salary INTEGER"}, []string{"applications", "salary"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := ready(t)
			// The refusal comes before the settings row
			exec(t, conn, "DELETE FROM settings")
			for _, change := range c.changes {
				exec(t, conn, change)
			}
			refused(t, conn, c.names...)
			if n := count(t, conn, "settings"); n != 0 {
				t.Errorf("%d settings rows written", n)
			}
		})
	}
	// hub_id that two people could share
	for name, index := range map[string]string{
		"no index":       "",
		"not unique":     "CREATE INDEX ix_users_hub_id ON users (hub_id)",
		"only with name": "CREATE UNIQUE INDEX ix_users_hub_id ON users (hub_id, name)",
		"only partly":    "CREATE UNIQUE INDEX ix_users_hub_id ON users (hub_id) WHERE is_active",
	} {
		t.Run(name, func(t *testing.T) {
			conn := opened(t)
			for _, s := range python(t, "upgraded") {
				exec(t, conn, s)
			}
			exec(t, conn, "DROP INDEX ix_users_hub_id")
			if index != "" {
				exec(t, conn, index)
			}
			refused(t, conn, "hub_id")
		})
	}
	t.Run("another app's", func(t *testing.T) {
		conn := opened(t)
		exec(t, conn, "CREATE TABLE things (id INTEGER)")
		refused(t, conn, "things", "users")
	})
}

func TestOpenRefusesWhatIsNoSQLiteFile(t *testing.T) {
	for _, u := range []string{"", "postgresql://user:secret@host/db", "sqlite://", "sqlite:///"} {
		_, err := db.Open(u)
		if err == nil {
			t.Errorf("Open(%q) worked", u)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("Open(%q) says %q: it has the password", u, err)
		}
	}
}

// What Python's SQLAlchemy writes for these values: the same bytes.
func TestStoredLikePython(t *testing.T) {
	// The relative URL the compose file sets
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0o755); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open("sqlite:///./data/jobs.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("data/jobs.db"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 20, 7, 5, 3, 400_000, time.UTC)
	day := stored.Date{Time: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)}
	exec(t, conn, `INSERT INTO suggestions (url, url_key, company, position, location, deadline, note, status,
		decline_reason, source, created_at) VALUES ('u', 'u', '', '', '', ?, '', 'open', '', 'app', ?)`,
		day, stored.Time{Time: at})
	var deadline, created string
	err = conn.QueryRow("SELECT CAST(deadline AS TEXT), CAST(created_at AS TEXT) FROM suggestions").Scan(&deadline, &created)
	if err != nil || deadline != "2026-12-14" || created != "2026-12-20 07:05:03.000400" {
		t.Errorf("stored %q, %q, %v", deadline, created, err)
	}
	var back stored.Time
	var backDay stored.Date
	err = conn.QueryRow("SELECT created_at, deadline FROM suggestions").Scan(&back, &backDay)
	if err != nil || !back.Equal(at) || !backDay.Equal(day.Time) {
		t.Errorf("read back %v, %v, %v", back.Time, backDay.Time, err)
	}
	// Python's text without the fraction reads too; a zone is written as UTC
	var plain stored.Time
	if err := plain.Scan("2026-12-20 07:05:03"); err != nil || !plain.Equal(at.Add(-400*time.Microsecond)) {
		t.Errorf("read %v, %v", plain.Time, err)
	}
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := (stored.Time{Time: at.In(zurich)}).Value(); v != "2026-12-20 07:05:03.000400" {
		t.Errorf("Value in Zurich = %v, want UTC", v)
	}
}

// Go doesn't link the people of before the hub by name (the Python backend does, at the first login): taken as it is,
// the first login would hide them all, with their addresses and reminders.
func TestSetupRefusesPeopleNeverLinkedToTheHub(t *testing.T) {
	const insert = `INSERT INTO users (name, is_admin, email, wants_reminders, is_active, email_from_hub, hub_id,
		created_at) VALUES (?, 0, 'kind@example.ch', 1, 1, 0, ?, '2026-10-01 10:00:00.000000')`
	// A database on today's schema with these hub ids, one person each (nil: none), and no settings row yet
	withPeople := func(t *testing.T, hubIDs ...any) (conn *sql.DB, path string) {
		t.Helper()
		dir := t.TempDir()
		conn, err := db.Open(url(dir))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if err := db.Setup(conn); err != nil {
			t.Fatal(err)
		}
		exec(t, conn, "DELETE FROM settings")
		for i, hubID := range hubIDs {
			exec(t, conn, insert, fmt.Sprintf("Kind %d", i), hubID)
		}
		return conn, filepath.Join(dir, "data", "jobs.db")
	}
	t.Run("none linked", func(t *testing.T) {
		conn, path := withPeople(t, nil, nil)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// What to do about it
		refused(t, conn, "Python", "log in")
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Errorf("the refused database changed (%v)", err)
		}
	})
	for name, hubIDs := range map[string][]any{"no people": nil, "one of them linked": {nil, 7, nil}} {
		t.Run(name, func(t *testing.T) {
			conn, _ := withPeople(t, hubIDs...)
			if err := db.Setup(conn); err != nil {
				t.Fatal(err)
			}
			wantSettings(t, conn)
		})
	}
}
