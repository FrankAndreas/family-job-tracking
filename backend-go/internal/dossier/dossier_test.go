package dossier_test

// tests/test_dossier.py, what of it looks at a kind or a page; and what only this backend has to show: the photo pages,
// the temporary files, and that what is in real PDFs survives the merge.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/frankandreas/family-hub/go/pictures"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/dossier"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/qpdf"
)

type world struct {
	t       *testing.T
	builder *dossier.Builder
	docs    []dossier.Document
}

func newWorld(t *testing.T) *world {
	return &world{t: t, builder: &dossier.Builder{
		Files: files.Store{Dir: t.TempDir()}, Runner: &qpdf.Runner{}, TempDir: filepath.Join(t.TempDir(), "tmp"),
	}}
}

// add stores a file and makes it a document of the dossier.
func (w *world) add(name string, content []byte) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.builder.Files.Dir, name), content, 0o600); err != nil {
		w.t.Fatal(err)
	}
	contentType := map[string]string{".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg"}[filepath.Ext(name)]
	w.docs = append(w.docs, dossier.Document{
		ID: int64(len(w.docs) + 1), Title: name, Category: "other", Filename: name, ContentType: contentType, Path: name,
		InDossier: true,
	})
}

func (w *world) build() *dossier.Result {
	w.t.Helper()
	result, err := w.builder.Build(w.t.Context(), w.docs)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(result.Close)
	return result
}

func (w *world) pdf() []byte {
	w.t.Helper()
	result := w.build()
	if len(result.Skipped) > 0 {
		w.t.Fatalf("skipped %+v", result.Skipped)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil || int64(len(data)) != result.Size {
		w.t.Fatal(len(data), result.Size, err)
	}
	return data
}

func run(t *testing.T, data []byte, tool string, args ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "look.pdf")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args = append(args, path)
	if tool == "pdftotext" {
		args = append(args, "-")
	}
	out, err := exec.Command(tool, args...).Output()
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return out
}

// render is the page as drawn at 150 dpi.
func render(t *testing.T, data []byte, page int) image.Image {
	t.Helper()
	n := fmt.Sprint(page)
	picture, err := png.Decode(bytes.NewReader(run(t, data, "pdftoppm", "-png", "-r", "150", "-f", n, "-l", n, "-singlefile")))
	if err != nil {
		t.Fatal(err)
	}
	return picture
}

