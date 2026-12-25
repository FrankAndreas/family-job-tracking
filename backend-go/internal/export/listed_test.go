package export

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A file that goes while the export runs is left out: the rest is a whole ZIP.
func TestAFileDeletedDuringTheExportIsLeftOut(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	e := &Exporter{Dir: dir, Zone: time.UTC, listed: func() {
		if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}}
	if err := e.addFiles(context.Background(), archive); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	read, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range read.File {
		names = append(names, file.Name)
	}
	if !slices.Equal(names, []string{"files/a.txt", "files/c.txt"}) {
		t.Errorf("%v", names)
	}
}

// A client that hung up stops the writing.
func TestACancelledExportIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Exporter{Dir: dir, Zone: time.UTC}).addFiles(ctx, zip.NewWriter(&bytes.Buffer{})); err == nil {
		t.Error("no error")
	}
}

// A file that is moved while the export runs is in it once, wherever it was moved to and from.
func TestAFileMovedDuringTheExportIsInIt(t *testing.T) {
	for _, c := range []struct{ from, to, want string }{
		{"b/x.txt", "a/x.txt", "files/a/x.txt"}, // moved away before it was read
		{"b/x.txt", "c/x.txt", "files/c/x.txt"},
	} {
		dir := t.TempDir()
		for _, folder := range []string{"a", "b", "c"} {
			if err := os.Mkdir(filepath.Join(dir, folder), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"a/first.txt", c.from} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		moves := 0
		names := exported(t, &Exporter{Dir: dir, Zone: time.UTC, listed: func() {
			if moves++; moves == 1 {
				if err := os.Rename(filepath.Join(dir, c.from), filepath.Join(dir, c.to)); err != nil {
					t.Fatal(err)
				}
			}
		}})
		if want := []string{"files/a/first.txt", c.want}; !slices.Equal(names, want) {
			t.Errorf("%s to %s: %v", c.from, c.to, names)
		}
		// Moved after it was read: not a second time
		moves = 0
		names = exported(t, &Exporter{Dir: dir, Zone: time.UTC, listed: func() {
			if moves++; moves == 2 {
				if err := os.Rename(filepath.Join(dir, c.to), filepath.Join(dir, "later.txt")); err != nil {
					t.Fatal(err)
				}
			}
		}})
		if len(names) != 2 {
			t.Errorf("moved later: %v", names)
		}
	}
}

func exported(t *testing.T, e *Exporter) (names []string) {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	if err := errors.Join(e.addFiles(t.Context(), archive), archive.Close()); err != nil {
		t.Fatal(err)
	}
	read, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range read.File {
		names = append(names, file.Name)
	}
	return names
}
