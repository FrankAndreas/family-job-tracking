package api_test

// tests/test_documents.py.

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

// upload is what an upload is made of: left empty, a PDF "zeugnis.pdf" of the category "report".
type upload struct {
	name, contentType, category string
	content                     []byte
	fields                      map[string]string
}

func sendDoc(c *apitest.Client, u upload) *apitest.Response {
	if u.name == "" {
		u.name = "zeugnis.pdf"
	}
	if u.contentType == "" {
		u.contentType = "application/pdf"
	}
	if u.category == "" {
		u.category = "report"
	}
	if u.content == nil {
		u.content = []byte("%PDF-1.4 x")
	}
	form := url.Values{"category": {u.category}}
	for name, value := range u.fields {
		form.Set(name, value)
	}
	return c.PostForm("/api/documents", form,
		apitest.File{Field: "file", Name: u.name, ContentType: u.contentType, Content: u.content})
}

func uploaded(t *testing.T, c *apitest.Client, u upload) map[string]any {
	t.Helper()
	return sendDoc(c, u).Want(http.StatusCreated).JSON()
}

func titled(title, category string) upload {
	return upload{category: category, fields: map[string]string{"title": title}}
}

func listed(c *apitest.Client) []map[string]any {
	return c.Get("/api/documents").Want(http.StatusOK).List()
}

func docPath(document map[string]any) string { return "/api/documents/" + apitest.ID(document) }

func storedPath(t *testing.T, w *apitest.World, document map[string]any) string {
	t.Helper()
	var path string
	if err := w.DB.QueryRow("SELECT path FROM documents WHERE id = ?", document["id"]).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

func onDisk(w *apitest.World, path string) bool {
	_, err := os.Stat(filepath.Join(w.FilesDir, path))
	return err == nil
}

func values(items []map[string]any, key string) []any {
	out := []any{}
	for _, item := range items {
		out = append(out, item[key])
	}
	return out
}

func wantValues(t *testing.T, got []any, want ...any) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// filesUnder are the files below a folder of the files folder.
func filesUnder(t *testing.T, w *apitest.World, folder string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join(w.FilesDir, folder), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDocumentsNeedLogin(t *testing.T) {
	apitest.New(t).Client().Get("/api/documents").Want(http.StatusUnauthorized)
}

func TestUploadAndList(t *testing.T) {
	w, admins := signedIn(t)
	d := uploaded(t, admins, upload{fields: map[string]string{
		"title": "Zeugnis 1. Semester", "issued_on": "2026-02-01", "note": "gut"}})
	wantValues(t, []any{d["category"], d["title"], d["issued_on"], d["note"]},
		"report", "Zeugnis 1. Semester", "2026-02-01", "gut")
	wantValues(t, []any{d["filename"], d["size"], d["in_dossier"], d["outdated"]}, "zeugnis.pdf", 10.0, true, false)
	if d["created_by_name"] != "Admin" {
		t.Errorf("by %v", d["created_by_name"])
	}
	if path := storedPath(t, w, d); path != "_unterlagen/zeugnis/2026-02-01_zeugnis_Zeugnis-1-Semester.pdf" {
		t.Errorf("path %q", path)
	}
	if listed(admins)[0]["id"] != d["id"] {
		t.Error("not listed first")
	}
}

func TestTitleDefaultsToTheFileName(t *testing.T) {
	_, admins := signedIn(t)
	if got := uploaded(t, admins, upload{name: "Multicheck_Informatik.pdf"})["title"]; got != "Multicheck_Informatik" {
		t.Errorf("title %v", got)
	}
}

func TestUploadRefusesBadInput(t *testing.T) {
	_, admins := signedIn(t)
	for _, c := range []upload{
		{category: "zeugnis"}, {content: []byte{}}, {fields: map[string]string{"issued_on": "gestern"}},
	} {
		sendDoc(admins, c).Want(http.StatusUnprocessableEntity)
	}
}

func TestUploadRefusesFilesOver25MB(t *testing.T) {
	_, admins := signedIn(t)
	api.SetUploadLimit(t, 5)
	wantRefusal(t, sendDoc(admins, upload{content: []byte("123456")}), 413, "zeugnis.pdf ist grösser als 25 MB")
}

func TestListOrderIsCategoryThenNewestFirst(t *testing.T) {
	_, admins := signedIn(t)
	first := uploaded(t, admins, titled("Zeugnis alt", ""))
	second := uploaded(t, admins, titled("Zeugnis neu", ""))
	cv := uploaded(t, admins, titled("CV", "cv"))
	other := uploaded(t, admins, titled("Foto", "other"))
	wantValues(t, values(listed(admins), "id"), cv["id"], second["id"], first["id"], other["id"])
}

func TestPatchFieldsAndClearDate(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{fields: map[string]string{"issued_on": "2026-02-01"}})
	got := admins.Patch(docPath(d), map[string]any{"title": "Neu", "note": "x", "issued_on": nil}).Want(200).JSON()
	wantValues(t, []any{got["title"], got["note"], got["issued_on"]}, "Neu", "x", nil)
}

func TestPatchCategoryMovesTheFileAndPutsItFirst(t *testing.T) {
	w, admins := signedIn(t)
	existing := uploaded(t, admins, titled("Stellwerk alt", "certificate"))
	d := uploaded(t, admins, upload{category: "other",
		fields: map[string]string{"title": "Stellwerk", "issued_on": "2026-01-02"}})
	moved := admins.Patch(docPath(d), map[string]any{"category": "certificate"}).Want(200).JSON()
	if moved["category"] != "certificate" {
		t.Errorf("category %v", moved["category"])
	}
	path := storedPath(t, w, d)
	if path != "_unterlagen/zertifikat/2026-01-02_zertifikat_Stellwerk.pdf" || !onDisk(w, path) {
		t.Errorf("path %q, on disk %v", path, onDisk(w, path))
	}
	var certificates []any
	for _, x := range listed(admins) {
		if x["category"] == "certificate" {
			certificates = append(certificates, x["id"])
		}
	}
	wantValues(t, certificates, d["id"], existing["id"])
}

func TestPatchCategoryIntoAnEmptyCategory(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{category: "other"})
	if got := admins.Patch(docPath(d), map[string]any{"category": "letter"}).Want(200).JSON(); got["category"] != "letter" {
		t.Errorf("category %v", got["category"])
	}
}

