// Package export is export.py: readable files, all tables as CSV and the files folder, as one ZIP.
//
// The rows are read in one transaction, so they fit together; then the database is free while the ZIP is written.
package export

import (
	"archive/zip"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
)

// Exporter makes the export of this database and files folder.
type Exporter struct {
	DB *sql.DB
	// Dir is the files folder
	Dir  string
	Zone *time.Location
	// listed is called between listing the files and reading them; for the tests
	listed func()
}

type namedCSV struct{ name, content string }

// read is the CSV files, made from one state of the database.
func (e *Exporter) read(ctx context.Context) ([]namedCSV, error) {
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := readRecords(ctx, q.New(tx))
	if err != nil {
		return nil, err
	}
	raw := make([]namedCSV, 0, len(Tables))
	for _, table := range Tables {
		content, err := rawTable(ctx, tx, table)
		if err != nil {
			return nil, err
		}
		raw = append(raw, namedCSV{table.Name + ".csv", content})
	}
	// Only the settings row can have been made
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return append([]namedCSV{
		{"uebersicht.csv", e.overview(rows)}, {"zeitleiste.csv", e.timeline(rows)},
		{"vorschlaege.csv", e.suggestions(rows)}, {"unterlagen.csv", e.documents(rows)},
	}, raw...), nil
}

// Write writes the ZIP. An error means that what was written is no export; ctx ends the writing.
func (e *Exporter) Write(ctx context.Context, w io.Writer) error {
	// The read finishes on its own; only the writing stops with the client
	csvs, err := e.read(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	archive := zip.NewWriter(w)
	now := time.Now().In(e.Zone)
	for _, file := range csvs {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: file.name, Method: zip.Deflate, Modified: now})
		if err == nil {
			_, err = io.WriteString(entry, file.content)
		}
		if err != nil {
			return err
		}
	}
	if err := e.addFiles(ctx, archive); err != nil {
		return err
	}
	return archive.Close()
}

// list is the files folder's files and links, in the order of sorted(root.rglob("*")): part by part of the path. A
// folder that can't be read is an error (Python passes it over, and the export lacks its files).
func list(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case entry.IsDir() || path == root:
			return nil
		}
		rel, err := filepath.Rel(root, path)
		found = append(found, filepath.ToSlash(rel))
		return err
	})
	return found, err
}

func (e *Exporter) addFiles(ctx context.Context, archive *zip.Writer) error {
	root, err := filepath.EvalSymlinks(e.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// A file that is moved meanwhile, as when a mail is assigned, may be missed under both its names. So the folder is
	// listed again until nothing is new; at some point the export ends, however busy the app is
	added := added{names: map[string]bool{}, files: map[fileID]bool{}}
	for pass := range 5 {
		found, err := list(root)
		if err != nil {
			return err
		}
		if e.listed != nil {
			e.listed()
		}
		before := len(added.names)
		for _, rel := range found {
			if err := ctx.Err(); err != nil {
				return err
			}
			if added.names[rel] {
				continue
			}
			if err := e.addFile(ctx, archive, root, rel, added, pass > 0); err != nil {
				return err
			}
		}
		if pass > 0 && len(added.names) == before {
			return nil
		}
	}
	return nil
}

// added are the names in the archive and the files behind them, which keep their number when they are moved.
type added struct {
	names map[string]bool
	files map[fileID]bool
}

type fileID struct{ dev, ino uint64 }

func idOf(info fs.FileInfo) (id fileID) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		id = fileID{uint64(stat.Dev), stat.Ino}
	}
	return id
}

// gone: there is no file (any more), or a link that leads to none.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
}

// addFile adds one listed file. What is gone by now, or is no file, is left out; when the folder is listed again, also
// a file that is in the archive under its name from before.
func (e *Exporter) addFile(ctx context.Context, archive *zip.Writer, root, rel string, added added, again bool) error {
	path := filepath.Join(root, rel)
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		// A link is taken only to a file of the folder
		if path, err = (files.Store{Dir: root}).Absolute(rel); err != nil {
			slog.Warn("A link that leads out of the files folder is not exported")
			return nil
		}
		info, err = os.Stat(path)
	}
	if gone(err) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	file, err := os.Open(path)
	if gone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	if again && added.files[idOf(info)] {
		return nil
	}
	added.names[rel], added.files[idOf(info)] = true, true
	// A ZIP dates nothing before 1980
	modified := info.ModTime().In(e.Zone)
	if first := time.Date(1980, 1, 1, 0, 0, 0, 0, e.Zone); modified.Before(first) {
		modified = first
	}
	header := &zip.FileHeader{Name: "files/" + rel, Method: zip.Deflate, Modified: modified}
	header.SetMode(info.Mode())
	entry, err := archive.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, contextReader{ctx, file})
	return err
}

// contextReader stops a long copy when ctx ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
