// applications_api.py's routes of the stored files, and how a file is sent (Starlette's FileResponse).

package api

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
)

// AttachmentPath is the file of the path.
type AttachmentPath struct {
	AttachmentID int64 `path:"attachment_id"`
}

func storedAttachment(ctx context.Context, tx *q.Queries, id int64) (q.Attachment, error) {
	row, err := tx.AttachmentByID(ctx, id)
	return orNotFound(row, err, "Datei nicht gefunden")
}

func pathsOf(attachments []q.Attachment) []string {
	var paths []string
	for _, attachment := range attachments {
		paths = append(paths, attachment.Path)
	}
	return paths
}

// deleteFiles removes the files of rows that are gone. Only once that is saved: a row without its file would be a loss,
// while a file that can't be removed is just left over.
func (s *server) deleteFiles(paths []string) {
	for _, path := range paths {
		if err := s.files().Delete(path); err != nil {
			slog.Error("A deleted entry's file is left", "error", inbound.Private(err))
		}
	}
}

func (s *server) attachmentRoutes() {
	const one = "/api/attachments/{attachment_id}"

	get := s.route("download_attachment", http.MethodGet, one, "applications")
	// A file: an answer without a schema
	get.Responses = map[string]*huma.Response{"200": {
		Description: "The file", Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}},
	}}
	huma.Register(s.api, get, func(ctx context.Context, in *AttachmentPath) (*huma.StreamResponse, error) {
		var row q.Attachment
		if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
			row, err = storedAttachment(ctx, tx, in.AttachmentID)
			return err
		}); err != nil {
			return nil, err
		}
		// The errors are logged: without the file's name, which can name a mail's sender and attachment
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
			return nil, fmt.Errorf("attachments: the file of %d is no file", row.ID)
		}
		return &huma.StreamResponse{Body: func(ctx huma.Context) {
			r, w := humago.Unwrap(ctx)
			serveFile(w, r, path, row.ContentType, row.Filename, false)
		}}, nil
	})

	huma.Register(s.api, s.route("delete_attachment", http.MethodDelete, one, "applications"),
		func(ctx context.Context, in *AttachmentPath) (*struct{}, error) {
			// An e-mail's file may be on the move
			held := s.mail.Hold()
			defer held.Release()
			var row q.Attachment
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
				if row, err = storedAttachment(ctx, tx, in.AttachmentID); err != nil {
					return err
				}
				return tx.DeleteAttachment(ctx, row.ID)
			})
			if err == nil {
				s.deleteFiles([]string{row.Path})
			}
			return nil, err
		})
}

// serveFile sends the file at path as Starlette's FileResponse does, to download under name, or inline.
func serveFile(w http.ResponseWriter, r *http.Request, path, contentType, name string, inline bool) {
	file, err := os.Open(path)
	var info os.FileInfo
	if err == nil {
		defer func() {
			if err := file.Close(); err != nil {
				slog.Warn("Closing a file failed", "error", inbound.Private(err))
			}
		}()
		info, err = file.Stat()
	}
	if err != nil {
		slog.Error("A file can't be sent", "error", inbound.Private(err))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	h := w.Header()
	h.Set("Content-Type", withCharset(contentType))
	h.Set("Content-Disposition", disposition(kind, name))
	h.Set("ETag", fileETag(info.ModTime(), info.Size()))
	// Starlette answers no 304 or 412: the file again, or the part asked for (Range, If-Range)
	for _, header := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		r.Header.Del(header)
	}
	http.ServeContent(w, r, "", info.ModTime(), file)
}

// withCharset is the Content-Type Starlette sends: a text's without a charset is said to be UTF-8.
func withCharset(contentType string) string {
	if strings.HasPrefix(contentType, "text/") && !strings.Contains(strings.ToLower(contentType), "charset=") {
		return contentType + "; charset=utf-8"
	}
	return contentType
}

// disposition is the Content-Disposition of Starlette's FileResponse: a plain name in quotes, any other
// percent-encoded as urllib's quote does it.
func disposition(kind, name string) string {
	const plain = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~/"
	var quoted strings.Builder
	for _, b := range []byte(name) {
		if strings.IndexByte(plain, b) >= 0 {
			quoted.WriteByte(b)
		} else {
			fmt.Fprintf(&quoted, "%%%02X", b)
		}
	}
	if quoted.String() == name {
		return kind + `; filename="` + name + `"`
	}
	return kind + "; filename*=utf-8''" + quoted.String()
}

// fileETag is Starlette's: the md5 of "<st_mtime>-<size>", the time as Python prints the float.
func fileETag(modified time.Time, size int64) string {
	seconds := float64(modified.Unix()) + float64(float64(modified.Nanosecond())*1e-9)
	text := strconv.FormatFloat(seconds, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	sum := md5.Sum([]byte(text + "-" + strconv.FormatInt(size, 10)))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}
