// Package dossier is dossier.py: the son's documents as one PDF, in the usual order. It is made in temporary files, not
// in memory; a photo's page is kept while the photo is unchanged.
package dossier

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/frankandreas/family-hub/go/pictures"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/qpdf"
)

// Why a document is left out
const (
	reasonKind = "kein PDF oder Bild – bitte als PDF hochladen"
	// ReasonMissing: the file isn't where the document says.
	ReasonMissing  = "Datei fehlt"
	reasonPassword = "passwortgeschützt"
	reasonPDF      = "PDF nicht lesbar"
	reasonImage    = "Bild zu gross oder nicht lesbar"
)

// Kind is "pdf", "image", or "" if it can't go into the dossier; by type, else by extension (phones send HEIC as
// application/octet-stream).
func Kind(contentType, filename string) string {
	contentType, _, _ = strings.Cut(contentType, ";")
	contentType = pytext.Lower(pytext.Strip(contentType))
	ext := pytext.Lower(files.Ext(filename))
	switch {
	case contentType == "application/pdf" || ext == ".pdf":
		return "pdf"
	case slices.Contains([]string{"image/jpeg", "image/png", "image/webp", "image/heic", "image/heif"}, contentType),
		slices.Contains([]string{".jpg", ".jpeg", ".png", ".webp", ".heic", ".heif"}, ext):
		return "image"
	}
	return ""
}

// Document is what the dossier takes of a document.
type Document struct {
	ID                                           int64
	Title, Category, Filename, ContentType, Path string
	InDossier                                    bool
}

// Part is a document that is in the dossier.
type Part struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Category string `json:"category"`
	Pages    int    `json:"pages"`
}

// Skipped is a document that was to be in it, and why it isn't.
type Skipped struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

// Result is a dossier. Close removes its file.
type Result struct {
	// Path is the PDF, "" when nothing could be used
	Path    string
	Size    int64
	Parts   []Part
	Skipped []Skipped
	Pages   int

	work string
}

// Close removes what was made for the dossier.
func (r *Result) Close() {
	if r.work == "" {
		return
	}
	if err := os.RemoveAll(r.work); err != nil {
		slog.Warn("Temporary files of a dossier are left", "error", err)
	}
}

// Builder makes dossiers. TempDir is a folder of the app's own for them.
type Builder struct {
	Files   files.Store
	Runner  *qpdf.Runner
	TempDir string
	// MaxPixels is the largest photo taken (0: 178,956,970); Fit converts one (nil: pictures.Fit). For the tests.
	MaxPixels int64
	Fit       func(context.Context, string, pictures.FitOptions) ([]byte, error)

	mu    sync.Mutex
	pages []cachedPage // the oldest first
	made  int
}

// photoKey is a photo as it was converted.
type photoKey struct {
	path     string
	modified int64
	size     int64
}

type cachedPage struct {
	key  photoKey
	file string
}

// maxPages is how many photo pages are kept: the preview is rebuilt after every click on the page.
const maxPages = 64

// Fresh makes the temporary folder anew: what an earlier run left in it goes. For the start.
func (b *Builder) Fresh() error {
	if err := os.RemoveAll(b.TempDir); err != nil {
		return err
	}
	return os.MkdirAll(b.TempDir, 0o700)
}

// Build makes one PDF from the documents marked for the dossier, in the given order; the others are reported. An error
// is the app's or the machine's, or ctx's: never a dossier that lacks pages of its parts.
func (b *Builder) Build(ctx context.Context, documents []Document) (result *Result, err error) {
	if err := os.MkdirAll(b.TempDir, 0o700); err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(b.TempDir, "build-")
	if err != nil {
		return nil, err
	}
	result = &Result{Parts: []Part{}, Skipped: []Skipped{}, work: work}
	defer func() {
		if err != nil {
			result.Close()
			result = nil
		}
	}()
	var parts []string
	for i, d := range documents {
		if !d.InDossier {
			continue
		}
		part := filepath.Join(work, strconv.Itoa(i)+".pdf")
		pages, reason, err := b.add(ctx, d, part)
		if err != nil {
			return result, err
		}
		if reason != "" {
			result.Skipped = append(result.Skipped, Skipped{ID: d.ID, Title: d.Title, Reason: reason})
			continue
		}
		parts = append(parts, part)
		result.Parts = append(result.Parts, Part{ID: d.ID, Title: d.Title, Category: d.Category, Pages: pages})
		result.Pages += pages
	}
	if len(parts) == 0 {
		return result, nil
	}
	out := filepath.Join(work, "dossier.pdf")
	if err := b.Runner.Merge(ctx, out, parts); err != nil {
		return result, fmt.Errorf("dossier: the merge failed: %w", err)
	}
	pages, err := b.Runner.Pages(ctx, out)
	if err != nil {
		return result, fmt.Errorf("dossier: the merged file can't be read: %w", err)
	}
	if pages != result.Pages {
		return result, fmt.Errorf("dossier: %d pages merged, %d expected", pages, result.Pages)
	}
	info, err := os.Stat(out)
	if err != nil {
		return result, err
	}
	result.Path, result.Size = out, info.Size()
	return result, nil
}

