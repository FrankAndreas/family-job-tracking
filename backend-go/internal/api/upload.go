// Reading a form as FastAPI does (python-multipart and Starlette): urlencoded or multipart, anything else is an empty
// form. Its files are streamed to temporary files, so several of 25 MB each don't sit in memory.
//
// From the budget's backend-go, c6e67bc.

package api

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/memtrim"
)

// uploadRequest gives a handler the request, to read its form itself once the guards have passed.
type uploadRequest struct{ request *http.Request }

// Resolve implements huma.Resolver.
func (u *uploadRequest) Resolve(ctx huma.Context) []error {
	u.request, _ = humago.Unwrap(ctx)
	return nil
}

// formFile is an uploaded file in the API's description.
type formFile string

// Schema implements huma.SchemaProvider.
func (formFile) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Format: "binary"}
}

// formValue is one value of a form's field: a text, or a file, kept in a temporary one.
type formValue struct {
	text   string
	isFile bool
	// Of a file: its name and type as sent, where it is kept, and its size, which is at most one byte past the limit
	name, contentType, path string
	size                    int64
}

// emptyFileInput is what browsers send of a file input nothing was chosen for.
func (v formValue) emptyFileInput() bool { return v.isFile && v.name == "" && v.size == 0 }

// uploadForm is the fields asked for, each with its values in the order they came.
type uploadForm struct{ values map[string][]formValue }

func (f *uploadForm) last(name string) (formValue, bool) {
	values := f.values[name]
	if len(values) == 0 {
		return formValue{}, false
	}
	return values[len(values)-1], true
}

// Close removes the temporary files.
func (f *uploadForm) Close() {
	for _, values := range f.values {
		for _, value := range values {
			if value.path == "" {
				continue
			}
			if err := os.Remove(value.path); err != nil {
				slog.Warn("A temporary upload is left", "error", err)
			}
		}
	}
}

// Starlette's limits of a form
const (
	maxField = 1024 * 1024
	maxParts = 1000
)

func badForm(text string) error { return apierr.New(http.StatusBadRequest, text) }

// watchedBody notes that the request's body broke off: the client hung up, say. Then the form is not what was sent.
type watchedBody struct {
	io.ReadCloser
	broken bool
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.broken = true
	}
	return n, err
}

// endMark notes that a multipart form's last delimiter has gone by. Go's reader tells a form without one, cut off in a
// part's header, only by chance from a whole one.
type endMark struct {
	io.ReadCloser
	mark, tail []byte
	seen       bool
}

func (e *endMark) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if !e.seen && n > 0 {
		window := append(e.tail, p[:n]...)
		e.seen = bytes.Contains(window, e.mark)
		e.tail = append([]byte(nil), window[max(0, len(window)-len(e.mark)+1):]...)
	}
	return n, err
}

// giveMemoryBack is memtrim.Soon.
var giveMemoryBack = memtrim.Soon

// readUploads reads the request's form, the fields named. The caller closes it; of an error nothing is left behind.
func readUploads(r *http.Request, fields ...string) (form *uploadForm, err error) {
	defer giveMemoryBack()
	body := &watchedBody{ReadCloser: r.Body}
	r.Body = body
	form = &uploadForm{values: map[string][]formValue{}}
	kind, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	switch kind = strings.ToLower(strings.TrimSpace(kind)); kind {
	case "multipart/form-data":
		err = readMultipart(r, form, fields)
	case "application/x-www-form-urlencoded":
		err = readURLEncoded(r.Body, form, fields)
	}
	if body.broken {
		err = badForm("There was an error parsing the body")
	}
	if err != nil {
		form.Close()
		return nil, err
	}
	return form, nil
}

func readMultipart(r *http.Request, form *uploadForm, fields []string) error {
	invalid := badForm("Invalid multipart data.")
	// A content type without a boundary is refused by the reader
	_, options, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	end := &endMark{ReadCloser: r.Body, mark: []byte("--" + options["boundary"] + "--")}
	r.Body = end
	reader, err := r.MultipartReader()
	if errors.Is(err, http.ErrMissingBoundary) {
		return badForm("Missing boundary in multipart.")
	}
	if err != nil {
		return invalid
	}
	texts, uploads := 0, 0
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF && end.seen {
			return nil
		}
		if err != nil {
			return invalid
		}
		options := formOptions(part.Header.Get("Content-Disposition"))
		name, named := options["name"]
		if !named {
			return badForm(`The Content-Disposition header field "name" must be provided.`)
		}
		filename, isFile := options["filename"]
		value := formValue{isFile: isFile, name: filename, contentType: latin1(part.Header.Get("Content-Type"))}
		wanted := slices.Contains(fields, name)
		if isFile {
			if uploads++; uploads > maxParts {
				return badForm("Too many files. Maximum number of files is " + strconv.Itoa(maxParts) + ".")
			}
			if wanted {
				value.path, value.size, err = spool(part)
			}
		} else {
			if texts++; texts > maxParts {
				return badForm("Too many fields. Maximum number of fields is " + strconv.Itoa(maxParts) + ".")
			}
			var data []byte
			data, err = io.ReadAll(io.LimitReader(part, maxField+1))
			if err == nil && len(data) > maxField {
				return badForm("Part exceeded maximum size of 1024KB.")
			}
			value.text = decoded(string(data))
		}
		if err == nil {
			_, err = io.Copy(io.Discard, part)
		}
		// A part that didn't arrive whole makes the form a wrong one: saved without it, the file would be missing unnoticed
		var disk *os.PathError
		if err != nil {
			if value.path != "" {
				_ = os.Remove(value.path)
			}
			if errors.As(err, &disk) {
				return err
			}
			return invalid
		}
		if wanted {
			form.values[name] = append(form.values[name], value)
		}
	}
}

