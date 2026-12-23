// documents_api.py's routes: the son's application documents and the dossier made of them.

package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/dossier"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/qpdf"
)

// NewDossier is the app's maker of dossiers: its temporary files are in a folder of the app's own.
func NewDossier(settings config.Settings) *dossier.Builder {
	return &dossier.Builder{
		Files: files.Store{Dir: settings.FilesDir()}, Runner: &qpdf.Runner{},
		TempDir: filepath.Join(os.TempDir(), "family-jobs-dossier"),
	}
}

// What can be uploaded, by extension; the type is ours, never the browser's, so an HTML file can't be served as a page
// that runs scripts in the app
var allowedTypes = map[string]string{
	".pdf":  "application/pdf",
	".doc":  "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".odt":  "application/vnd.oasis.opendocument.text",
	".rtf":  "application/rtf",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
	".heic": "image/heic",
	".heif": "image/heif",
}

// DocumentOut is a document as answered.
type DocumentOut struct {
	ID            int64   `json:"id"`
	Category      string  `json:"category"`
	Title         string  `json:"title"`
	IssuedOn      *string `json:"issued_on" nullable:"true"`
	Note          string  `json:"note"`
	Outdated      bool    `json:"outdated"`
	InDossier     bool    `json:"in_dossier"`
	Position      int64   `json:"position"`
	Filename      string  `json:"filename"`
	ContentType   string  `json:"content_type"`
	Size          int64   `json:"size"`
	CreatedAt     string  `json:"created_at"`
	CreatedByName *string `json:"created_by_name" nullable:"true"`
	DossierOk     bool    `json:"dossier_ok"`
}

func documentOut(ctx context.Context, tx *q.Queries, d q.Document) (DocumentOut, error) {
	name, err := creatorName(ctx, tx, d.CreatedBy)
	out := DocumentOut{
		ID: d.ID, Category: d.Category, Title: d.Title, Note: d.Note, Outdated: d.Outdated, InDossier: d.InDossier,
		Position: d.Position, Filename: d.Filename, ContentType: d.ContentType, Size: d.Size,
		CreatedAt: localtime.ISO(d.CreatedAt.Time), CreatedByName: name,
		DossierOk: dossier.Kind(d.ContentType, d.Filename) != "",
	}
	if d.IssuedOn.Valid {
		day := d.IssuedOn.V.Format("2006-01-02")
		out.IssuedOn = &day
	}
	return out, err
}

// orderedDocuments are all documents in dossier order: category, then position.
func orderedDocuments(ctx context.Context, tx *q.Queries) ([]q.Document, error) {
	rows, err := tx.AllDocuments(ctx)
	rank := func(category string) int {
		if i := slices.Index(files.Categories, category); i >= 0 {
			return i
		}
		return len(files.Categories)
	}
	slices.SortFunc(rows, func(a, b q.Document) int {
		return cmp.Or(cmp.Compare(rank(a.Category), rank(b.Category)), cmp.Compare(a.Position, b.Position),
			cmp.Compare(a.ID, b.ID))
	})
	return rows, err
}

