package api_test

// tests/test_dossier.py; what of it looks at a page or a kind is in internal/dossier.

import (
	"bytes"
	"context"
	"image/color"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/frankandreas/family-hub/go/pictures"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

func add(t *testing.T, c *apitest.Client, name string, content []byte, contentType, category, title string) map[string]any {
	t.Helper()
	fields := map[string]string{}
	if title != "" {
		fields["title"] = title
	}
	return uploaded(t, c, upload{name: name, content: content, contentType: contentType, category: category, fields: fields})
}

func addPDF(t *testing.T, c *apitest.Client, name string, content []byte, title string) map[string]any {
	t.Helper()
	return add(t, c, name, content, "application/pdf", "", title)
}

type previewOut struct {
	Parts []struct {
		ID       float64
		Title    string
		Category string
		Pages    int
	}
	Skipped []struct {
		ID     float64
		Title  string
		Reason string
	}
	Pages int
	Size  int
}

func preview(t *testing.T, c *apitest.Client) (out previewOut) {
	t.Helper()
	c.Get("/api/documents/dossier").Want(http.StatusOK).Decode(&out)
	return out
}

func (p previewOut) titles() []string {
	out := []string{}
	for _, part := range p.Parts {
		out = append(out, part.Title)
	}
	return out
}

func (p previewOut) reasons() map[float64]string {
	out := map[float64]string{}
	for _, skipped := range p.Skipped {
		out[skipped.ID] = skipped.Reason
	}
	return out
}

func download(c *apitest.Client) *apitest.Response { return c.Get("/api/documents/dossier.pdf") }

// poppler runs one of Poppler's tools on the PDF.
func poppler(t *testing.T, pdf []byte, tool string, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "look.pdf")
	if err := os.WriteFile(path, pdf, 0o600); err != nil {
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
	return string(out)
}

var pageSizes = regexp.MustCompile(`(?m)^Page +\d+ size: +([0-9.]+) x ([0-9.]+) pts`)

// sizes are the pages' sizes in points.
func sizes(t *testing.T, pdf []byte) [][2]float64 {
	t.Helper()
	var out [][2]float64
	for _, found := range pageSizes.FindAllStringSubmatch(poppler(t, pdf, "pdfinfo", "-f", "1", "-l", "1000"), -1) {
		width, _ := strconv.ParseFloat(found[1], 64)
		height, _ := strconv.ParseFloat(found[2], 64)
		out = append(out, [2]float64{width, height})
	}
	return out
}

func heic(t *testing.T, width, height int) []byte {
	t.Helper()
	if err := pictures.Start(); err != nil {
		t.Fatal(err)
	}
	image, err := vips.NewImageFromBuffer(apitest.PNG(t, apitest.Picture(width, height, color.RGBA{B: 255, A: 255})))
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	out, _, err := image.ExportHeif(vips.NewHeifExportParams())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHeicPhotoFromAPhone(t *testing.T) {
	_, admins := signedIn(t)
	add(t, admins, "IMG_0001.HEIC", heic(t, 300, 200), "application/octet-stream", "certificate", "")
	if got := preview(t, admins); got.Pages != 1 {
		t.Errorf("%+v", got)
	}
}

func TestDossierOrderPagesAndA4(t *testing.T) {
	_, admins := signedIn(t)
	reportOld := addPDF(t, admins, "z1.pdf", apitest.PDF("alt 1", "alt 2"), "Zeugnis alt")
	reportNew := addPDF(t, admins, "z2.pdf", apitest.PDF("neu"), "Zeugnis neu")
	cv := add(t, admins, "cv.png", apitest.PNG(t, apitest.Picture(400, 300, nil)), "image/png", "cv", "Lebenslauf")
	letter := add(t, admins, "m.pdf", apitest.PDF("Brief"), "application/pdf", "letter", "Brief")
	info := preview(t, admins)
	var ids []float64
	var pages []int
	for _, part := range info.Parts {
		ids, pages = append(ids, part.ID), append(pages, part.Pages)
	}
	want := []float64{letter["id"].(float64), cv["id"].(float64), reportNew["id"].(float64), reportOld["id"].(float64)}
	if !slices.Equal(ids, want) || !slices.Equal(pages, []int{1, 1, 1, 2}) || info.Pages != 5 {
		t.Fatalf("%+v", info)
	}
	got := download(admins).Want(200)
	if got.Header.Get("Content-Type") != "application/pdf" ||
		!strings.Contains(got.Header.Get("Content-Disposition"), "Bewerbungsdossier_") {
		t.Errorf("%v", got.Header)
	}
	if info.Size != len(got.Body) || got.Header.Get("Content-Length") != strconv.Itoa(len(got.Body)) {
		t.Errorf("size %d, %d sent, length %s", info.Size, len(got.Body), got.Header.Get("Content-Length"))
	}
	all := sizes(t, got.Body)
	if len(all) != 5 {
		t.Fatalf("%d pages", len(all))
	}
	if photo := all[1]; abs(photo[0]-595.3) >= 1 || abs(photo[1]-841.9) >= 1 {
		t.Errorf("the photo's page is %v", photo)
	}
	// The pages in their order, and the photo really shows
	if text := strings.Fields(poppler(t, got.Body, "pdftotext")); !slices.Equal(text, strings.Fields("Brief neu alt 1 alt 2")) {
		t.Errorf("text %v", text)
	}
	if images := poppler(t, got.Body, "pdfimages", "-list"); !regexp.MustCompile(`(?m)^ +2 +0 image +400 +300 +rgb`).MatchString(images) {
		t.Errorf("images %s", images)
	}
}

func abs(x float64) float64 { return max(x, -x) }

func TestDossierLeavesOutUntickedAndOutdated(t *testing.T) {
	_, admins := signedIn(t)
	keep := addPDF(t, admins, "a.pdf", apitest.Pages(1), "")
	unticked := addPDF(t, admins, "b.pdf", apitest.Pages(1), "")
	old := addPDF(t, admins, "c.pdf", apitest.Pages(1), "")
	admins.Patch(docPath(unticked), map[string]any{"in_dossier": false}).Want(200)
	admins.Patch(docPath(old), map[string]any{"outdated": true}).Want(200)
	if info := preview(t, admins); len(info.Parts) != 1 || info.Parts[0].ID != keep["id"] {
		t.Errorf("%+v", info)
	}
}

func TestDossierSkipsWhatItCannotUse(t *testing.T) {
	w, admins := signedIn(t)
	addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
	word := add(t, admins, "cv.docx", []byte("PK\x03\x04 word"), "application/octet-stream", "", "Word")
	admins.Patch(docPath(word), map[string]any{"in_dossier": true}).Want(200)
	locked := addPDF(t, admins, "l.pdf", apitest.Encrypted(t, apitest.Pages(1), "geheim", "geheim"), "Gesperrt")
	broken := addPDF(t, admins, "x.pdf", []byte("%PDF-1.4 kaputt"), "Kaputt")
	gone := addPDF(t, admins, "g.pdf", apitest.Pages(1), "Weg")
	if err := os.Remove(filepath.Join(w.FilesDir, storedPath(t, w, gone))); err != nil {
		t.Fatal(err)
	}
	info := preview(t, admins)
	if !slices.Equal(info.titles(), []string{"OK"}) {
		t.Errorf("parts %v", info.titles())
	}
	reasons := info.reasons()
	if !strings.Contains(reasons[word["id"].(float64)], "PDF") ||
		reasons[locked["id"].(float64)] != "passwortgeschützt" ||
		reasons[broken["id"].(float64)] != "PDF nicht lesbar" || reasons[gone["id"].(float64)] != "Datei fehlt" {
		t.Errorf("reasons %v", reasons)
	}
}

func TestPDFProtectedOnlyAgainstEditingGoesIn(t *testing.T) {
	_, admins := signedIn(t)
	addPDF(t, admins, "o.pdf", apitest.Encrypted(t, apitest.Pages(2), "", "owner"), "")
	info := preview(t, admins)
	if info.Pages != 2 || len(info.Skipped) != 0 {
		t.Errorf("%+v", info)
	}
}

func TestEmptyDossier(t *testing.T) {
	_, admins := signedIn(t)
	got := admins.Get("/api/documents/dossier").Want(200)
	if string(bytes.TrimSpace(got.Body)) != `{"parts":[],"skipped":[],"pages":0,"size":0}` {
		t.Errorf("%s", got.Body)
	}
	wantRefusal(t, download(admins), 404, "Keine Unterlage kann ins Dossier")
}

func TestDossierNeedsLogin(t *testing.T) {
	download(apitest.New(t).Client()).Want(http.StatusUnauthorized)
}

func TestAnOversizedPhotoIsSkippedAndTheRestStillWorks(t *testing.T) {
	w, admins := signedIn(t)
	w.Dossier.MaxPixels = 1000
	addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
	big := add(t, admins, "big.png", apitest.PNG(t, apitest.Picture(400, 300, nil)), "image/png", "", "Riesig")
	info := preview(t, admins)
	if !slices.Equal(info.titles(), []string{"OK"}) || len(info.Skipped) != 1 || info.Skipped[0].ID != big["id"] ||
		info.Skipped[0].Reason != "Bild zu gross oder nicht lesbar" {
		t.Errorf("%+v", info)
	}
	download(admins).Want(200)
}

// standIn makes the app run this shell script for qpdf; "$real" in it is qpdf itself.
func standIn(t *testing.T, w *apitest.World, script string) {
	t.Helper()
	real, err := exec.LookPath("qpdf")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "qpdf")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nreal="+real+"\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.Dossier.Runner.Command = path
}

func TestAPDFFailingHalfWayLeavesNoPagesBehind(t *testing.T) {
	w, admins := signedIn(t)
	addPDF(t, admins, "ok.pdf", apitest.Pages(1), "OK")
	addPDF(t, admins, "bad.pdf", apitest.Pages(3), "Halb")
	// Of "Halb" it writes the copy and then fails
	standIn(t, w, `case "$*" in *--decrypt*Halb*) "$real" "$@"; exit 2 ;; esac; exec "$real" "$@"`)
	if info := preview(t, admins); !slices.Equal(info.titles(), []string{"OK"}) || info.Pages != 1 {
		t.Errorf("%+v", info)
	}
	if got := sizes(t, download(admins).Want(200).Body); len(got) != 1 {
		t.Errorf("%d pages", len(got))
	}
}

func TestImagesAreConvertedOnceWhileUnchanged(t *testing.T) {
	w, admins := signedIn(t)
	add(t, admins, "a.png", apitest.PNG(t, apitest.Picture(400, 300, nil)), "image/png", "", "")
	var calls atomic.Int32
	w.Dossier.Fit = func(ctx context.Context, path string, o pictures.FitOptions) ([]byte, error) {
		calls.Add(1)
		return pictures.Fit(ctx, path, o)
	}
	preview(t, admins)
	preview(t, admins)
	download(admins).Want(200)
	if calls.Load() != 1 {
		t.Errorf("converted %d times", calls.Load())
	}
}