// uploadPrefix starts the name of a form's temporary file.
const uploadPrefix = "family-jobs-upload-"

// RemoveLeftUploads removes the temporary files that a power cut or a kill left: the files of that name directly in the
// temporary folder. For the start, before a request is answered.
func RemoveLeftUploads() {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		slog.Warn("Left uploads can't be looked for", "error", err)
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), uploadPrefix) {
			continue
		}
		if err := os.Remove(filepath.Join(os.TempDir(), entry.Name())); err != nil {
			slog.Warn("A temporary upload is left", "error", err)
		}
	}
}

// spool writes a part into a temporary file, at most one byte past the limit of an upload. The path is also given with
// an error, for the caller to remove.
func spool(part io.Reader) (path string, size int64, err error) {
	file, err := os.CreateTemp("", uploadPrefix+"*")
	if err != nil {
		return "", 0, err
	}
	size, err = io.Copy(files.Writer(file), io.LimitReader(part, maxUploadBytes+1))
	return file.Name(), size, errors.Join(err, file.Close())
}

func readURLEncoded(body io.Reader, form *uploadForm, fields []string) error {
	in := bufio.NewReader(body)
	var field []byte
	count := 0
	for {
		chunk, err := in.ReadSlice('&')
		field = append(field, chunk...)
		ended := err == nil
		if ended {
			field = field[:len(field)-1]
		}
		// The "=" counts for neither name nor value
		if len(field) > maxField+1 {
			return badForm("Field exceeded maximum size of 1024KB.")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && err != io.EOF {
			return badForm("There was an error parsing the body")
		}
		if len(field) > 0 {
			if count++; count > maxParts {
				return badForm("Too many fields. Maximum number of fields is " + strconv.Itoa(maxParts) + ".")
			}
			name, value, _ := strings.Cut(string(field), "=")
			if name = unquotePlus(name); slices.Contains(fields, name) {
				form.values[name] = append(form.values[name], formValue{text: unquotePlus(value)})
			}
			field = field[:0]
		}
		if !ended {
			return nil
		}
	}
}

// unquotePlus is urllib's unquote_plus of a Latin-1 text: "+" is a space, the bytes of the "%xx" are UTF-8, and a "%"
// that starts none stays.
func unquotePlus(s string) string {
	var out strings.Builder
	var run []byte // of the ASCII characters since the last other one
	flush := func() {
		out.WriteString(strings.ToValidUTF8(string(run), "\ufffd"))
		run = run[:0]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= utf8.RuneSelf:
			flush()
			out.WriteRune(rune(c))
			continue
		case c == '+':
			c = ' '
		case c == '%' && i+2 < len(s):
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				c, i = byte(n), i+2
			}
		}
		run = append(run, c)
	}
	flush()
	return out.String()
}

// latin1 is the text of a header as Starlette reads it.
func latin1(value string) string {
	runes := make([]rune, len(value))
	for i := range len(value) {
		runes[i] = rune(value[i])
	}
	return string(runes)
}

// formOptions are the parameters of a part's Content-Disposition as python-multipart reads them: split at the ";"
// outside quotes, no "name*=" forms, the file's name without a Windows path; UTF-8, or else Latin-1.
func formOptions(header string) map[string]string {
	var segments []string
	start, quotes := 0, 0
	for i := 0; i < len(header); i++ {
		switch header[i] {
		case '"':
			if i == 0 || header[i-1] != '\\' {
				quotes++
			}
		case ';':
			if quotes%2 == 0 {
				segments = append(segments, header[start:i])
				start = i + 1
			}
		}
	}
	segments = append(segments, header[start:])
	options := map[string]string{}
	for _, segment := range segments[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(segment), "=")
		if ok {
			key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		}
		if strings.Contains(key, "*") {
			continue
		}
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = strings.ReplaceAll(strings.ReplaceAll(value[1:len(value)-1], `\\`, `\`), `\"`, `"`)
		}
		if key == "filename" && (len(value) >= 3 && value[1:3] == `:\` || strings.HasPrefix(value, `\\`)) {
			value = value[strings.LastIndex(value, `\`)+1:]
		}
		options[key] = decoded(value)
	}
	return options
}

// decoded is the text of a header's or a field's bytes: UTF-8, or else Latin-1.
func decoded(value string) string {
	if utf8.ValidString(value) {
		return value
	}
	return latin1(value)
}

// describeForm documents the form of a route's POST. Only once it is registered: Huma would read a body it knows of.
func describeForm(api huma.API, path string, schema *huma.Schema) {
	api.OpenAPI().Paths[path].Post.RequestBody = &huma.RequestBody{
		Required: true, Content: map[string]*huma.MediaType{"multipart/form-data": {Schema: schema}},
	}
}