// documentsOut are the documents of the category, or all ("").
func documentsOut(ctx context.Context, tx *q.Queries, category string) ([]DocumentOut, error) {
	rows, err := orderedDocuments(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := []DocumentOut{}
	for _, row := range rows {
		if category != "" && row.Category != category {
			continue
		}
		document, err := documentOut(ctx, tx, row)
		if err != nil {
			return nil, err
		}
		out = append(out, document)
	}
	return out, nil
}

// firstPosition puts a document before the others of its category.
func firstPosition(ctx context.Context, tx *q.Queries, category string) (int64, error) {
	lowest, err := tx.LowestPosition(ctx, category)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return lowest - 1, err
}

func storedDocument(ctx context.Context, tx *q.Queries, id int64) (q.Document, error) {
	row, err := tx.DocumentByID(ctx, id)
	return orNotFound(row, err, "Unterlage nicht gefunden")
}

// documentUpload is what upload_document takes of its form.
type documentUpload struct {
	file                            formValue
	category, title, issuedOn, note string
}

// readDocumentForm checks the form's fields as FastAPI does, all at once.
func readDocumentForm(form *uploadForm) (out documentUpload, err error) {
	var wrong []apierr.ValidationItem
	fail := func(kind, message, name string) {
		wrong = append(wrong, apierr.ValidationItem{Type: kind, Loc: []any{"body", name}, Msg: message})
	}
	// The order of upload_document's parameters
	file, sent := form.last("file")
	switch {
	case !sent || !file.isFile && file.text == "" || file.emptyFileInput():
		fail("missing", "Field required", "file")
	case !file.isFile:
		fail("value_error", "Value error, Expected UploadFile, received: <class 'str'>", "file")
	}
	out.file = file
	text := func(name string, required bool) string {
		value, sent := form.last(name)
		switch {
		case !sent || !value.isFile && value.text == "" || value.emptyFileInput():
			if required {
				fail("missing", "Field required", name)
			}
		case value.isFile:
			fail("string_type", "Input should be a valid string", name)
		}
		return value.text
	}
	out.category, out.title = text("category", true), text("title", false)
	out.issuedOn, out.note = text("issued_on", false), text("note", false)
	if len(wrong) > 0 {
		return out, &apierr.Error{Status: http.StatusUnprocessableEntity, Detail: wrong}
	}
	return out, nil
}

type documentOutput struct{ Body DocumentOut }
type documentsOutput struct{ Body []DocumentOut }

func (s *server) uploadDocument(ctx context.Context, in *struct{ uploadRequest }) (*documentOutput, error) {
	upload, err := readUploads(in.request, "file", "category", "title", "issued_on", "note")
	if err != nil {
		return nil, err
	}
	defer upload.Close()
	form, err := readDocumentForm(upload)
	if err != nil {
		return nil, err
	}
	refuse := func(status int, text string) (*documentOutput, error) { return nil, apierr.New(status, text) }
	if !slices.Contains(files.Categories, form.category) {
		return refuse(http.StatusUnprocessableEntity, "Unbekannte Kategorie")
	}
	var issued stored.NullDate
	if pytext.Strip(form.issuedOn) != "" {
		day, ok := pytext.DateFromISO(form.issuedOn)
		if !ok {
			return refuse(http.StatusUnprocessableEntity, "Ungültiges Datum")
		}
		issued = stored.NullDate{V: stored.Date{Time: day}, Valid: true}
	}
	filename := cmp.Or(form.file.name, "dokument")
	contentType, ok := allowedTypes[pytext.Lower(files.Ext(filename))]
	switch {
	case !ok:
		return refuse(http.StatusUnprocessableEntity,
			"Erlaubt sind PDF, Word-Dateien (doc, docx, odt, rtf) und Fotos (jpg, png, heic)")
	case form.file.size == 0:
		return refuse(http.StatusUnprocessableEntity, "Die Datei ist leer")
	case form.file.size > maxUploadBytes:
		return refuse(http.StatusRequestEntityTooLarge, form.file.name+" ist grösser als 25 MB")
	}
	title := pytext.Cut(pytext.Strip(form.title), 200)
	if title == "" {
		title = filename
		if at := strings.LastIndexByte(filename, '.'); at >= 0 {
			title = filename[:at]
		}
	}
	day := issued.V
	if !issued.Valid {
		day = localtime.Day(s.now(), s.Settings.Zone)
	}
	// The file first, outside any transaction
	content, err := os.Open(form.file.path)
	if err != nil {
		return nil, err
	}
	path, size, err := s.files().Document(form.category, day, title, filename, content)
	if err = errors.Join(err, content.Close()); err != nil {
		return nil, inbound.Private(err)
	}
	me, out := auth.From(ctx), &documentOutput{}
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		position, err := firstPosition(ctx, tx, form.category)
		if err != nil {
			return err
		}
		row, err := tx.InsertDocument(ctx, q.InsertDocumentParams{
			Category: form.category, Title: title, IssuedOn: issued, Note: form.note,
			// Word files can't go into the dossier: start them unticked
			InDossier: dossier.Kind(contentType, filename) != "",
			Position:  position, Filename: filename, Path: path, ContentType: contentType, Size: size,
			CreatedBy: sql.NullInt64{Int64: me.ID, Valid: true}, CreatedAt: stored.Time{Time: s.now()},
		})
		if err != nil {
			return err
		}
		out.Body, err = documentOut(ctx, tx, row)
		return err
	})
	if err != nil {
		// Not saved: don't leave the file behind
		if removeErr := s.files().Delete(path); removeErr != nil {
			slog.Error("The file of a document that wasn't saved is left", "error", inbound.Private(removeErr))
		}
		return nil, err
	}
	return out, nil
}

