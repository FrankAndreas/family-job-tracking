// settings_api.py's settings, and settings_store.py. The integrations and the export are task 8.

package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
)

// SettingsOut is what the family sets.
type SettingsOut struct {
	FollowupDays   int64  `json:"followup_days"`
	ReminderTime   string `json:"reminder_time"`
	InboundAddress string `json:"inbound_address"`
}

// SettingsPatch changes them: fields left out or sent as null stay unchanged.
type SettingsPatch struct {
	FollowupDays   *int64         `json:"followup_days,omitempty" required:"false" nullable:"true" minimum:"1" maximum:"365"`
	ReminderTime   *string        `json:"reminder_time,omitempty" required:"false" nullable:"true" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$"`
	InboundAddress inboundAddress `json:"inbound_address,omitempty" required:"false"`
}

type settingsOutput struct{ Body SettingsOut }

// getSettings is the single settings row, created with defaults on first use.
func getSettings(ctx context.Context, tx *q.Queries) (q.Setting, error) {
	if err := tx.EnsureSettings(ctx); err != nil {
		return q.Setting{}, err
	}
	return tx.GetSettings(ctx)
}

func settingsOut(row q.Setting) SettingsOut {
	return SettingsOut{FollowupDays: row.FollowupDays, ReminderTime: row.ReminderTime, InboundAddress: row.InboundAddress}
}

func (s *server) settingsRoutes() {
	const path = "/api/settings"

	huma.Register(s.api, s.route("read_settings", http.MethodGet, path, "settings"),
		func(ctx context.Context, _ *struct{}) (*settingsOutput, error) {
			out := &settingsOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := getSettings(ctx, tx)
				out.Body = settingsOut(row)
				return err
			})
			return out, err
		})

	admins := s.route("update_settings", http.MethodPatch, path, "settings", s.Auth.LoggedIn(s.api), s.Auth.Admin(s.api))
	huma.Register(s.api, admins,
		func(ctx context.Context, in *struct{ Body SettingsPatch }) (*settingsOutput, error) {
			body, out := in.Body, &settingsOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				row, err := getSettings(ctx, tx)
				if err != nil {
					return err
				}
				if body.FollowupDays != nil {
					row.FollowupDays = *body.FollowupDays
				}
				put(&row.ReminderTime, body.ReminderTime)
				put(&row.InboundAddress, body.InboundAddress.Value)
				out.Body = settingsOut(row)
				return tx.UpdateSettings(ctx, q.UpdateSettingsParams{
					FollowupDays: row.FollowupDays, ReminderTime: row.ReminderTime, InboundAddress: row.InboundAddress,
				})
			})
			return out, err
		})
}
