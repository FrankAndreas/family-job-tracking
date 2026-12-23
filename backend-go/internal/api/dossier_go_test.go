package api_test

// Go only: what the dossier and the documents must do beside what Python's tests say.

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-hub/go/pictures"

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

// A document that fails for no fault of its own stays listed in the preview, and no dossier without it is downloaded.
func TestAFailureThatIsNotTheDocumentsFault(t *testing.T) {
	decrypt := func(then string) string {
		return `for last; do :; done
case "$*" in *--decrypt*Heikel*) ` + then + ` ;; esac; exec "$real" "$@"`
	}
	for name, breaks := range map[string]func(*testing.T, *apitest.World, map[string]any){
		"time limit": func(t *testing.T, w *apitest.World, _ map[string]any) {
			standIn(t, w, decrypt("exec sleep 60"))
			w.Dossier.Runner.Timeout = 2 * time.Second
		},
		"memory": func(t *testing.T, w *apitest.World, _ map[string]any) {
			standIn(t, w, decrypt(`echo "qpdf: std::bad_alloc" >&2; exit 2`))
		},
		"a signal": func(t *testing.T, w *apitest.World, _ map[string]any) { standIn(t, w, decrypt("kill -KILL $$")) },
		"output limit": func(t *testing.T, w *apitest.World, _ map[string]any) {
			standIn(t, w, decrypt(`exec yes > "$last"`))
			w.Dossier.Runner.MaxOutput = 1 << 20
		},
		"a full disk": func(t *testing.T, w *apitest.World, _ map[string]any) {
			// The real qpdf, whose writes fail: it says nothing and exits 0
			standIn(t, w, decrypt(`trap '' XFSZ; exec prlimit --fsize=300 -- "$real" "$@"`))
		},
		"too many open files": func(t *testing.T, w *apitest.World, _ map[string]any) {
			standIn(t, w, decrypt(`echo "qpdf: x: Too many open files" >&2; exit 2`))
		},
		"memory for one object": func(t *testing.T, w *apitest.World, _ map[string]any) {
			standIn(t, w, decrypt(warning("object 20/0: error reading object: std::bad_alloc")))
		},
		"the disk for one object": func(t *testing.T, w *apitest.World, _ map[string]any) {
			// As qpdf 12.2.0 says it where a read fails
			standIn(t, w, decrypt(`eval "src=\${$(($#-1))}"; "$real" "$@"; echo "WARNING: $src (offset 276): read 128 bytes" >&2; exit 3`))
		},
		"a file that can't be opened": func(t *testing.T, w *apitest.World, d map[string]any) {
			if err := os.Chmod(filepath.Join(w.FilesDir, storedPath(t, w, d)), 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, admins := signedIn(t)
			addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
			breaks(t, w, addPDF(t, admins, "h.pdf", apitest.Pages(2), "Heikel"))
			wantNotMade(t, admins, "Heikel")
		})
	}
	for name, breaks := range map[string]func(*testing.T, *apitest.World, map[string]any){
		"a conversion that fails": func(_ *testing.T, w *apitest.World, _ map[string]any) {
			w.Dossier.Fit = func(context.Context, string, pictures.FitOptions) ([]byte, error) {
				return nil, errors.New("libvips: out of order")
			}
		},
		"a photo that can't be opened": func(t *testing.T, w *apitest.World, d map[string]any) {
			if err := os.Chmod(filepath.Join(w.FilesDir, storedPath(t, w, d)), 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, admins := signedIn(t)
			addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
			photo := add(t, admins, "h.png", apitest.PNG(t, apitest.Picture(40, 30, nil)), "image/png", "", "Heikel")
			breaks(t, w, photo)
			wantNotMade(t, admins, "Heikel")
		})
	}
}

// warning makes a stand-in run qpdf, say this warning of the file it read, and end as qpdf does after one.
func warning(text string) string {
	return `eval "src=\${$(($#-1))}"; "$real" "$@"; echo "WARNING: $src: ` + text + `" >&2; exit 3`
}

func wantNotMade(t *testing.T, c *apitest.Client, title string) {
	t.Helper()
	info := preview(t, c)
	if !slices.Equal(info.titles(), []string{"OK"}) || len(info.Skipped) != 1 || info.Skipped[0].Title != title ||
		info.Skipped[0].Reason != "konnte gerade nicht verarbeitet werden" {
		t.Errorf("preview %+v", info)
	}
	got := download(c)
	want := `"` + title + `" konnte nicht ins Dossier aufgenommen werden. ` +
		`Versuche es nochmals oder nimm die Unterlage aus dem Dossier.`
	if got.Status != 500 || got.Header.Get("Content-Type") != "application/json" || got.Detail() != want {
		t.Errorf("download %d %v %s", got.Status, got.Header, got.Body)
	}
}

// The file's own fault: left out in both, with its reason.
func TestTheDocumentsOwnFaultLeavesItOut(t *testing.T) {
	_, admins := signedIn(t)
	addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
	addPDF(t, admins, "l.pdf", apitest.Encrypted(t, apitest.Pages(1), "geheim", "geheim"), "Gesperrt")
	addPDF(t, admins, "x.pdf", []byte("%PDF-1.4 kaputt %%EOF"), "Kaputt")
	add(t, admins, "f.jpg", []byte("kein Foto"), "image/jpeg", "", "Foto")
	info := preview(t, admins)
	reasons := map[string]string{}
	for _, skipped := range info.Skipped {
		reasons[skipped.Title] = skipped.Reason
	}
	want := map[string]string{
		"Gesperrt": "passwortgeschützt", "Kaputt": "PDF nicht lesbar", "Foto": "Bild zu gross oder nicht lesbar",
	}
	if !maps.Equal(reasons, want) {
		t.Errorf("%v", reasons)
	}
	if got := sizes(t, download(admins).Want(200).Body); len(got) != 1 {
		t.Errorf("%d pages", len(got))
	}
}

// A merge that fails belongs to no document: a plain 500 in both.
func TestAFailedMergeIsAPlain500(t *testing.T) {
	w, admins := signedIn(t)
	addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
	standIn(t, w, `case "$*" in *--empty*) echo "qpdf: std::bad_alloc" >&2; exit 2 ;; esac; exec "$real" "$@"`)
	for _, path := range []string{"/api/documents/dossier", "/api/documents/dossier.pdf"} {
		if got := admins.Get(path); got.Status != 500 || string(got.Body) != "Internal Server Error" {
			t.Errorf("%s: %d %s", path, got.Status, got.Body)
		}
	}
}
