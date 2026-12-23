// settings_api.py's integrations and the test reminder.

package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/integrations"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

type integrationsOutput struct{ Body integrations.Status }

func (s *server) integrationRoutes() {
	huma.Register(s.api, s.route("read_integrations", http.MethodGet, "/api/integrations", "settings"),
		func(ctx context.Context, _ *struct{}) (*integrationsOutput, error) {
			out := &integrationsOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) (err error) {
				out.Body, err = integrations.Read(ctx, tx, s.Settings, s.now())
				return err
			})
			return out, err
		})

	test := s.route("send_test_reminder", http.MethodPost, "/api/integrations/reminders/test", "settings")
	test.DefaultStatus = http.StatusNoContent
	huma.Register(s.api, test, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		err := s.Reminders.SendTest(ctx, auth.From(ctx))
		var refused *reminders.Refused
		var failed *reminders.SendError
		switch {
		case errors.As(err, &refused):
			err = apierr.New(http.StatusBadRequest, refused.Text)
		case errors.As(err, &failed):
			err = apierr.New(http.StatusBadGateway, "Versand fehlgeschlagen: "+failed.Text)
		}
		return nil, err
	})
}