// gone tells whether there is no file at the path.
func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }

// add puts the document's pages into the file part, or says why it can't go in.
func (b *Builder) add(ctx context.Context, d Document, part string) (pages int, reason string, err error) {
	kind := Kind(d.ContentType, d.Filename)
	if kind == "" {
		return 0, reasonKind, nil
	}
	path, err := b.Files.Absolute(d.Path)
	if err != nil {
		return 0, "", err
	}
	info, err := os.Stat(path)
	if gone(err) {
		return 0, ReasonMissing, nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("dossier: document %d: %w", d.ID, errors.Unwrap(err))
	}
	if kind == "pdf" {
		pages, err = b.Runner.Prepare(ctx, path, part)
		reason = reasonPDF
	} else {
		pages, err = 1, b.photoPage(ctx, photoKey{path, info.ModTime().UnixNano(), info.Size()}, part)
		reason = reasonImage
	}
	var own *ownError
	switch {
	case ctx.Err() != nil:
		return 0, "", ctx.Err()
	case err == nil && pages > 0:
		return pages, "", nil
	case err == nil:
		return 0, reason, nil
	}
	// Moved or deleted while it was read
	if _, again := os.Stat(path); gone(again) {
		return 0, ReasonMissing, nil
	}
	switch {
	case errors.Is(err, qpdf.ErrPassword):
		return 0, reasonPassword, nil
	case errors.Is(err, qpdf.ErrUnreadable):
	case kind == "pdf", errors.As(err, &own):
		return 0, "", err
	}
	slog.Info("A document of the dossier can't be read", "id", d.ID)
	return 0, reason, nil
}

// ownError is a failure of the app's own files, never the photo's fault.
type ownError struct{ err error }

func (e *ownError) Error() string { return "dossier: a temporary file: " + e.err.Error() }
func (e *ownError) Unwrap() error { return e.err }

// photoPage puts the photo's page into the file part, converting the photo once while it is unchanged. The part is a
// link of its own, so the page stays when the cache lets it go.
func (b *Builder) photoPage(ctx context.Context, key photoKey, part string) error {
	if found, err := b.cached(key, part); found || err != nil {
		return err
	}
	fit, most := b.Fit, b.MaxPixels
	if fit == nil {
		if err := pictures.Start(); err != nil {
			return &ownError{err}
		}
		fit = pictures.Fit
	}
	if most == 0 {
		most = maxPixels
	}
	jpeg, err := fit(ctx, key.path, pictures.FitOptions{
		Formats:   []pictures.Format{pictures.JPEG, pictures.PNG, pictures.WebP, pictures.GIF, pictures.HEIC},
		MaxPixels: most, Width: pageWidth, Height: pageHeight, Quality: jpegQuality,
	})
	if err != nil {
		return err
	}
	page, err := pagePDF(jpeg)
	if err != nil {
		return err
	}
	if err := os.WriteFile(part, page, 0o600); err != nil {
		return &ownError{err}
	}
	return b.keep(key, part)
}

// cached links the kept page of the photo to part, if there is one.
func (b *Builder) cached(key photoKey, part string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.pages, func(p cachedPage) bool { return p.key == key })
	if i < 0 {
		return false, nil
	}
	err := os.Link(b.pages[i].file, part)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Somebody cleared the temporary folder
		b.pages = slices.Delete(b.pages, i, i+1)
		return false, nil
	case err != nil:
		return false, &ownError{err}
	}
	return true, nil
}

// keep notes the page in part as the photo's; the oldest goes when there are too many.
func (b *Builder) keep(key photoKey, part string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.ContainsFunc(b.pages, func(p cachedPage) bool { return p.key == key }) {
		return nil
	}
	b.made++
	file := filepath.Join(b.TempDir, "page-"+strconv.Itoa(b.made)+".pdf")
	// Left by an earlier run without Fresh, say
	_ = os.Remove(file)
	if err := os.Link(part, file); err != nil {
		return &ownError{err}
	}
	b.pages = append(b.pages, cachedPage{key, file})
	if len(b.pages) > maxPages {
		if err := os.Remove(b.pages[0].file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("A temporary page is left", "error", err)
		}
		b.pages = slices.Delete(b.pages, 0, 1)
	}
	return nil
}