// DocumentPath is the document of the path.
type DocumentPath struct {
	DocumentID int64 `path:"document_id"`
}

type categoryPatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (categoryPatch) Schema(huma.Registry) *huma.Schema { return enumSchema(files.Categories, true) }

// titlePatch is the change of a title: trimmed, and not empty (check_title).
type titlePatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (titlePatch) Schema(huma.Registry) *huma.Schema { return textSchema(200, true) }

// Resolve implements huma.ResolverWithPath.
func (c *titlePatch) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	if *c.Value = pytext.Strip(*c.Value); *c.Value == "" {
		return []error{apierr.Rule(path.String(), "Titel fehlt")}
	}
	return nil
}

// DocumentPatch changes a document: fields left out stay as they are; null clears only the date.
type DocumentPatch struct {
	Category  categoryPatch        `json:"category,omitempty" required:"false"`
	Title     titlePatch           `json:"title,omitempty" required:"false"`
	IssuedOn  dateChange           `json:"issued_on,omitempty" required:"false"`
	Note      textPatch[unlimited] `json:"note,omitempty" required:"false"`
	Outdated  flagChange           `json:"outdated,omitempty" required:"false"`
	InDossier flagChange           `json:"in_dossier,omitempty" required:"false"`
}

// DocumentMoveIn moves a document among those of its category.
type DocumentMoveIn struct {
	Direction string `json:"direction" enum:"up,down"`
}

func (s *server) updateDocument(ctx context.Context, id int64, body DocumentPatch) (*documentOutput, error) {
	out := &documentOutput{}
	var from, to string
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		row, err := storedDocument(ctx, tx, id)
		if err != nil {
			return err
		}
		if category := body.Category.Value; category != nil && *category != row.Category {
			if row.Position, err = firstPosition(ctx, tx, *category); err != nil {
				return err
			}
			moved, err := s.files().MoveDocument(row.Path, *category)
			if err != nil {
				return inbound.Private(err)
			}
			from, to = row.Path, moved
			row.Path, row.Category = moved, *category
		}
		put(&row.Title, body.Title.Value)
		put(&row.Note, body.Note.Value)
		if body.IssuedOn.Set {
			row.IssuedOn = body.IssuedOn.date
		}
		if v := body.Outdated.Value; v != nil {
			row.Outdated = *v
		}
		if v := body.InDossier.Value; v != nil {
			row.InDossier = *v
		}
		if v := body.Outdated.Value; v != nil && *v {
			row.InDossier = false
		}
		if err := tx.UpdateDocument(ctx, q.UpdateDocumentParams{
			Category: row.Category, Title: row.Title, IssuedOn: row.IssuedOn, Note: row.Note, Outdated: row.Outdated,
			InDossier: row.InDossier, Position: row.Position, Path: row.Path, ID: row.ID,
		}); err != nil {
			return err
		}
		out.Body, err = documentOut(ctx, tx, row)
		return err
	})
	if err != nil && from != to {
		s.putDocumentBack(ctx, id, to, from)
	}
	return out, err
}

// putDocumentBack undoes a move that wasn't saved. Where its old name is taken by now, it gets the next free one, which
// the row then has.
func (s *server) putDocumentBack(ctx context.Context, id int64, moved, old string) {
	back, err := s.files().PutBack(moved, old)
	if err == nil && back != old {
		err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
			return tx.SetDocumentPath(ctx, q.SetDocumentPathParams{Path: back, ID: id})
		})
	}
	if err != nil {
		slog.Error("A document's file isn't where the database has it", "id", id, "error", inbound.Private(err))
	}
}

// moveDocument swaps with the neighbour in the same category; at the top or bottom nothing changes.
func (s *server) moveDocument(ctx context.Context, id int64, direction string) (*documentsOutput, error) {
	out := &documentsOutput{}
	err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		d, err := storedDocument(ctx, tx, id)
		if err != nil {
			return err
		}
		all, err := orderedDocuments(ctx, tx)
		if err != nil {
			return err
		}
		// Current and outdated documents are listed apart: move only among those shown together
		siblings := slices.DeleteFunc(all, func(x q.Document) bool {
			return x.Category != d.Category || x.Outdated != d.Outdated
		})
		index := slices.IndexFunc(siblings, func(x q.Document) bool { return x.ID == d.ID })
		other := index + 1
		if direction == "up" {
			other = index - 1
		}
		if other >= 0 && other < len(siblings) {
			positions := make([]int64, len(siblings))
			for i, x := range siblings {
				positions[i] = x.Position
			}
			// Equal positions (shouldn't happen) would make the swap a no-op: spread them first
			if positions[other] == positions[index] {
				for i := range positions {
					positions[i] = int64(i)
				}
			}
			positions[index], positions[other] = positions[other], positions[index]
			for i, x := range siblings {
				if positions[i] == x.Position {
					continue
				}
				if err := tx.SetDocumentPosition(ctx, q.SetDocumentPositionParams{Position: positions[i], ID: x.ID}); err != nil {
					return err
				}
			}
		}
		out.Body, err = documentsOut(ctx, tx, d.Category)
		return err
	})
	return out, err
}

