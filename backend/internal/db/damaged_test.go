// From the budget's backend-go, c6e67bc.
package db

import (
	"os"
	"path/filepath"
	"testing"
)

// A restore that fails midway leaves the damaged database, and puts its journal and log back.
func TestAFailingReplacementPutsTheDamagedDatabaseBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	// What belongs to it comes back with it
	contents := map[string]string{"": "damaged", "-journal": "its journal", "-wal": "its log"}
	for suffix, content := range contents {
		if err := os.WriteFile(path+suffix, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	aside := filepath.Join(t.TempDir(), "aside")
	if err := copyCompanions(aside, path); err != nil {
		t.Fatal(err)
	}
	if err := replaceDamaged(path, filepath.Join(t.TempDir(), "gone.db"), aside); err == nil {
		t.Error("no error without a backup")
	}
	for suffix, content := range contents {
		if got, err := os.ReadFile(path + suffix); err != nil || string(got) != content {
			t.Errorf("jobs.db%s is %q, %v; want %q", suffix, got, err, content)
		}
	}
}
