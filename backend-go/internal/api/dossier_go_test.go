package api_test

// Go only: what the dossier and the documents must do beside what Python's tests say.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

func command(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := osexec.Command(name, args...).CombinedOutput()
	return string(out), err
}

// stuck makes qpdf say that it started, on the channel given back, and then wait.
func stuck(t *testing.T, w *apitest.World) <-chan struct{} {
	t.Helper()
	pipe := filepath.Join(t.TempDir(), "started")
	if out, err := command(t, "mkfifo", pipe); err != nil {
		t.Fatal(out, err)
	}
	standIn(t, w, "echo > "+pipe+"; exec sleep 60")
	started := make(chan struct{})
	go func() {
		// Opening a pipe waits for its writer
		if _, err := os.ReadFile(pipe); err == nil {
			close(started)
		}
	}()
	return started
}

// ask sends a request that can be given up; the channel is closed when it is answered.
func ask(ctx context.Context, w *apitest.World, headers apitest.Headers, path string) <-chan *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		w.Handler.ServeHTTP(answer, request)
		done <- answer
	}()
	return done
}

func within[T any](t *testing.T, channel <-chan T, wait time.Duration, what string) T {
	t.Helper()
	select {
	case got := <-channel:
		return got
	case <-time.After(wait):
		t.Fatal(what)
		panic("unreachable")
	}
}

func TestAppAnswersWhileADossierIsBuilt(t *testing.T) {
	w, admins := signedIn(t)
	addPDF(t, admins, "a.pdf", apitest.Pages(1), "")
	started := stuck(t, w)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	headers := w.Login(admin)
	building := ask(ctx, w, headers, "/api/documents/dossier")
	within(t, started, 10*time.Second, "qpdf never started")
	// The list reads the database: no connection is held
	listedMeanwhile := ask(t.Context(), w, headers, "/api/documents")
	if got := within(t, listedMeanwhile, time.Second, "the list waits for the dossier"); got.Code != 200 {
		t.Error(got.Code)
	}
	cancel()
	within(t, building, 10*time.Second, "the preview didn't stop")
}

func TestAbandonedPreviewStops(t *testing.T) {
	w, admins := signedIn(t)
	addPDF(t, admins, "a.pdf", apitest.Pages(1), "")
	started := stuck(t, w)
	ctx, cancel := context.WithCancel(t.Context())
	headers := w.Login(admin)
	first := ask(ctx, w, headers, "/api/documents/dossier")
	within(t, started, 10*time.Second, "qpdf never started")
	// A second one waits its turn, and gives it up
	waiting, leave := context.WithCancel(t.Context())
	second := ask(waiting, w, headers, "/api/documents/dossier.pdf")
	leave()
	within(t, second, 10*time.Second, "the waiting request didn't leave the queue")
	cancel()
	within(t, first, 10*time.Second, "the running qpdf wasn't stopped")
	// The place in the queue is free again
	w.Dossier.Runner.Command = ""
	if got := preview(t, admins); got.Pages != 1 {
		t.Errorf("%+v", got)
	}
}

// A document that changes its category while the dossier is made is found at its new place, a deleted one is gone.
func TestADocumentMovedWhileTheDossierIsMade(t *testing.T) {
	for _, change := range []string{"moved", "deleted"} {
		w, admins := signedIn(t)
		// Made in this order: letter, then report
		addPDF(t, admins, "a.pdf", apitest.PDF("eins"), "A")
		add(t, admins, "l.pdf", apitest.PDF("Brief"), "application/pdf", "letter", "L")
		dir := t.TempDir()
		started, goOn := filepath.Join(dir, "started"), filepath.Join(dir, "go")
		for _, pipe := range []string{started, goOn} {
			if out, err := command(t, "mkfifo", pipe); err != nil {
				t.Fatal(out, err)
			}
		}
		// The first document waits until the second is changed
		standIn(t, w, `case "$*" in *--decrypt*_brief_*|*--decrypt*motivationsschreiben*) if [ ! -e `+dir+`/done ]; then
touch `+dir+`/done; echo > `+started+`; cat `+goOn+` >/dev/null; fi ;; esac; exec "$real" "$@"`)
		headers := w.Login(admin)
		building := ask(t.Context(), w, headers, "/api/documents/dossier")
		if _, err := os.ReadFile(started); err != nil {
			t.Fatal(err)
		}
		report := listed(admins)[1]
		if change == "moved" {
			admins.Patch(docPath(report), map[string]any{"category": "other"}).Want(200)
		} else {
			admins.Delete(docPath(report)).Want(204)
		}
		if err := os.WriteFile(goOn, []byte("go\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := within(t, building, 10*time.Second, "no answer")
		body := got.Body.String()
		if got.Code != 200 || !strings.Contains(body, `"skipped":[]`) ||
			strings.Contains(body, `"title":"A"`) != (change == "moved") {
			t.Errorf("%s: %d %s", change, got.Code, body)
		}
	}
}

func TestUploadWithoutItsFields(t *testing.T) {
	_, admins := signedIn(t)
	got := admins.PostForm("/api/documents", nil).Want(422).Detail().([]any)
	var missing []string
	for _, item := range got {
		missing = append(missing, item.(map[string]any)["loc"].([]any)[1].(string))
	}
	if !slices.Equal(missing, []string{"file", "category"}) {
		t.Error(missing)
	}
}

func TestPatchRefusesAnEmptyTitleAndKeepsWhatIsNull(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, titled("Alt", ""))
	admins.Patch(docPath(d), map[string]any{"title": "  "}).Want(422)
	got := admins.Patch(docPath(d), map[string]any{"category": nil, "title": nil, "note": nil, "in_dossier": nil}).
		Want(200).JSON()
	wantValues(t, []any{got["category"], got["title"], got["note"], got["in_dossier"]}, "report", "Alt", "", true)
	// Outdated and into the dossier at once: it stays out
	got = admins.Patch(docPath(d), map[string]any{"outdated": true, "in_dossier": true}).Want(200).JSON()
	if got["in_dossier"] != false {
		t.Error(got)
	}
}

func TestEqualPositionsAreSpread(t *testing.T) {
	w, admins := signedIn(t)
	uploaded(t, admins, titled("A", ""))
	b := uploaded(t, admins, titled("B", ""))
	w.Exec("UPDATE documents SET position = 0")
	wantValues(t, move(t, admins, b, "up"), "B", "A")
}
