// From the budget's backend-go, c6e67bc.
package db_test

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
)

// backedUp is a database with Lena, her backup, and then her name changed to Mia.
func backedUp(t *testing.T) (u string, backup []byte) {
	t.Helper()
	u = withData(t)
	var buf bytes.Buffer
	if err := db.Backup(u, "-", &buf); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec(t, conn, "UPDATE users SET name = 'Mia'")
	return u, buf.Bytes()
}

func wantName(t *testing.T, u, want string) {
	t.Helper()
	conn, err := sql.Open("sqlite3", "file:"+pathOf(u)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var name string
	if err := conn.QueryRow("SELECT name FROM users").Scan(&name); err != nil || name != want {
		t.Errorf("the user is %q, %v; want %s", name, err, want)
	}
}

func pathOf(u string) string { return strings.TrimPrefix(u, "sqlite:///") }

// wantUntouched: what the file had when it was opened is still in it, however the database was replaced meanwhile.
func wantUntouched(t *testing.T, f *os.File, want []byte) {
	t.Helper()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(f); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the damaged file has %d bytes now, had %d (%v): a power cut could have left it so", len(got), len(want), err)
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func TestRestorePutsABackupBack(t *testing.T) {
	u, backup := backedUp(t)
	before := inode(t, pathOf(u))
	if err := db.Restore(u, "-", bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	wantName(t, u, "Lena")
	// The same file, so it keeps its owner and mode
	if after := inode(t, pathOf(u)); after != before {
		t.Errorf("inode %d, was %d", after, before)
	}
}

func TestRestoreFromAFileLeavesTheFileAlone(t *testing.T) {
	u, backup := backedUp(t)
	src := filepath.Join(t.TempDir(), "backup.db")
	if err := os.WriteFile(src, backup, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(u, src, nil); err != nil {
		t.Fatal(err)
	}
	wantName(t, u, "Lena")
	if after, err := os.ReadFile(src); err != nil || !bytes.Equal(after, backup) {
		t.Errorf("the backup changed: %v", err)
	}
	if err := db.Restore(u, src+".none", nil); err == nil {
		t.Error("a missing backup was restored")
	}
}

// The NAS script puts the backup from before an update back, also with the new image.
func TestRestoreTakesABackupOfBeforeTheSnooze(t *testing.T) {
	u, _ := backedUp(t)
	old := databaseWith(t, append(python(t, "fresh"), `INSERT INTO users (name, is_admin, wants_reminders, is_active,
		email_from_hub, created_at, hub_id) VALUES ('Lena', 1, 0, 1, 0, '2026-10-01 10:00:00.000000', 1)`)...)
	if err := db.Restore(u, "-", bytes.NewReader(old)); err != nil {
		t.Fatal(err)
	}
	wantName(t, u, "Lena")
	conn, err := db.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.Setup(conn); err != nil {
		t.Error(err)
	}
}

// databaseWith is the file of an SQLite database made by these statements.
func databaseWith(t *testing.T, statements ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "other.db")
	conn, err := db.Open("sqlite:///" + path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statements {
		exec(t, conn, s)
	}
	conn.Close()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// A text, a damaged file, another app's database and one that is not on today's schema are refused, and the database
// stays.
func TestRestoreRefusesWhatIsNoJobsDatabase(t *testing.T) {
	u, backup := backedUp(t)
	before, err := os.ReadFile(pathOf(u))
	if err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(backup)
	for i := 4096; i < len(damaged); i++ {
		damaged[i] = 0x5a
	}
	// A jobs database with these statements run on it
	changed := func(statements ...string) []byte {
		return databaseWith(t, append(python(t, "fresh"), statements...)...)
	}
	for name, content := range map[string][]byte{
		"nothing":            nil,
		"a text":             []byte("no database"),
		"half a backup":      backup[:len(backup)/2],
		"its first page":     backup[:4096],
		"a backup's header":  backup[:100],
		"a damaged file":     damaged,
		"a still zipped one": append([]byte{0x1f, 0x8b}, backup...),
		"an empty database":  databaseWith(t, "PRAGMA user_version = 1"),
		// The other family apps have users too
		"another app's":  databaseWith(t, "CREATE TABLE users (id VARCHAR)", "CREATE TABLE settings (id VARCHAR)"),
		"the PIN days":   changed("ALTER TABLE users ADD COLUMN pin_hash VARCHAR"),
		"without theme":  changed("ALTER TABLE users DROP COLUMN theme"),
		"without emails": changed("DROP TABLE attachments", "DROP TABLE events", "DROP TABLE emails"),
	} {
		if err := db.Restore(u, "-", bytes.NewReader(content)); err == nil {
			t.Errorf("%s was restored", name)
		}
		after, err := os.ReadFile(pathOf(u))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(after, before) {
			t.Fatalf("%s changed the database", name)
		}
	}
	wantName(t, u, "Mia")
}

// The backup comes back as it was taken.
func TestBackupRestore(t *testing.T) {
	u, backup := backedUp(t)
	wantName(t, u, "Mia")
	if err := db.Restore(u, "-", bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	wantName(t, u, "Lena")
	if users := lenas(t, pathOf(u)); users != 1 {
		t.Errorf("%d users", users)
	}
}

// The update script stops the backend first; if it didn't, the restore says so instead of reporting success.
func TestRestoreFailsWhileAnotherHoldsTheDatabase(t *testing.T) {
	u, backup := backedUp(t)
	conn, err := db.Open(u)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE users SET name = 'Nora'"); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(u, "-", bytes.NewReader(backup)); err == nil {
		t.Error("restored into a locked database")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wantCopies(t, u)
	wantName(t, u, "Nora")
}

// wantCopies: these are the contents of the copies kept of a damaged database, by name.
func wantCopies(t *testing.T, u string, want ...[]byte) {
	t.Helper()
	found, err := filepath.Glob(pathOf(u) + ".damaged-*")
	if err != nil || len(found) != len(want) {
		t.Fatalf("copies %q, %v; want %d", found, err, len(want))
	}
	for i, path := range found {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want[i]) {
			t.Errorf("%s isn't what was damaged: %v", path, err)
		}
	}
}

// After a failure the restore is the way back, also when nothing of the database can be read any more.
func TestRestoreReplacesADamagedDatabase(t *testing.T) {
	for name, damage := range map[string]func([]byte) []byte{
		"cut in half":        func(b []byte) []byte { return b[:len(b)/2] },
		"header overwritten": func(b []byte) []byte { return append(bytes.Repeat([]byte{'x'}, 100), b[100:]...) },
	} {
		t.Run(name, func(t *testing.T) {
			u, backup := backedUp(t)
			path := pathOf(u)
			whole, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			damaged := damage(whole)
			if err := os.WriteFile(path, damaged, 0o600); err != nil {
				t.Fatal(err)
			}
			// The new database takes the name when it is whole: a power cut leaves the one or the other
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatal(err)
			}
			old, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			// Left by a restore that was cut off
			if err := os.WriteFile(path+".restoring", []byte("half"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"-journal", "-wal", "-shm"} {
				if err := os.WriteFile(path+suffix, []byte("left over"+suffix), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Restore(u, "-", bytes.NewReader(backup)); err != nil {
				t.Fatal(err)
			}
			wantName(t, u, "Lena")
			// Under the names SQLite looks for beside the copy; it makes the -shm itself
			wantCopies(t, u, damaged, []byte("left over-journal"), []byte("left over-wal"))
			wantUntouched(t, old, damaged)
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
				t.Errorf("%v, %v", info.Mode(), err)
			}
			for _, suffix := range []string{"-journal", "-wal", "-shm", ".restoring"} {
				if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
					t.Errorf("%s: %v, want it gone", suffix, err)
				}
			}
		})
	}
}

// Until the new database is there the damaged one keeps its journal: here it can't be written.
func TestAFailedReplacementLeavesADamagedDatabaseAsItWas(t *testing.T) {
	u, backup := backedUp(t)
	path := pathOf(u)
	for name, content := range map[string]string{path: "damaged", path + "-journal": "left over"} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// In the way of the new file
	if err := os.MkdirAll(filepath.Join(path+".restoring", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(u, "-", bytes.NewReader(backup)); err == nil {
		t.Fatal("restored")
	}
	for name, want := range map[string]string{path: "damaged", path + "-journal": "left over"} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

// A database that is a link stays one.
func TestRestoreReplacesADamagedDatabaseBehindALink(t *testing.T) {
	u, backup := backedUp(t)
	path := pathOf(u)
	real := filepath.Join(t.TempDir(), "real.db")
	if err := os.WriteFile(real, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(path), os.Symlink(real, path)); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(u, "-", bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	wantName(t, u, "Lena")
	if to, err := os.Readlink(path); err != nil || to != real {
		t.Errorf("link to %q, %v", to, err)
	}
}

// What can't be used as a backup never costs a damaged database, which may still be repaired.
func TestARefusedBackupLeavesADamagedDatabaseAlone(t *testing.T) {
	u, backup := backedUp(t)
	if err := os.WriteFile(pathOf(u), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(u, "-", bytes.NewReader(backup[:len(backup)/2])); err == nil {
		t.Error("half a backup was restored")
	}
	if got, err := os.ReadFile(pathOf(u)); err != nil || string(got) != "damaged" {
		t.Errorf("the database is %q, %v", got, err)
	}
	wantCopies(t, u)
}

// Not being allowed to read or write the database isn't damage.
func TestRestoreLeavesADatabaseItMayNotOpenAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("root may open everything: run the tests as an ordinary user, as scripts/go-dev.sh does")
	}
	for _, mode := range []os.FileMode{0, 0o400} {
		u, backup := backedUp(t)
		content := []byte("damaged")
		if mode == 0 {
			content, _ = os.ReadFile(pathOf(u))
		}
		if err := os.WriteFile(pathOf(u), content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(pathOf(u), mode); err != nil {
			t.Fatal(err)
		}
		if err := db.Restore(u, "-", bytes.NewReader(backup)); err == nil {
			t.Errorf("mode %o: restored", mode)
		}
		if err := os.Chmod(pathOf(u), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(pathOf(u)); err != nil || !bytes.Equal(got, content) {
			t.Errorf("mode %o: the database changed: %v", mode, err)
		}
		wantCopies(t, u)
	}
}
