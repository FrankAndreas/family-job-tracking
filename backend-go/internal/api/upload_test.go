package api_test

// What holds for uploads and downloads beside the ported tests.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

func limitUploads(t *testing.T, limit int64) { api.SetUploadLimit(t, limit) }

var sent = url.Values{"type": {"sent"}, "occurred_at": {"2026-10-01T10:00:00"}}

// scratch is a world with an application, and its own folder for temporary files.
func scratch(t *testing.T) (w *apitest.World, me *apitest.Client, events, tmp string) {
	t.Helper()
	w, me = signedIn(t)
	app := w.CreateApplication(w.Login(admin), "Migros", nil)
	tmp = t.TempDir()
	t.Setenv("TMPDIR", tmp)
	return w, me, appPath(app) + "/events", tmp
}

// storedFiles are the files under dir.
func storedFiles(t *testing.T, dir string) []string {
	t.Helper()
	found := []string{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			found = append(found, path)
		}
		if os.IsNotExist(err) {
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func wantNothingKept(t *testing.T, w *apitest.World, tmp string) {
	t.Helper()
	wantRows(t, w, "events", 0)
	wantRows(t, w, "attachments", 0)
	if found := append(storedFiles(t, w.FilesDir), storedFiles(t, tmp)...); len(found) != 0 {
		t.Errorf("left %v", found)
	}
}

func TestAFileOfExactlyTheLimit(t *testing.T) {
	w, me, events, tmp := scratch(t)
	content := bytes.Repeat([]byte("x"), 25*1024*1024)
	me.PostForm(events, sent, apitest.File{Name: "a.bin", Content: append(content, 'x')}).Want(413)
	wantNothingKept(t, w, tmp)
	event := me.PostForm(events, sent, apitest.File{Name: "a.bin", Content: content},
		apitest.File{Name: "b.bin", Content: content}).Want(201).JSON()
	for _, attachment := range list(event["attachments"]) {
		info, err := os.Stat(filepath.Join(w.FilesDir, attachment["path"].(string)))
		if err != nil || info.Size() != int64(len(content)) || attachment["size"] != float64(len(content)) {
			t.Errorf("%v %v", attachment, err)
		}
	}
	if found := storedFiles(t, tmp); len(found) != 0 {
		t.Errorf("temporary files left %v", found)
	}
}

func TestUploadThatCannotBeStored(t *testing.T) {
	two := []apitest.File{pdfFile("a.pdf", "a"), pdfFile("b.pdf", "b")}
	t.Run("folder not writable", func(t *testing.T) {
		w, me, events, tmp := scratch(t)
		folder := filepath.Join(w.FilesDir, "migros")
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(folder, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
		me.PostForm(events, sent, two...).Want(500)
		wantNothingKept(t, w, tmp)
	})
	t.Run("the second file's row fails", func(t *testing.T) {
		w, me, events, tmp := scratch(t)
		w.Exec("CREATE TRIGGER full BEFORE INSERT ON attachments WHEN NEW.filename = 'b.pdf' BEGIN SELECT RAISE(ABORT, 'full'); END")
		me.PostForm(events, sent, two...).Want(500)
		wantNothingKept(t, w, tmp)
	})
}

func TestTwoUploadsOfTheSameNameAtOnce(t *testing.T) {
	w, me, events, _ := scratch(t)
	var group sync.WaitGroup
	for _, content := range []string{"one", "two"} {
		body, contentType := apitest.Form(t, sent, pdfFile("cv.pdf", content))
		group.Go(func() {
			me.Do(http.MethodPost, events, apitest.Raw(body), apitest.Headers{"Content-Type": contentType}).Want(201)
		})
	}
	group.Wait()
	wantRows(t, w, "attachments", 2)
	found := storedFiles(t, w.FilesDir)
	var contents []string
	for _, path := range found {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		contents = append(contents, string(raw))
	}
	slices.Sort(contents)
	if !slices.Equal(contents, []string{"one", "two"}) {
		t.Errorf("%v %v", found, contents)
	}
}

// send posts a body of which the handler knows nothing but what reading it gives.
func send(t *testing.T, w *apitest.World, ctx context.Context, path, contentType string, body io.Reader) int {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+apitest.Token(admin))
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, req)
	return rec.Code
}

// atEnd calls do with the read that gives the last bytes.
type atEnd struct {
	*bytes.Reader
	do func()
}

func (a atEnd) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	if a.Len() == 0 {
		a.do()
	}
	return n, err
}

func TestWriteFinishesWhenTheClientHangsUp(t *testing.T) {
	w, _, events, tmp := scratch(t)
	body, contentType := apitest.Form(t, sent, pdfFile("cv.pdf", "x"))
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	// The client goes once the whole form is here
	if code := send(t, w, ctx, events, contentType, atEnd{bytes.NewReader(body), hangUp}); code != 201 || ctx.Err() == nil {
		t.Errorf("%d, %v", code, ctx.Err())
	}
	wantRows(t, w, "events", 1)
	wantRows(t, w, "attachments", 1)
	if len(storedFiles(t, w.FilesDir)) != 1 || len(storedFiles(t, tmp)) != 0 {
		t.Errorf("%v %v", storedFiles(t, w.FilesDir), storedFiles(t, tmp))
	}
}