// dossierDocuments are the documents as the dossier takes them, in its order.
func (s *server) dossierDocuments(ctx context.Context) (out []dossier.Document, err error) {
	err = s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
		rows, err := orderedDocuments(ctx, tx)
		for _, d := range rows {
			out = append(out, dossier.Document{
				ID: d.ID, Title: d.Title, Category: d.Category, Filename: d.Filename, ContentType: d.ContentType,
				Path: d.Path, InDossier: d.InDossier,
			})
		}
		return err
	})
	return out, err
}

// buildDossier makes the dossier of the documents as they are. It reads the rows and then builds, without the database:
// a file that was moved meanwhile is looked for again where the database then has it.
func (s *server) buildDossier(ctx context.Context) (*dossier.Result, error) {
	// A request whose client is gone ends the work: ctx is the request's
	documents, err := s.dossierDocuments(ctx)
	if err != nil {
		return nil, err
	}
	defer giveMemoryBack()
	for attempt := 1; ; attempt++ {
		result, err := s.Dossier.Build(ctx, documents)
		if err != nil {
			return nil, inbound.Private(err)
		}
		missing := slices.ContainsFunc(result.Skipped, func(x dossier.Skipped) bool { return x.Reason == dossier.ReasonMissing })
		if !missing || attempt == 3 {
			return result, nil
		}
		now, err := s.dossierDocuments(ctx)
		if err != nil {
			result.Close()
			return nil, err
		}
		if slices.Equal(now, documents) {
			return result, nil
		}
		result.Close()
		documents = now
	}
}

type previewOutput struct {
	Body struct {
		Parts   []dossier.Part    `json:"parts"`
		Skipped []dossier.Skipped `json:"skipped"`
		Pages   int               `json:"pages"`
		Size    int64             `json:"size"`
	}
}

