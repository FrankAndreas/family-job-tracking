// From the budget's backend-go, c6e67bc.

package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Restore puts a backup back into the database of url: the file src, or what in has when src is "-". The backup is
// checked as a whole first, then copied in one transaction (SQLite's online-backup API) into the database's own file,
// which so keeps its owner. A database too damaged for that is kept as a copy beside it and replaced by a new file. After an error the
// database is as it was. The server should be stopped.
func Restore(url, src string, in io.Reader) error {
	path, err := fileOf(url)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	// SQLite has the journal beside the file itself, not beside a link to it
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if src != "-" {
		f, err := os.Open(src)
		if err != nil {
			return fmt.Errorf("restore: %w", err)
		}
		defer f.Close()
		in = f
	}
	tmp, err := os.MkdirTemp("", ".family-jobs-restore-")
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	defer os.RemoveAll(tmp)
	copyPath := filepath.Join(tmp, "jobs.db")
	if err := save(copyPath, in); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := check(copyPath); err != nil {
		return fmt.Errorf("restore: the backup can't be used: %w", err)
	}
	// Copied before SQLite opens the database: it removes a journal or log it can't use
	aside := filepath.Join(tmp, "aside")
	if err := copyCompanions(aside, path); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	err = copyInto(url, copyPath)
	if isDamage(err) {
		// The backup was read as a whole above: the damage is the database's
		err = replaceDamaged(path, copyPath, aside)
	}
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	warnUnlinked(copyPath)
	return nil
}

// warnUnlinked says when the database just restored from the file at path is one serve will refuse (checkLinked): the
// restore stands, as such a backup is what the last Python image needs to link its people.
func warnUnlinked(path string) {
	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		slog.Warn("The restored database could not be checked", "error", err)
		return
	}
	defer conn.Close()
	if err := checkLinked(conn); err != nil {
		slog.Warn("The database is restored, but this backend will not start with it", "reason", err)
	}
}

func save(path string, in io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, in); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// check tells whether the file is a whole SQLite database of the family jobs, on today's schema or one that only
// lacks added columns, which the next start adds. A backup of another schema is refused.
func check(path string) error {
	magic := []byte("SQLite format 3\x00")
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, len(magic))
	// Too short a file is none either
	if _, err := io.ReadFull(f, head); err != nil || !bytes.Equal(head, magic) {
		return errors.New("not an SQLite database")
	}
	conn, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer conn.Close()
	var found string
	if err := conn.QueryRow("PRAGMA quick_check(1)").Scan(&found); err != nil {
		return err
	}
	if found != "ok" {
		return fmt.Errorf("damaged: %s", found)
	}
	return checkSchema(conn)
}

// copyInto replaces the content of url's database by that of the file.
func copyInto(url, path string) error {
	src, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := Open(url)
	if err != nil {
		return err
	}
	defer dst.Close()
	return withDriver(src, func(from *sqlite3.SQLiteConn) error {
		return withDriver(dst, func(to *sqlite3.SQLiteConn) error {
			backup, err := to.Backup("main", from, "main")
			if err != nil {
				return err
			}
			// All pages in one step: one transaction, which Finish rolls back unless it is done
			done, err := backup.Step(-1)
			if err == nil && !done {
				err = errors.New("the database is in use")
			}
			return errors.Join(err, backup.Finish())
		})
	})
}

// withDriver gives fn the driver's own connection, which has SQLite's online-backup API.
func withDriver(db *sql.DB, fn func(*sqlite3.SQLiteConn) error) error {
	conn, err := db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driver any) error { return fn(driver.(*sqlite3.SQLiteConn)) })
}

// isDamage tells the errors of a file SQLite can't read as a database from those of one it can't get at (locked, no
// permission).
func isDamage(err error) bool {
	var e sqlite3.Error
	if !errors.As(err, &e) {
		return false
	}
	// The low byte: the rest is SQLite's extended code
	code := e.Code & 0xff
	return code == sqlite3.ErrCorrupt || code == sqlite3.ErrNotADB
}

// replaceDamaged puts the backup in the place of the database at path, which SQLite can't read. The new file is written
// beside it and takes its name when it is whole and on the disk, so a power cut leaves the one or the other. A copy of
// the damaged file stays, with its journal and log, which a repair may need: their copies are beside the name aside.
// After an error the database is as it was.
func replaceDamaged(path, backup, aside string) error {
	// Opened for writing: without the permission nothing is touched
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// SQLite finds them by these names beside the copy, too
	kept := path + ".damaged-" + time.Now().Format("20060102-150405")
	if err := errors.Join(save(kept, f), copyCompanions(kept, aside)); err != nil {
		return fmt.Errorf("keeping a copy of the damaged database: %w", err)
	}
	slog.Warn("The database is damaged and gets replaced; a copy is kept", "copy", kept)
	fresh := path + ".restoring"
	err = writeLike(f, fresh, backup)
	if err == nil {
		// The journal and the log belong to the damaged content: SQLite would apply them to the new one. So they are gone
		// for good before the new one is there
		err = removeCompanions(path)
		syncFolder(path)
	}
	if err == nil {
		err = os.Rename(fresh, path)
	}
	if err != nil {
		// SQLite may have removed them already when it was asked first
		return errors.Join(err, removeIfThere(fresh), removeCompanions(path), copyCompanions(path, kept))
	}
	syncFolder(path)
	return nil
}

// writeLike writes the content of the file src to the new file at path, with the rights and the owner of old.
func writeLike(old *os.File, path, src string) error {
	// Left by a restore that was cut off
	if err := removeIfThere(path); err != nil {
		return err
	}
	from, err := os.Open(src)
	if err != nil {
		return err
	}
	defer from.Close()
	if err := save(path, from); err != nil {
		return err
	}
	info, err := old.Stat()
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); ok {
		// Only root may give a file away. Otherwise it belongs to this user, who runs the server, too
		if err := os.Chown(path, int(owner.Uid), int(owner.Gid)); err != nil {
			slog.Warn("The restored database has another owner than before", "error", err)
		}
	}
	return os.Chmod(path, info.Mode().Perm())
}

// syncFolder has the names in the folder of the file at path on the disk, as they are now. Where that can't be done the
// restore goes on: only a power cut in this moment would matter.
func syncFolder(path string) {
	folder, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = errors.Join(folder.Sync(), folder.Close())
	}
	if err != nil {
		slog.Warn("The folder can't be synced", "error", err)
	}
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// removeCompanions removes the files SQLite keeps beside the database at path.
func removeCompanions(path string) error {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if err := removeIfThere(path + suffix); err != nil {
			return err
		}
	}
	return nil
}

// copyCompanions copies the journal and the log of the database at src, those there are, to the same names beside dest. The
// -shm isn't needed: SQLite makes it from the log.
func copyCompanions(dest, src string) error {
	for _, suffix := range []string{"-journal", "-wal"} {
		from, err := os.Open(src + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := errors.Join(save(dest+suffix, from), from.Close()); err != nil {
			return err
		}
	}
	return nil
}
