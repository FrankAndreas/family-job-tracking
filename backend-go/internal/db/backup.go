// From the budget's backend-go, c6e67bc.

package db

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Backup writes a consistent copy of the database of url (a sqlite:/// URL, as Open takes) to dest, or to out
// when dest is "-": SQLite's VACUUM INTO, which reads one snapshot while the server may go on writing (the update
// script's backup). The database is opened read-only and must exist; the copy is written next to dest
// first, so dest is either the whole copy or untouched.
func Backup(url, dest string, out io.Writer) error {
	path, err := fileOf(url)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	dir := os.TempDir()
	if dest != "-" {
		dir = filepath.Dir(dest)
	}
	tmp, err := os.MkdirTemp(dir, ".family-jobs-backup-")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer os.RemoveAll(tmp)
	copyPath := filepath.Join(tmp, "jobs.db")

	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Exec("VACUUM INTO ?", copyPath); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if dest != "-" {
		if err := os.Rename(copyPath, dest); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		return nil
	}
	f, err := os.Open(copyPath)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(out, f); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

// fileOf is the file of a database URL.
func fileOf(url string) (string, error) {
	path, ok := strings.CutPrefix(url, "sqlite:///")
	if !ok || path == "" || path == ":memory:" {
		return "", errNotSQLite(url)
	}
	return path, nil
}
