package export

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A file that goes while the export runs is left out, as in Python: the rest is a whole ZIP.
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
		if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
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