func TestPatchRefusesUnknownCategory(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{})
	admins.Patch(docPath(d), map[string]any{"category": "x"}).Want(http.StatusUnprocessableEntity)
}

func TestOutdatedTakesItOutOfTheDossier(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{})
	outdated := admins.Patch(docPath(d), map[string]any{"outdated": true}).Want(200).JSON()
	wantValues(t, []any{outdated["outdated"], outdated["in_dossier"]}, true, false)
	current := admins.Patch(docPath(d), map[string]any{"outdated": false}).Want(200).JSON()
	wantValues(t, []any{current["outdated"], current["in_dossier"]}, false, false)
}

func move(t *testing.T, c *apitest.Client, document map[string]any, direction string) []any {
	t.Helper()
	return values(c.Post(docPath(document)+"/move", map[string]any{"direction": direction}).Want(200).List(), "title")
}

func TestMoveUpAndDownAndAtTheEdges(t *testing.T) {
	_, admins := signedIn(t)
	a := uploaded(t, admins, titled("A", ""))
	b := uploaded(t, admins, titled("B", "")) // newest first: B, A
	c := uploaded(t, admins, titled("C", "")) // C, B, A
	wantValues(t, move(t, admins, a, "up"), "C", "A", "B")
	wantValues(t, move(t, admins, c, "up"), "C", "A", "B")   // already first
	wantValues(t, move(t, admins, b, "down"), "C", "A", "B") // already last
	wantValues(t, move(t, admins, c, "down"), "A", "C", "B")
	positions := map[any]bool{}
	for _, x := range listed(admins) {
		positions[x["position"]] = true
	}
	if len(positions) != 3 {
		t.Errorf("positions %v", positions)
	}
}

func TestMoveRefusesUnknownDirection(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{})
	admins.Post(docPath(d)+"/move", map[string]any{"direction": "left"}).Want(http.StatusUnprocessableEntity)
}

func TestDownloadInlineWithOriginalName(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{name: "Zeugnis Juli.pdf", content: []byte("%PDF-1.4 abc")})
	got := admins.Get(docPath(d) + "/file").Want(200)
	if string(got.Body) != "%PDF-1.4 abc" || got.Header.Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(got.Header.Get("Content-Disposition"), "inline") {
		t.Errorf("%q %v", got.Body, got.Header)
	}
}