func (s *server) documentRoutes() {
	const (
		collection = "/api/documents"
		one        = "/api/documents/{document_id}"
	)
	list := s.route("list_documents", http.MethodGet, collection, "documents")
	huma.Register(s.api, list, func(ctx context.Context, _ *struct{}) (*documentsOutput, error) {
		out := &documentsOutput{}
		err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
			out.Body, err = documentsOut(ctx, tx, "")
			return err
		})
		return out, err
	})

	upload := s.route("upload_document", http.MethodPost, collection, "documents")
	upload.DefaultStatus = http.StatusCreated
	huma.Register(s.api, upload, s.uploadDocument)
	form := reflect.TypeFor[Body_upload_document_api_documents_post]()
	describeForm(s.api, collection, s.api.OpenAPI().Components.Schemas.Schema(form, true, ""))

	huma.Register(s.api, s.route("dossier_preview", http.MethodGet, collection+"/dossier", "documents"),
		func(ctx context.Context, _ *struct{}) (*previewOutput, error) {
			result, err := s.buildDossier(ctx)
			if err != nil {
				return nil, err
			}
			defer result.Close()
			out := &previewOutput{}
			out.Body.Parts, out.Body.Skipped = result.Parts, result.Skipped
			out.Body.Pages, out.Body.Size = result.Pages, result.Size
			return out, nil
		})

	pdf := s.route("dossier_pdf", http.MethodGet, collection+"/dossier.pdf", "documents")
	pdf.Responses = fileResponses()
	huma.Register(s.api, pdf, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		result, err := s.buildDossier(ctx)
		if err != nil {
			return nil, err
		}
		// A dossier that lacks a document for no fault of the document's isn't sent: it could go to a company like that
		if i := slices.IndexFunc(result.Skipped, func(x dossier.Skipped) bool { return x.Failed }); i >= 0 {
			title := result.Skipped[i].Title
			result.Close()
			return notMade(title)
		}
		if result.Path == "" {
			result.Close()
			return nil, apierr.New(http.StatusNotFound, "Keine Unterlage kann ins Dossier")
		}
		file, err := os.Open(result.Path)
		// Open, the file can be read on when it is removed
		result.Close()
		if err != nil {
			return nil, err
		}
		name := "Bewerbungsdossier_" + localtime.Day(s.now(), s.Settings.Zone).Format("2006-01-02") + ".pdf"
		return &huma.StreamResponse{Body: func(ctx huma.Context) {
			defer file.Close()
			_, w := humago.Unwrap(ctx)
			h := w.Header()
			h.Set("Content-Type", "application/pdf")
			h.Set("Content-Length", strconv.FormatInt(result.Size, 10))
			h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
			// A client that hangs up is no fault
			_, _ = io.Copy(w, file)
		}}, nil
	})

	huma.Register(s.api, s.route("update_document", http.MethodPatch, one, "documents"),
		func(ctx context.Context, in *struct {
			DocumentPath
			Body DocumentPatch
		}) (*documentOutput, error) {
			return s.updateDocument(ctx, in.DocumentID, in.Body)
		})

	huma.Register(s.api, s.route("move_document", http.MethodPost, one+"/move", "documents"),
		func(ctx context.Context, in *struct {
			DocumentPath
			Body DocumentMoveIn
		}) (*documentsOutput, error) {
			return s.moveDocument(ctx, in.DocumentID, in.Body.Direction)
		})

	huma.Register(s.api, s.route("delete_document", http.MethodDelete, one, "documents"),
		func(ctx context.Context, in *DocumentPath) (*struct{}, error) {
			return nil, s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := storedDocument(ctx, tx, in.DocumentID)
				if err != nil {
					return err
				}
				// The file before the row, as Python does (spec "Python's faults")
				if err := s.files().Delete(row.Path); err != nil {
					return inbound.Private(err)
				}
				return tx.DeleteDocument(ctx, row.ID)
			})
		})

	get := s.route("download_document", http.MethodGet, one+"/file", "documents")
	get.Responses = fileResponses()
	huma.Register(s.api, get, func(ctx context.Context, in *DocumentPath) (*huma.StreamResponse, error) {
		var row q.Document
		if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
			row, err = storedDocument(ctx, tx, in.DocumentID)
			return err
		}); err != nil {
			return nil, err
		}
		path, err := s.files().Absolute(row.Path)
		if err != nil {
			return nil, inbound.Private(err)
		}
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
			return nil, apierr.New(http.StatusNotFound, "Datei fehlt auf dem NAS")
		case err != nil:
			return nil, inbound.Private(err)
		case !info.Mode().IsRegular():
			return nil, fmt.Errorf("documents: the file of %d is no file", row.ID)
		}
		return &huma.StreamResponse{Body: func(ctx huma.Context) {
			r, w := humago.Unwrap(ctx)
			// Only PDFs and photos open in the browser; anything else is a download
			serveFile(w, r, path, row.ContentType, row.Filename, dossier.Kind(row.ContentType, row.Filename) != "")
		}}, nil
	})
}

// notMade is the 500 of a download that names the document that couldn't be processed.
func notMade(title string) (*huma.StreamResponse, error) {
	body, err := json.Marshal(map[string]string{"detail": `"` + title + `" konnte nicht ins Dossier aufgenommen ` +
		`werden. Versuche es nochmals oder nimm die Unterlage aus dem Dossier.`})
	if err != nil {
		return nil, err
	}
	return &huma.StreamResponse{Body: func(ctx huma.Context) {
		_, w := humago.Unwrap(ctx)
		keepAnswer(w)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(body)
	}}, nil
}

// fileResponses describe an answer that is a file: without a schema.
func fileResponses() map[string]*huma.Response {
	return map[string]*huma.Response{"200": {
		Description: "The file", Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}},
	}}
}

// Body_upload_document_api_documents_post is the form in the API's description, under the name FastAPI gives it.
type Body_upload_document_api_documents_post struct {
	File     formFile `json:"file"`
	Category string   `json:"category"`
	Title    string   `json:"title,omitempty" required:"false"`
	IssuedOn string   `json:"issued_on,omitempty" required:"false"`
	Note     string   `json:"note,omitempty" required:"false"`
}