// inked is the box of what isn't white.
func inked(picture image.Image) image.Rectangle {
	var box image.Rectangle
	for y := picture.Bounds().Min.Y; y < picture.Bounds().Max.Y; y++ {
		for x := picture.Bounds().Min.X; x < picture.Bounds().Max.X; x++ {
			if color.GrayModel.Convert(picture.At(x, y)).(color.Gray).Y < 240 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box
}

// about: the drawing of an edge may spill into one more pixel.
func about(got image.Point, x, y int) bool {
	return got.X >= x-1 && got.X <= x+1 && got.Y >= y-1 && got.Y <= y+1
}

func TestKindByTypeAndExtension(t *testing.T) {
	for _, c := range [][3]string{
		{"application/pdf", "a.bin", "pdf"},
		{"application/octet-stream", "IMG_0001.HEIC", "image"},
		{"image/jpeg; charset=binary", "x", "image"},
		{"application/vnd.openxmlformats-officedocument.wordprocessingml.document", "cv.docx", ""},
	} {
		if got := dossier.Kind(c[0], c[1]); got != c[2] {
			t.Errorf("Kind(%q, %q) = %q", c[0], c[1], got)
		}
	}
}

// photo is the dossier of one photo.
func photo(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	w := newWorld(t)
	w.add(name, content)
	return w.pdf()
}

func TestImagePageIsA4AndNeverEnlarged(t *testing.T) {
	page := render(t, photo(t, "a.png", apitest.PNG(t, apitest.Picture(400, 300, nil))), 1)
	if page.Bounds().Size() != image.Pt(1240, 1754) {
		t.Errorf("page %v", page.Bounds())
	}
	if box := inked(page); !about(box.Size(), 400, 300) || !about(box.Min, 420, 727) {
		t.Errorf("photo at %v", box)
	}
}

func TestASmallPhotoKeepsItsPixels(t *testing.T) {
	pdf := photo(t, "a.png", apitest.PNG(t, apitest.Picture(400, 300, nil)))
	if images := string(run(t, pdf, "pdfimages", "-list")); !regexp.MustCompile(` 400 +300 +rgb .* 150 +150 `).MatchString(images) {
		t.Error(images)
	}
}

func TestImagePageScalesLargePhotosDown(t *testing.T) {
	box := inked(render(t, photo(t, "a.jpg", apitest.JPEG(t, apitest.Picture(4000, 3000, nil), 0)), 1))
	if !about(box.Size(), 1240, 930) {
		t.Errorf("landscape: limited by the page width, got %v", box)
	}
}

func TestImagePageAppliesExifOrientation(t *testing.T) {
	// Stored landscape, EXIF says "rotate 90°": the page shows it in portrait
	box := inked(render(t, photo(t, "a.jpg", apitest.JPEG(t, apitest.Picture(400, 200, nil), 6)), 1))
	if !about(box.Size(), 200, 400) {
		t.Errorf("got %v", box)
	}
}

func TestPhotoPage(t *testing.T) {
	grey := image.NewGray(image.Rect(0, 0, 400, 300))
	for i := range grey.Pix {
		grey.Pix[i] = 100
	}
	if err := pictures.Start(); err != nil {
		t.Fatal(err)
	}
	ink, err := vips.NewImageFromBuffer(apitest.PNG(t, apitest.Picture(400, 300, color.RGBA{R: 255, A: 255})))
	if err != nil {
		t.Fatal(err)
	}
	defer ink.Close()
	if err := ink.ToColorSpace(vips.InterpretationCMYK); err != nil {
		t.Fatal(err)
	}
	cmyk, _, err := ink.ExportJpeg(vips.NewJpegExportParams())
	if err != nil {
		t.Fatal(err)
	}
	// Half transparent black at the left, red at the right
	clear := image.NewNRGBA(image.Rect(0, 0, 400, 300))
	for y := range 300 {
		for x := 200; x < 400; x++ {
			clear.Set(x, y, color.NRGBA{R: 255, A: 255})
		}
	}
	for name, c := range map[string]struct {
		data []byte
		box  image.Point
		red  bool
	}{
		"grey":        {apitest.JPEG(t, grey, 0), image.Pt(400, 300), false},
		"cmyk":        {cmyk, image.Pt(400, 300), true},
		"transparent": {apitest.PNG(t, clear), image.Pt(200, 300), true},
	} {
		ext := ".jpg"
		if name == "transparent" {
			ext = ".png"
		}
		pdf := photo(t, name+ext, c.data)
		info := string(run(t, pdf, "pdfinfo"))
		if !regexp.MustCompile(`Page size: +595\.2 x 841\.92 pts`).MatchString(info) {
			t.Errorf("%s: %s", name, info)
		}
		page := render(t, pdf, 1)
		box := inked(page)
		if !about(box.Size(), c.box.X, c.box.Y) {
			t.Errorf("%s: %v", name, box)
			continue
		}
		r, g, b, _ := page.At(box.Max.X-50, box.Min.Y+50).RGBA()
		if red := r>>8 > 200 && g>>8 < 80 && b>>8 < 80; red != c.red {
			t.Errorf("%s: colour %d %d %d", name, r>>8, g>>8, b>>8)
		}
		// Fit gives RGB, whatever the photo was
		if images := string(run(t, pdf, "pdfimages", "-list")); !regexp.MustCompile(` rgb +3 +8 +jpeg`).MatchString(images) {
			t.Errorf("%s: %s", name, images)
		}
	}
}

// A progressive JPEG takes far more memory than any other photo, so it may have fewer pixels.
func TestAProgressivePhotoHasATighterLimit(t *testing.T) {
	if err := pictures.Start(); err != nil {
		t.Fatal(err)
	}
	picture, err := vips.NewImageFromBuffer(apitest.PNG(t, apitest.Picture(400, 300, color.RGBA{R: 255, A: 255})))
	if err != nil {
		t.Fatal(err)
	}
	defer picture.Close()
	for progressive, want := range map[bool]int64{false: 178_956_970, true: 60_000_000} {
		params := vips.NewJpegExportParams()
		params.Interlace = progressive
		data, _, err := picture.ExportJpeg(params)
		if err != nil {
			t.Fatal(err)
		}
		w := newWorld(t)
		w.add("photo.jpg", data)
		var most int64
		w.builder.Fit = func(_ context.Context, _ string, o pictures.FitOptions) ([]byte, error) {
			most = o.MaxPixels
			return nil, pictures.ErrUnreadable
		}
		if skipped := w.build().Skipped; len(skipped) != 1 {
			t.Errorf("skipped %v", skipped)
		}
		if most != want {
			t.Errorf("progressive %v: at most %d pixels, want %d", progressive, most, want)
		}
	}
}

// PDFs in the shapes real ones come in.
func TestRealShapesSurviveTheMerge(t *testing.T) {
	w := newWorld(t)
	// Word: object streams, a cross-reference stream, bookmarks
	word := apitest.Document("Lebenslauf")
	word[1] = "<< /Type /Catalog /Pages 2 0 R /Outlines 20 0 R >>"
	word[20] = "<< /Type /Outlines /First 21 0 R /Last 21 0 R /Count 1 >>"
	word[21] = "<< /Title (Kapitel) /Parent 20 0 R /Dest [4 0 R /Fit] >>"
	w.add("word.pdf", apitest.Qpdf(t, apitest.Objects(word), "--object-streams=generate", "--compress-streams=y"))
	// A scanner: one picture a page
	scan := apitest.Document("")
	scan[4] = "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /XObject << /Im 6 0 R >> >> /Contents 5 0 R >>"
	scan[5] = apitest.Stream("q 200 0 0 100 100 600 cm /Im Do Q", "")
	scan[6] = apitest.Stream("\x00\x00\x00\x00", "/Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8 ")
	w.add("scan.pdf", apitest.Objects(scan))
	// Two filled forms whose fields have the same name, one without drawn values
	form := func(value string, drawn bool) []byte {
		objects := apitest.Document("Formular")
		flags := "/NeedAppearances true"
		appearance := ""
		if drawn {
			flags = ""
			appearance = "/AP << /N 7 0 R >>"
			objects[7] = apitest.Stream("BT /F1 12 Tf 2 5 Td ("+value+") Tj ET",
				"/Type /XObject /Subtype /Form /BBox [0 0 228 20] /Resources << /Font << /F1 3 0 R >> >> ")
		}
		objects[1] = "<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [6 0 R] " + flags +
			" /DA (/Helv 12 Tf 0 g) /DR << /Font << /Helv 3 0 R >> >> >> >>"
		objects[4] = strings.Replace(objects[4], "/Contents", "/Annots [6 0 R] /Contents", 1)
		objects[6] = "<< /Type /Annot /Subtype /Widget /FT /Tx /T (name) /V (" + value + ") /Rect [72 600 300 620] " +
			"/P 4 0 R /F 4 /DA (/Helv 12 Tf 0 g) " + appearance + " >>"
		return apitest.Objects(objects)
	}
	w.add("drawn.pdf", form("Gezeichnet", true))
	w.add("filled.pdf", form("Ausgefuellt", false))
	// Landscape, and a page that is turned
	landscape := apitest.Document("Quer")
	landscape[4] = strings.Replace(landscape[4], "[0 0 595 842]", "[0 0 842 595]", 1)
	landscape[5] = apitest.Stream("BT /F1 24 Tf 72 500 Td (Quer) Tj ET", "")
	w.add("landscape.pdf", apitest.Objects(landscape))
	turned := apitest.Document("Gedreht")
	turned[4] = strings.Replace(turned[4], "/Contents", "/Rotate 90 /Contents", 1)
	w.add("turned.pdf", apitest.Objects(turned))

	// A page with an empty content stream between two that draw
	empty := apitest.Document("Davor")
	empty[4] = strings.Replace(empty[4], "/Contents 5 0 R", "/Contents [5 0 R 20 0 R 21 0 R]", 1)
	empty[20] = "<< /Length 0 >>\nstream\n\nendstream"
	empty[21] = apitest.Stream("BT /F1 24 Tf 72 650 Td (Danach) Tj ET", "")
	w.add("empty.pdf", apitest.Objects(empty))

	pdf := w.pdf()
	text := strings.Join(strings.Fields(string(run(t, pdf, "pdftotext"))), " ")
	for _, want := range []string{"Lebenslauf", "Gezeichnet", "Ausgefuellt", "Quer", "Gedreht", "Davor", "Danach"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	info := string(run(t, pdf, "pdfinfo", "-f", "1", "-l", "7"))
	for _, want := range []string{`Pages: +7`, `Page +5 size: +842 x 595`, `Page +6 rot: +90`, `Form: +AcroForm`} {
		if !regexp.MustCompile(want).MatchString(info) {
			t.Errorf("%s is not in %s", want, info)
		}
	}
	// Both forms' values are drawn, not only there
	for _, page := range []int{3, 4} {
		if box := inked(render(t, pdf, page)); box.Max.Y < 450 {
			t.Errorf("page %d: nothing at the field, %v", page, box)
		}
	}
	if images := string(run(t, pdf, "pdfimages", "-list")); !strings.Contains(images, "gray") {
		t.Error(images)
	}
}

func TestTheSameDocumentsGiveTheSameBytes(t *testing.T) {
	w := newWorld(t)
	w.add("a.pdf", apitest.Encrypted(t, apitest.Pages(2), "", "owner"))
	w.add("b.png", apitest.PNG(t, apitest.Picture(40, 30, nil)))
	first := w.pdf()
	if second := w.pdf(); !bytes.Equal(first, second) {
		t.Error("the dossier changed")
	}
}

func TestFileNamesAreNoOptions(t *testing.T) {
	w := newWorld(t)
	seen := filepath.Join(t.TempDir(), "args")
	real, err := exec.LookPath("qpdf")
	if err != nil {
		t.Fatal(err)
	}
	stand := filepath.Join(t.TempDir(), "qpdf")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + seen + "\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.builder.Runner.Command = stand
	w.add("--help.pdf", apitest.Pages(1))
	w.add("@x.pdf", apitest.Pages(2))
	if got := w.build(); got.Pages != 3 || len(got.Skipped) != 0 {
		t.Errorf("%+v", got)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(arg, "@") || strings.HasSuffix(arg, "help.pdf") && !strings.HasPrefix(arg, "/") {
			t.Errorf("argument %q", arg)
		}
	}
}

func TestHostilePDFs(t *testing.T) {
	full := apitest.Pages(3)
	w := newWorld(t)
	w.add("ok.pdf", apitest.Pages(1))
	w.add("locked.pdf", apitest.Encrypted(t, apitest.Pages(1), "secret", "owner"))
	w.add("cut.pdf", full[:len(full)*6/10])
	w.add("junk.pdf", []byte("%PDF-1.4 kaputt"))
	w.add("sleeps.pdf", full)
	w.add("endless.pdf", full)
	real, err := exec.LookPath("qpdf")
	if err != nil {
		t.Fatal(err)
	}
	stand := filepath.Join(t.TempDir(), "qpdf")
	script := "#!/bin/sh\nfor last; do :; done\ncase \"$*\" in\n*--decrypt*sleeps.pdf*) exec sleep 60 ;;\n" +
		"*--decrypt*endless.pdf*) exec yes > \"$last\" ;;\nesac\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.builder.Runner = &qpdf.Runner{Command: stand, Timeout: 3 * time.Second, MaxOutput: 1 << 20}
	start := time.Now()
	got := w.build()
	if took := time.Since(start); took > 20*time.Second {
		t.Error(took)
	}
	reasons := map[string]string{}
	for _, skipped := range got.Skipped {
		reasons[skipped.Title] = skipped.Reason
		if ours := skipped.Title == "sleeps.pdf" || skipped.Title == "endless.pdf"; skipped.Failed != ours {
			t.Errorf("%s: failed %v", skipped.Title, skipped.Failed)
		}
	}
	want := map[string]string{
		"locked.pdf": "passwortgeschützt", "cut.pdf": "PDF nicht lesbar", "junk.pdf": "PDF nicht lesbar",
		"sleeps.pdf": "konnte gerade nicht verarbeitet werden", "endless.pdf": "konnte gerade nicht verarbeitet werden",
	}
	if fmt.Sprint(reasons) != fmt.Sprint(want) || len(got.Parts) != 1 || got.Pages != 1 {
		t.Errorf("parts %+v, skipped %v", got.Parts, reasons)
	}
}

func TestAFailedMergeIsAnError(t *testing.T) {
	real, err := exec.LookPath("qpdf")
	if err != nil {
		t.Fatal(err)
	}
	for name, merge := range map[string]string{
		"fails":       "exit 2",
		"lacks pages": `for last; do :; done; exec ` + real + ` --empty --pages "$4" -- "$last"`,
	} {
		w := newWorld(t)
		w.add("a.pdf", apitest.Pages(1))
		w.add("b.pdf", apitest.Pages(2))
		stand := filepath.Join(t.TempDir(), "qpdf")
		script := "#!/bin/sh\ncase \"$*\" in *--empty*) " + merge + " ;; esac\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		w.builder.Runner.Command = stand
		if result, err := w.builder.Build(t.Context(), w.docs); err == nil {
			t.Errorf("%s: %+v", name, result)
		}
		wantEmpty(t, w, 0)
	}
}

// The part of a document that is left out goes at once: it may be what filled the disk.
func TestThePartOfASkippedDocumentGoesAtOnce(t *testing.T) {
	w := newWorld(t)
	w.add("a.pdf", apitest.Pages(1))
	w.add("b.pdf", apitest.Pages(1))
	real, err := exec.LookPath("qpdf")
	if err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	stand := filepath.Join(t.TempDir(), "qpdf")
	script := "#!/bin/sh\nfor last; do :; done\ncase \"$*\" in\n*--decrypt*a.pdf*) echo half > \"$last\"; exit 2 ;;\n" +
		"*--decrypt*b.pdf*) ls \"$(dirname \"$last\")\" > " + seen + " ;;\nesac\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(stand, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.builder.Runner.Command = stand
	w.build()
	if left, err := os.ReadFile(seen); err != nil || len(left) != 0 {
		t.Errorf("left %q %v", left, err)
	}
}

// wantEmpty: of the temporary files only so many photo pages are left.
func wantEmpty(t *testing.T, w *world, pages int) {
	t.Helper()
	var left []string
	err := filepath.WalkDir(w.builder.TempDir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			left = append(left, path)
		}
		return nil
	})
	if err != nil || len(left) != pages {
		t.Errorf("left %v %v", left, err)
	}
}

func TestTemporaryFilesAreRemoved(t *testing.T) {
	w := newWorld(t)
	w.add("a.pdf", apitest.Pages(1))
	w.add("b.png", apitest.PNG(t, apitest.Picture(40, 30, nil)))
	result := w.build()
	result.Close()
	wantEmpty(t, w, 1)

	// A failure
	w.builder.Runner = &qpdf.Runner{Command: "/nowhere/qpdf"}
	if _, err := w.builder.Build(t.Context(), w.docs); err == nil {
		t.Error("no error")
	}
	wantEmpty(t, w, 1)

	// A hang-up
	stand := filepath.Join(t.TempDir(), "qpdf")
	if err := os.WriteFile(stand, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.builder.Runner = &qpdf.Runner{Command: stand}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := w.builder.Build(ctx, w.docs); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	wantEmpty(t, w, 1)
}

func TestAtMost64PhotoPagesAreKept(t *testing.T) {
	w := newWorld(t)
	one := apitest.JPEG(t, apitest.Picture(4, 3, nil), 0)
	converted := map[string]int{}
	w.builder.Fit = func(_ context.Context, path string, _ pictures.FitOptions) ([]byte, error) {
		converted[filepath.Base(path)]++
		return one, nil
	}
	for i := range 70 {
		w.add(fmt.Sprintf("%02d.jpg", i), one)
	}
	w.build().Close()
	wantEmpty(t, w, 64)
	// The oldest went first
	docs := w.docs
	w.docs = docs[6:]
	w.build().Close()
	if converted["06.jpg"] != 1 || converted["69.jpg"] != 1 {
		t.Error(converted)
	}
	w.docs = docs[:1]
	w.build().Close()
	if converted["00.jpg"] != 2 {
		t.Error(converted["00.jpg"])
	}
	wantEmpty(t, w, 64)
	// A changed file is converted again
	w.add("00.jpg", apitest.JPEG(t, apitest.Picture(5, 3, nil), 0))
	w.docs = w.docs[len(w.docs)-1:]
	w.build().Close()
	if converted["00.jpg"] != 3 {
		t.Error(converted["00.jpg"])
	}
}

// A page whose cache file is dropped while the dossier is merged is still in it.
func TestAPageIsNotRemovedUnderTheMerge(t *testing.T) {
	w := newWorld(t)
	for i := range 70 {
		w.add(fmt.Sprintf("%02d.png", i), apitest.PNG(t, apitest.Picture(4, 3, nil)))
	}
	if got := w.build(); got.Pages != 70 || len(got.Skipped) != 0 {
		t.Errorf("%d pages, %+v", got.Pages, got.Skipped)
	}
}

func TestFreshRemovesWhatAnEarlierRunLeft(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dossier")
	beside := filepath.Join(filepath.Dir(dir), "other")
	for _, path := range []string{filepath.Join(dir, "build-1", "0.pdf"), beside} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&dossier.Builder{TempDir: dir}).Fresh(); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if _, errBeside := os.Stat(beside); err != nil || len(left) != 0 || errBeside != nil {
		t.Error(left, err, errBeside)
	}
}
