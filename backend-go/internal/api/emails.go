// inbox_api.py's routes of one e-mail, assigned or not.

package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"syscall"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
)

func (s *server) rawEmail(ctx context.Context, in *EmailPath) (*huma.StreamResponse, error) {
	var row q.Email
	if err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
		row, err = storedEmail(ctx, tx, in.EmailID)
		return err
	}); err != nil {
		return nil, err
	}
	missing := apierr.New(http.StatusNotFound, "Originalmail fehlt auf dem NAS")
	if row.RawPath.String == "" {
		return nil, missing
	}
	file, err := s.files().Absolute(row.RawPath.String)
	if err != nil {
		return nil, inbound.Private(err)
	}
	info, err := os.Stat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return nil, missing
	case err != nil:
		return nil, inbound.Private(err)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("emails: the raw mail of %d is no file", row.ID)
	}
	name := path.Base(row.RawPath.String)
	return &huma.StreamResponse{Body: func(ctx huma.Context) {
		r, w := humago.Unwrap(ctx)
		serveFile(w, r, file, "message/rfc822", name, false)
	}}, nil
}

func (s *server) emailRoutes() {
	const one = "/api/emails/{email_id}"

	huma.Register(s.api, s.route("read_email", http.MethodGet, one, "inbox"),
		func(ctx context.Context, in *EmailPath) (*emailOutput, error) { return s.readEmail(ctx, in.EmailID) })

	raw := s.route("read_raw_email", http.MethodGet, one+"/raw", "inbox")
	// A file: an answer without a schema
	raw.Responses = map[string]*huma.Response{"200": {
		Description: "The file", Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{}}},
	}}
	huma.Register(s.api, raw, s.rawEmail)
}
