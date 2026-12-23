package api_test

// What a power cut or a full disk leaves of an upload.

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
)

func TestLeftUploadsAreRemoved(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	write := func(path string) string {
		t.Helper()
		full := filepath.Join(tmp, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}
	write("family-jobs-upload-123")
	write("family-jobs-upload-456")
	kept := []string{
		write("family-jobs-upload"), write("other-family-jobs-upload-1"), write("notes.txt"),
		write("sub/family-jobs-upload-789"), write("family-jobs-upload-dir/file"),
	}
	link := filepath.Join(tmp, "family-jobs-upload-link")
	if err := os.Symlink(kept[2], link); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, link)
	api.RemoveLeftUploads()
	found := storedFiles(t, tmp)
	slices.Sort(found)
	slices.Sort(kept)
	if !slices.Equal(found, kept) {
		t.Errorf("left %v, want %v", found, kept)
	}
}

// fullDisk takes a few bytes and then none, as a disk that fills up.
type fullDisk struct {
	file *os.File
	room int
}

func (d *fullDisk) Write(p []byte) (int, error) {
	n := min(len(p), d.room)
	if _, err := d.file.Write(p[:n]); err != nil {
		return 0, err
	}
	d.room -= n
	if n < len(p) {
		return n, &os.PathError{Op: "write", Path: d.file.Name(), Err: syscall.ENOSPC}
	}
	return n, nil
}

// The disk fills up while the form is read into a temporary file, or while the file is stored.
func TestTheDiskFillsUpWhileAnUploadIsWritten(t *testing.T) {
	for name, pattern := range map[string]string{"temporary file": "family-jobs-upload-*", "stored file": "*.pdf"} {
		t.Run(name, func(t *testing.T) {
			w, me, events, tmp := scratch(t)
			written := 0
			before := files.Writer
			files.Writer = func(f *os.File) io.Writer {
				if ok, _ := filepath.Match(pattern, filepath.Base(f.Name())); !ok {
					return f
				}
				written++
				return &fullDisk{file: f, room: 3}
			}
			t.Cleanup(func() { files.Writer = before })
			me.PostForm(events, sent, apitest.File{Name: "a.pdf", Content: []byte("%PDF-1.4 invented")}).Want(500)
			if written != 1 {
				t.Fatalf("%d files met the full disk", written)
			}
			wantNothingKept(t, w, tmp)
		})
	}
}