func TestMissingFileIs404ButTheListStillLoads(t *testing.T) {
	w, admins := signedIn(t)
	d := uploaded(t, admins, upload{})
	if err := os.Remove(filepath.Join(w.FilesDir, storedPath(t, w, d))); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, admins.Get(docPath(d)+"/file"), 404, "Datei fehlt auf dem NAS")
	if len(listed(admins)) != 1 {
		t.Error("the list")
	}
}

func TestDeleteRemovesTheFile(t *testing.T) {
	w, admins := signedIn(t)
	d := uploaded(t, admins, upload{})
	path := storedPath(t, w, d)
	admins.Delete(docPath(d)).Want(http.StatusNoContent)
	if onDisk(w, path) || len(listed(admins)) != 0 {
		t.Error("not gone")
	}
}

func TestUnknownDocumentIs404(t *testing.T) {
	_, admins := signedIn(t)
	wantRefusal(t, admins.Patch("/api/documents/99", map[string]any{}), 404, "Unterlage nicht gefunden")
}

func TestMoveSkipsOutdatedDocumentsShownApart(t *testing.T) {
	_, admins := signedIn(t)
	uploaded(t, admins, titled("C", ""))
	b := uploaded(t, admins, titled("B", ""))
	a := uploaded(t, admins, titled("A", "")) // order A, B, C
	admins.Patch(docPath(b), map[string]any{"outdated": true}).Want(200)
	shown := slices.DeleteFunc(move(t, admins, a, "down"), func(title any) bool { return title == "B" })
	wantValues(t, shown, "C", "A")
}

func TestUploadAllowsOnlyPDFWordAndPhotos(t *testing.T) {
	_, admins := signedIn(t)
	for _, name := range []string{"seite.html", "bild.svg", "skript.js", "zeugnis.", "ohne_endung"} {
		got := sendDoc(admins, upload{name: name}).Want(http.StatusUnprocessableEntity)
		if detail, _ := got.Detail().(string); !strings.Contains(detail, "PDF") {
			t.Errorf("%s: %s", name, got.Body)
		}
	}
}

func TestUploadAcceptsTheAllowedTypes(t *testing.T) {
	_, admins := signedIn(t)
	for _, name := range []string{"cv.doc", "cv.docx", "cv.odt", "cv.rtf", "foto.JPG", "foto.heic", "x.pdf"} {
		sendDoc(admins, upload{name: name}).Want(http.StatusCreated)
	}
}

func TestTypeComesFromTheExtensionNotTheBrowser(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{category: "cv", name: "cv.docx", content: []byte("PK\x03\x04"), contentType: "text/html"})
	if d["content_type"] != "application/vnd.openxmlformats-officedocument.wordprocessingml.document" {
		t.Errorf("type %v", d["content_type"])
	}
	got := admins.Get(docPath(d) + "/file").Want(200)
	if !strings.HasPrefix(got.Header.Get("Content-Type"), "application/vnd.openxmlformats") ||
		!strings.HasPrefix(got.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("%v", got.Header)
	}
}

func TestWordFileStartsOutsideTheDossier(t *testing.T) {
	_, admins := signedIn(t)
	d := uploaded(t, admins, upload{name: "cv.docx", category: "cv"})
	wantValues(t, []any{d["in_dossier"], d["dossier_ok"]}, false, false)
	if uploaded(t, admins, upload{name: "z.pdf"})["in_dossier"] != true {
		t.Error("a PDF starts ticked")
	}
}

func TestFailedSaveLeavesNoFileBehind(t *testing.T) {
	w, admins := signedIn(t)
	w.Exec("CREATE TRIGGER locked BEFORE INSERT ON documents BEGIN SELECT RAISE(ABORT, 'database is locked'); END")
	sendDoc(admins, upload{}).Want(http.StatusInternalServerError)
	if left := filesUnder(t, w, "_unterlagen"); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestFailedCategoryChangePutsTheFileBack(t *testing.T) {
	w, admins := signedIn(t)
	d := uploaded(t, admins, upload{category: "other"})
	path := storedPath(t, w, d)
	w.Exec("CREATE TRIGGER locked BEFORE UPDATE ON documents BEGIN SELECT RAISE(ABORT, 'database is locked'); END")
	admins.Patch(docPath(d), map[string]any{"category": "letter"}).Want(http.StatusInternalServerError)
	if !onDisk(w, path) || len(filesUnder(t, w, "_unterlagen")) != 1 {
		t.Errorf("files %v", filesUnder(t, w, "_unterlagen"))
	}
}