// A client that goes before the whole form is here has sent no event: not one with only some of its files.
func TestAHangUpInTheMiddleOfAnUploadStoresNothing(t *testing.T) {
	w, _, events, tmp := scratch(t)
	body, contentType := apitest.Form(t, sent, pdfFile("a.pdf", "a"), pdfFile("b.pdf", strings.Repeat("b", 100_000)))
	half := io.MultiReader(bytes.NewReader(body[:len(body)/2]), iotest.ErrReader(io.ErrUnexpectedEOF))
	if code := send(t, w, t.Context(), events, contentType, half); code < 400 {
		t.Errorf("status %d", code)
	}
	wantNothingKept(t, w, tmp)
}

func TestBrokenForms(t *testing.T) {
	w, me, events, tmp := scratch(t)
	post := func(contentType, body string) *apitest.Response {
		return me.Do(http.MethodPost, events, apitest.Raw(body), apitest.Headers{"Content-Type": contentType})
	}
	wantRefusal(t, post("multipart/form-data", "x"), 400, "Missing boundary in multipart.")
	wantRefusal(t, post("multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data\r\n\r\nx\r\n--b--\r\n"),
		400, `The Content-Disposition header field "name" must be provided.`)
	long := "note=" + strings.Repeat("x", 1024*1024+1)
	wantRefusal(t, post("application/x-www-form-urlencoded", long), 400, "Field exceeded maximum size of 1024KB.")
	big := "--b\r\nContent-Disposition: form-data; name=\"note\"\r\n\r\n" + strings.Repeat("x", 1024*1024+1) + "\r\n--b--\r\n"
	wantRefusal(t, post("multipart/form-data; boundary=b", big), 400, "Part exceeded maximum size of 1024KB.")
	// A form without its end is none, wherever it ends: what is missing of it may be a file
	whole := "--b\r\nContent-Disposition: form-data; name=\"type\"\r\n\r\nsent\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"occurred_at\"\r\n\r\n2026-10-01T10:00:00\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"files\"; filename=\"cv.pdf\"\r\n\r\nabcdef\r\n--b--"
	for _, end := range []string{"cv.pdf", "\r\n\r\nabc", "abcdef", "abcdef\r\n--b", "2026", "\r\n--b"} {
		cut := whole[:strings.Index(whole, end)+len(end)]
		wantRefusal(t, post("multipart/form-data; boundary=b", cut), 400, "Invalid multipart data.")
	}
	wantRows(t, w, "events", 0)
	if n := len(list(post("multipart/form-data; boundary=b", whole).Want(201).JSON()["attachments"])); n != 1 {
		t.Errorf("%d files", n)
	}
	event := post("application/x-www-form-urlencoded", "type=sent&&occurred_at=2026-10-01T10%3A00&note=%C3%BC+%zz").
		Want(201).JSON()
	if event["note"] != "ü %zz" {
		t.Errorf("%q", event["note"])
	}
	if found := storedFiles(t, tmp); len(found) != 0 {
		t.Errorf("temporary files left %v", found)
	}
	wantRows(t, w, "events", 2)
}

func TestDownloadNames(t *testing.T) {
	w, me, events, _ := scratch(t)
	event := me.PostForm(events, sent, pdfFile(`Müller "neu".pdf`, "x")).Want(201).JSON()
	attachment := list(event["attachments"])[0]
	if attachment["filename"] != `Müller "neu".pdf` {
		t.Errorf("%q", attachment["filename"])
	}
	path := "/api/attachments/" + apitest.ID(attachment)
	download := me.Get(path).Want(200)
	if got := download.Header.Get("Content-Disposition"); got != "attachment; filename*=utf-8''M%C3%BCller%20%22neu%22.pdf" {
		t.Errorf("%q", got)
	}
	w.Exec("UPDATE attachments SET filename = ?, content_type = 'text/plain'", "a.pdf\r\nX-Bad: 1")
	download = me.Get(path).Want(200)
	if got := download.Header.Get("Content-Disposition"); got != "attachment; filename*=utf-8''a.pdf%0D%0AX-Bad%3A%201" {
		t.Errorf("%q", got)
	}
	if download.Header.Get("X-Bad") != "" || download.Header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		download.Header.Get("Accept-Ranges") != "bytes" || download.Header.Get("Content-Length") != "1" ||
		download.Header.Get("ETag") == "" || download.Header.Get("Last-Modified") == "" {
		t.Errorf("%v", download.Header)
	}
	// Starlette answers no 304
	me.Get(path, apitest.Headers{"If-None-Match": download.Header.Get("ETag")}).Want(200)
	me.Get(path, apitest.Headers{"Range": "bytes=0-0"}).Want(206)
}

func TestAttachmentPathOutsideTheFolder(t *testing.T) {
	w, me, events, _ := scratch(t)
	event := me.PostForm(events, sent, pdfFile("cv.pdf", "x")).Want(201).JSON()
	path := "/api/attachments/" + apitest.ID(list(event["attachments"])[0])
	w.Exec("UPDATE attachments SET path = '../test.db'")
	me.Get(path).Want(500)
	// The entry can be deleted, what lies outside stays
	me.Delete(path).Want(204)
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.FilesDir), "test.db")); err != nil {
		t.Error(err)
	}
	// A folder is no file
	event = me.PostForm(events, sent, pdfFile("cv.pdf", "x")).Want(201).JSON()
	w.Exec("UPDATE attachments SET path = 'migros'")
	me.Get("/api/attachments/" + apitest.ID(list(event["attachments"])[0])).Want(500)
}
