package api_test

// The export's answer, and what it leaves in the temporary folder.

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
)

func TestExportLeavesNoTemporaryFile(t *testing.T) {
	w, me := signedIn(t)
	w.Clock.Set(time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC))
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	empty := func(when string) {
		t.Helper()
		if left := storedFiles(t, tmp); len(left) != 0 {
			t.Errorf("%s: left %v", when, left)
		}
	}
	answer := me.Get("/api/export").Want(200)
	empty("after an export")
	for name, want := range map[string]string{
		"Content-Type":   "application/zip",
		"Content-Length": strconv.Itoa(len(answer.Body)),
		// The local day, which is the next one
		"Content-Disposition": `attachment; filename="bewerbungen-export-2027-01-01.zip"`,
	} {
		if got := answer.Header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}

	// The client hangs up
	gone, hangUp := context.WithCancel(context.Background())
	hangUp()
	request := httptest.NewRequest("GET", "/api/export", nil).WithContext(gone)
	for name, value := range w.Login(admin) {
		request.Header.Set(name, value)
	}
	w.Handler.ServeHTTP(httptest.NewRecorder(), request)
	empty("after a client that hung up")

	// The disk fills up: an error, not a ZIP that is cut off
	before := files.Writer
	t.Cleanup(func() { files.Writer = before })
	met := 0
	files.Writer = func(f *os.File) io.Writer {
		if ok, _ := filepath.Match("family-jobs-export-*.zip", filepath.Base(f.Name())); !ok {
			return f
		}
		met++
		return &fullDisk{file: f, room: 100}
	}
	refused := me.Get("/api/export").Want(500)
	if met != 1 || strings.HasPrefix(string(refused.Body), "PK") {
		t.Errorf("%d files met the full disk: %q", met, refused.Body)
	}
	empty("after a full disk")
}

// What a killed app left of an export goes at the start; nothing else does.
func TestLeftExportsAreRemoved(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	left := write("family-jobs-export-123.zip")
	kept := []string{write("family-jobs-export-123"), write("notes.zip"), write("other-family-jobs-export-1.zip")}
	api.RemoveLeftExports()
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("the left export is there: %v", err)
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
}

// A second export while one is on its way is refused, and possible afterwards.
func TestOneExportAtATime(t *testing.T) {
	w, me := signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	w.AddEvent(w.Login(admin), app["id"], apitest.Event{Files: []apitest.File{pdfFile("cv.pdf", "x")}})
	entered, release := make(chan struct{}, 1), make(chan struct{})
	was := files.Writer
	t.Cleanup(func() { files.Writer = was })
	files.Writer = func(file *os.File) io.Writer {
		entered <- struct{}{}
		<-release
		return was(file)
	}
	first := make(chan int, 1)
	go func() { first <- me.Get("/api/export").Status }()
	<-entered
	wantRefusal(t, me.Get("/api/export"), 429, "Es läuft schon ein Export. Bitte warte, bis er fertig ist.")
	close(release)
	if code := <-first; code != 200 {
		t.Errorf("the first: %d", code)
	}
	me.Get("/api/export").Want(200)
}
