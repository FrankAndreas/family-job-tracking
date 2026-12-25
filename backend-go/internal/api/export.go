// settings_api.py's export. The ZIP is written to a temporary file, so its size is known and a failure is a 500, never
// a ZIP that is cut off.

package api

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/export"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
)

// RemoveLeftExports removes what a killed app left of an export. For the start.
func RemoveLeftExports() { export.RemoveLeft() }

func (s *server) exportRoutes() {
	op := s.route("export_data", http.MethodGet, "/api/export", "settings")
	op.Responses = fileResponses()
	huma.Register(s.api, op, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		defer giveMemoryBack()
		// Held until the answer is sent, as the file is there until then
		select {
		case s.exporting <- struct{}{}:
		default:
			return nil, apierr.New(http.StatusTooManyRequests, "Es läuft schon ein Export. Bitte warte, bis er fertig ist.")
		}
		streaming := false
		defer func() {
			if !streaming {
				<-s.exporting
			}
		}()
		file, err := export.TempFile()
		if err != nil {
			return nil, err
		}
		defer func() {
			if !streaming {
				_ = file.Close()
			}
		}()
		exporter := &export.Exporter{DB: s.DB, Dir: s.Settings.FilesDir(), Zone: s.Settings.Zone}
		if err := exporter.Write(ctx, files.Writer(file)); err != nil {
			// Without the names of files, which can name a mail's sender and subject
			return nil, inbound.Private(err)
		}
		size, err := export.Rewind(file)
		if err != nil {
			return nil, err
		}
		name := "bewerbungen-export-" + localtime.Day(s.now(), s.Settings.Zone).Format("2006-01-02") + ".zip"
		streaming = true
		return &huma.StreamResponse{Body: func(ctx huma.Context) {
			defer func() { <-s.exporting }()
			defer file.Close()
			_, w := humago.Unwrap(ctx)
			h := w.Header()
			h.Set("Content-Type", "application/zip")
			h.Set("Content-Length", strconv.FormatInt(size, 10))
			h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
			// A client that hangs up is no fault
			_, _ = io.Copy(w, file)
		}}, nil
	})
}
