package files_test

// tests/test_files.py.

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
)

var day = stored.Date{Time: time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)}

func store(t *testing.T) files.Store { return files.Store{Dir: filepath.Join(t.TempDir(), "files")} }

// written is the path of a file just written, which must have worked and have the content's size.
func written(t *testing.T) func(string, int64, error) string {
	return func(path string, _ int64, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
}

func text(s string) io.Reader { return strings.NewReader(s) }

func wantContent(t *testing.T, s files.Store, path, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(s.Dir, path))
	if err != nil || string(got) != want {
		t.Errorf("%s: %q, %v; want %q", path, got, err, want)
	}
}

func wantPath(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

func slug(s string) string { return files.Slugify(s, true, 40, "unbenannt") }

func TestSlugifyUmlautsAndSymbols(t *testing.T) {
	wantPath(t, slug("Müller & Söhne AG"), "mueller-soehne-ag")
	wantPath(t, slug("Straße Zürich"), "strasse-zuerich")
}

func TestSlugifyFallbackAndLength(t *testing.T) {
	wantPath(t, files.Slugify("!!!", true, 40, "firma"), "firma")
	wantPath(t, files.Slugify("株式会社", true, 40, "firma"), "firma")
	long := slug(strings.Repeat("Sehr ", 30))
	if len(long) > 40 || strings.HasSuffix(long, "-") {
		t.Errorf("%q", long)
	}
}

func wantName(t *testing.T, name, stem, ext string) {
	t.Helper()
	gotStem, gotExt := files.SafeFilename(name)
	if gotStem != stem || gotExt != ext {
		t.Errorf("SafeFilename(%q) = %q %q, want %q %q", name, gotStem, gotExt, stem, ext)
	}
}

func TestSafeFilenameKeepsCase(t *testing.T) {
	wantName(t, "Lebenslauf Müller (final).PDF", "Lebenslauf-Mueller-final", ".pdf")
	wantName(t, "../../etc/passwd", "passwd", "")
	wantName(t, "", "datei", "")
}

func TestStoreForCompanyUsesReadableNamesAndCounter(t *testing.T) {
	s := store(t)
	var got []string
	for _, content := range []string{"a", "b", "c"} {
		path, size, err := s.ForCompany("Migros Genossenschaft", day, "Lebenslauf.pdf", text(content))
		if size != 1 {
			t.Errorf("size %d", size)
		}
		got = append(got, written(t)(path, size, err))
	}
	want := []string{
		"migros-genossenschaft/2026-10-15_migros-genossenschaft_Lebenslauf.pdf",
		"migros-genossenschaft/2026-10-15_migros-genossenschaft_Lebenslauf_2.pdf",
		"migros-genossenschaft/2026-10-15_migros-genossenschaft_Lebenslauf_3.pdf",
	}
	if !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	wantContent(t, s, got[0], "a")
}

func TestUnusableCompanyNameGetsFallbackFolder(t *testing.T) {
	s := store(t)
	wantPath(t, written(t)(s.ForCompany("!!!", day, "cv.pdf", text("x"))), "firma/2026-10-15_firma_cv.pdf")
}

func TestInboxAndMoveToCompany(t *testing.T) {
	s := store(t)
	rel := written(t)(s.InInbox("migros.ch", day, "Zeugnis.pdf", text("x")))
	wantPath(t, rel, "_posteingang/2026-10-15_migros-ch_Zeugnis.pdf")
	moved, err := s.MoveToCompany(rel, "Migros")
	if err != nil {
		t.Fatal(err)
	}
	wantPath(t, moved, "migros/2026-10-15_migros_Zeugnis.pdf")
	if _, err := os.Stat(filepath.Join(s.Dir, rel)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old file: %v", err)
	}
	wantContent(t, s, moved, "x")
}

func TestAbsoluteRejectsPathsOutsideFilesDir(t *testing.T) {
	s := store(t)
	written(t)(s.ForCompany("Migros", day, "cv.pdf", text("x")))
	outside := filepath.Join(filepath.Dir(s.Dir), "elsewhere")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../test.db", "migros/../../test.db", "/etc/passwd", "link/x", "link/../test.db",
		"migros/nicht-da/../../../test.db"} {
		if path, err := s.Absolute(bad); err == nil {
			t.Errorf("Absolute(%q) = %q", bad, path)
		}
	}
	for _, good := range []string{"migros/2026-10-15_migros_cv.pdf", "migros/nicht-da.pdf", "nirgends/x"} {
		if _, err := s.Absolute(good); err != nil {
			t.Errorf("Absolute(%q): %v", good, err)
		}
	}
}

