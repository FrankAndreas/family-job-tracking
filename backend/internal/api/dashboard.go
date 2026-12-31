// applications_api.py's dashboard.

package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/status"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

// StatusCounts is how many applications have each status.
type StatusCounts struct {
	Draft           int `json:"draft"`
	Open            int `json:"open"`
	InContact       int `json:"in_contact"`
	ClosedOffer     int `json:"closed_offer"`
	ClosedRejection int `json:"closed_rejection"`
	ClosedWithdrawn int `json:"closed_withdrawn"`
}

func (c *StatusCounts) add(name string) {
	for i, count := range []*int{&c.Draft, &c.Open, &c.InContact, &c.ClosedOffer, &c.ClosedRejection, &c.ClosedWithdrawn} {
		if name == status.Statuses[i] {
			*count++
		}
	}
}

type dashboardOutput struct {
	Body struct {
		Counts          StatusCounts `json:"counts"`
		Due             []SummaryOut `json:"due"`
		InboxCount      int64        `json:"inbox_count"`
		SuggestionCount int64        `json:"suggestion_count"`
		// Of the open suggestions, those whose deadline is near
		DeadlineSoonCount int64 `json:"deadline_soon_count"`
	}
}

func days(item SummaryOut) int {
	if item.DaysSinceLast == nil {
		return 0
	}
	return *item.DaysSinceLast
}

func (s *server) dashboardRoutes() {
	huma.Register(s.api, s.route("dashboard", http.MethodGet, "/api/dashboard", "applications"),
		func(ctx context.Context, _ *struct{}) (*dashboardOutput, error) {
			out := &dashboardOutput{}
			err := s.inTx(ctx, func(ctx context.Context, tx *q.Queries) error {
				settings, err := getSettings(ctx, tx)
				if err != nil {
					return err
				}
				items, err := summaries(ctx, tx, settings.FollowupDays, s.now(), s.Settings.Zone)
				if err != nil {
					return err
				}
				for _, item := range items {
					if item.Archived {
						continue
					}
					out.Body.Counts.add(item.Status)
					if item.Due {
						out.Body.Due = append(out.Body.Due, item)
					}
				}
				slices.SortStableFunc(out.Body.Due, func(a, b SummaryOut) int { return cmp.Compare(days(b), days(a)) })
				if out.Body.InboxCount, err = tx.CountInboxEmails(ctx); err != nil {
					return err
				}
				open, err := tx.OpenSuggestions(ctx)
				if err != nil {
					return err
				}
				out.Body.SuggestionCount = int64(len(open))
				today := localtime.Day(s.now(), s.Settings.Zone).Time
				for _, suggestion := range open {
					if suggestion.Deadline.Valid && suggestions.DeadlineSoon(suggestion.Deadline.V.Time, today) {
						out.Body.DeadlineSoonCount++
					}
				}
				return nil
			})
			return out, err
		})
}
