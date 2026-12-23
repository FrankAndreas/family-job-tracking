// From the budget's backend-go, c6e67bc.
package db_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
)

func TestForeignKeysAreEnforced(t *testing.T) {
	conn := ready(t)
	var on int
	if err := conn.QueryRow("PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
		t.Fatalf("foreign_keys = %d, %v; want 1", on, err)
	}
	_, err := conn.Exec(`INSERT INTO events (application_id, occurred_at, type, note, created_at)
		VALUES (99, '2026-10-01 10:00:00.000000', 'note', '', '2026-10-01 10:00:00.000000')`)
	var sqlite sqlite3.Error
	if !errors.As(err, &sqlite) || sqlite.Code != sqlite3.ErrConstraint {
		t.Errorf("insert = %v, want a constraint error", err)
	}
}

// A later start keeps what the family set.
func TestStartUpTwice(t *testing.T) {
	conn := ready(t)
	exec(t, conn, "UPDATE settings SET followup_days = 3")
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	var days, rows int
	err := conn.QueryRow("SELECT followup_days, (SELECT count(*) FROM settings) FROM settings").Scan(&days, &rows)
	if err != nil || days != 3 || rows != 1 {
		t.Errorf("%d days in %d rows, %v", days, rows, err)
	}
}

// As in Python, the folder must be there: a mistyped path must not start an empty app.
func TestAMissingFolderIsAnError(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "new", "folder", "jobs.db"))
	if err == nil {
		conn.Close()
		t.Error("Open worked without the folder")
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder was made: %v", err)
	}
	// In memory, or not SQLite: nothing is created (and this backend takes neither)
	t.Chdir(t.TempDir())
	for _, url := range []string{"sqlite://", "postgresql://host/db"} {
		if conn, err := db.Open(url); err == nil {
			conn.Close()
			t.Errorf("Open(%q) worked", url)
		}
	}
	if found, err := os.ReadDir("."); err != nil || len(found) != 0 {
		t.Errorf("created %v, %v", found, err)
	}
}