func TestDeleteIgnoresMissingFile(t *testing.T) {
	s := store(t)
	if err := s.Delete("migros/nicht-da.pdf"); err != nil {
		t.Error(err)
	}
	// Python's unlink removes no folder
	written(t)(s.ForCompany("Migros", day, "cv.pdf", text("x")))
	if err := s.Delete("migros"); err == nil {
		t.Error("a folder was deleted")
	}
}

func TestNamesAsPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Names []struct{ Name, Company, Kept, Stem, Ext string }
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Names) < 60 {
		t.Fatal(len(table.Names), err)
	}
	for _, c := range table.Names {
		if got := files.CompanySlug(c.Name); got != c.Company {
			t.Errorf("CompanySlug(%q) = %q, want %q", c.Name, got, c.Company)
		}
		if got := files.Slugify(c.Name, false, 80, "datei"); got != c.Kept {
			t.Errorf("Slugify(%q, kept) = %q, want %q", c.Name, got, c.Kept)
		}
		wantName(t, c.Name, c.Stem, c.Ext)
	}
}

func TestDocumentsAndMoves(t *testing.T) {
	s := store(t)
	path := written(t)(s.Document("report", day, "Zeugnis Sommer 2.1", "scan.PDF", text("z")))
	wantPath(t, path, "_unterlagen/zeugnis/2026-10-15_zeugnis_Zeugnis-Sommer-2-1.pdf")
	moved, err := s.MoveDocument(path, "cv")
	if err != nil {
		t.Fatal(err)
	}
	wantPath(t, moved, "_unterlagen/lebenslauf/2026-10-15_lebenslauf_Zeugnis-Sommer-2-1.pdf")
	if err := s.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
	wantContent(t, s, path, "z")
	back, err := s.MoveToInbox(path, "")
	if err != nil {
		t.Fatal(err)
	}
	wantPath(t, back, "_posteingang/2026-10-15_unbekannt_Zeugnis-Sommer-2-1.pdf")
	// A missing file keeps its old path
	if got, err := s.MoveToCompany("migros/nicht-da.pdf", "Coop"); err != nil || got != "migros/nicht-da.pdf" {
		t.Errorf("%q, %v", got, err)
	}
	// Into the folder it is in already: it is there, so Python counts up
	again := written(t)(s.ForCompany("Migros", day, "a.pdf", text("1")))
	if got, err := s.MoveToCompany(again, "Migros"); err != nil || got != "migros/2026-10-15_migros_a_2.pdf" {
		t.Errorf("%q, %v", got, err)
	}
	// A name without date and prefix gets today's date
	if err := os.WriteFile(filepath.Join(s.Dir, "lose.pdf"), []byte("l"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := s.MoveToCompany("lose.pdf", "Coop")
	if want := "coop/" + time.Now().Format("2006-01-02") + "_coop_lose.pdf"; err != nil || got != want {
		t.Errorf("%q, %v; want %q", got, err, want)
	}
}

func TestAFileThatCannotBeReadWholeIsNotKept(t *testing.T) {
	s := store(t)
	broken := io.MultiReader(text("half"), iotest.ErrReader(errors.New("gone")))
	if _, _, err := s.ForCompany("Migros", day, "cv.pdf", broken); err == nil {
		t.Fatal("no error")
	}
	if found, _ := os.ReadDir(filepath.Join(s.Dir, "migros")); len(found) != 0 {
		t.Errorf("left %v", found)
	}
}

func TestStoresAndMovesAtOnceNeverShareAName(t *testing.T) {
	s := store(t)
	const n = 20
	paths := make(chan string, 2*n)
	var inbox []string
	for range n {
		inbox = append(inbox, written(t)(s.InInbox("migros.ch", day, "cv.pdf", text("moved"))))
	}
	var group sync.WaitGroup
	for i := range n {
		group.Go(func() {
			path, _, err := s.ForCompany("Migros", day, "cv.pdf", text("new"))
			if err != nil {
				t.Error(err)
			}
			paths <- path
		})
		group.Go(func() {
			path, err := s.MoveToCompany(inbox[i], "Migros")
			if err != nil {
				t.Error(err)
			}
			paths <- path
		})
	}
	group.Wait()
	close(paths)
	seen := map[string]bool{}
	for path := range paths {
		seen[path] = true
	}
	contents := map[string]int{}
	for path := range seen {
		raw, err := os.ReadFile(filepath.Join(s.Dir, path))
		if err != nil {
			t.Fatal(err)
		}
		contents[string(raw)]++
	}
	if len(seen) != 2*n || contents["new"] != n || contents["moved"] != n {
		t.Errorf("%d names, %v", len(seen), contents)
	}
}

func TestRenameNeverOverwrites(t *testing.T) {
	s := store(t)
	old := written(t)(s.ForCompany("Migros", day, "a.pdf", text("old")))
	moved, err := s.MoveToInbox(old, "migros.ch")
	if err != nil {
		t.Fatal(err)
	}
	// Someone else's file has the name by now
	other := written(t)(s.ForCompany("Migros", day, "a.pdf", text("other")))
	wantPath(t, other, old)
	if err := s.Rename(moved, old); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Rename onto a file: %v", err)
	}
	wantContent(t, s, other, "other")
	wantContent(t, s, moved, "old")
	got, err := s.PutBack(moved, old)
	if err != nil {
		t.Fatal(err)
	}
	wantPath(t, got, "migros/2026-10-15_migros_a_2.pdf")
	wantContent(t, s, got, "old")
	wantContent(t, s, other, "other")
	// What isn't there can't be moved back, and no empty file is left in its place
	if got, err := s.PutBack("migros/nicht-da.pdf", "migros/x.pdf"); err == nil || got != "migros/nicht-da.pdf" {
		t.Errorf("%q, %v", got, err)
	}
	if path, err := s.Absolute("migros/x.pdf"); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a placeholder is left: %v", err)
	}
}

// tests/test_documents.py, its part about the files.

func TestCategoryTablesAgree(t *testing.T) {
	if !slices.Equal(files.Categories, []string{"letter", "cv", "report", "certificate", "other"}) {
		t.Error(files.Categories)
	}
	if len(files.CategoryLabels) != len(files.Categories) {
		t.Error(files.CategoryLabels)
	}
	for _, category := range files.Categories {
		if _, ok := files.CategoryLabels[category]; !ok {
			t.Errorf("no label of %q", category)
		}
		if _, _, err := store(t).Document(category, day, "x", "x.pdf", text("x")); err != nil {
			t.Errorf("no folder of %q: %v", category, err)
		}
	}
	got := written(t)(store(t).Document("report", day, "x", "x", text("x")))
	if !strings.HasPrefix(got, "_unterlagen/zeugnis/") {
		t.Error(got)
	}
}

func TestStoreDocumentNamesTheFileAfterTitleAndDate(t *testing.T) {
	s, on := store(t), stored.Date{Time: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)}
	path := written(t)(s.Document("report", on, "Zeugnis 2. Sek, 1. Semester", "scan.PDF", text("x")))
	wantPath(t, path, "_unterlagen/zeugnis/2026-07-01_zeugnis_Zeugnis-2-Sek-1-Semester.pdf")
	wantContent(t, s, path, "x")
	again := written(t)(s.Document("report", on, "Zeugnis 2. Sek, 1. Semester", "scan.pdf", text("y")))
	wantPath(t, again, "_unterlagen/zeugnis/2026-07-01_zeugnis_Zeugnis-2-Sek-1-Semester_2.pdf")
}

func TestStoreDocumentTitleWithDotsAndSlashesKeepsTheExtension(t *testing.T) {
	on := stored.Date{Time: time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC)}
	path := written(t)(store(t).Document("certificate", on, "Multicheck 2./3. Teil", "IMG_1234.heic", text("x")))
	wantPath(t, path, "_unterlagen/zertifikat/2026-03-05_zertifikat_Multicheck-2-3-Teil.heic")
}

func TestStoreDocumentWithoutExtension(t *testing.T) {
	path := written(t)(store(t).Document("other", day, "Notizen", "notes", text("x")))
	if !strings.HasSuffix(path, "_andere_Notizen") {
		t.Error(path)
	}
}

func TestMoveDocumentToAnotherCategory(t *testing.T) {
	s, on := store(t), stored.Date{Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	path := written(t)(s.Document("other", on, "Stellwerk", "s.pdf", text("x")))
	moved, err := s.MoveDocument(path, "certificate")
	if err != nil {
		t.Fatal(err)
	}
	wantPath(t, moved, "_unterlagen/zertifikat/2026-01-02_zertifikat_Stellwerk.pdf")
	wantContent(t, s, moved, "x")
	if at, _ := s.Absolute(path); exists(at) {
		t.Error("still there")
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
