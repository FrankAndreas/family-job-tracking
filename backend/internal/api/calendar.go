// The calendar feed: interviews and trial days, to subscribe to on the phone. Calendar apps can't log in, so each person
// gets a secret link, which they can replace or take away.

package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend/internal/calendar"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/inbound"
	"github.com/frankandreas/family-job-tracking/backend/internal/status"
)

const calendarPath, calendarSuffix = "/api/calendar/", ".ics"

// calendarTokenBytes are the random bytes of a link's secret.
const calendarTokenBytes = 32

// appointmentTitles are the events the calendar shows.
var appointmentTitles = map[string]string{"interview": "Vorstellungsgespräch", "trial": "Schnupperlehre/Probetag"}

// CalendarLinkOut is a person's link to the calendar.
type CalendarLinkOut struct {
	// The link without the app's address; null: none
	Path *string `json:"path" nullable:"true"`
	// Asked from outside, through Cloudflare: that address works everywhere, the one at home only there
	Outside bool `json:"outside"`
}

type calendarLinkOutput struct{ Body CalendarLinkOut }

func calendarLink(token sql.NullString, in *struct{ hubInput }) *calendarLinkOutput {
	out := &calendarLinkOutput{CalendarLinkOut{Outside: in.outside}}
	if token.Valid {
		path := calendarPath + token.String + calendarSuffix
		out.Body.Path = &path
	}
	return out
}

// appointments are what the calendar shows: the interviews and trial days of the applications that aren't archived.
// What would come after a rejection or a withdrawal doesn't take place.
func appointments(ctx context.Context, tx *q.Queries) (found []calendar.Appointment, err error) {
	applications, err := tx.AllApplications(ctx)
	if err != nil {
		return nil, err
	}
	events, err := tx.AllEvents(ctx)
	if err != nil {
		return nil, err
	}
	timeline := map[int64][]status.Event{}
	for _, e := range events {
		timeline[e.ApplicationID] = append(timeline[e.ApplicationID], status.Event{Type: e.Type, OccurredAt: e.OccurredAt.Time})
	}
	shown := map[int64]q.Application{}
	for _, a := range applications {
		if !a.Archived {
			shown[a.ID] = a
		}
	}
	for _, e := range events {
		application, ok := shown[e.ApplicationID]
		title := appointmentTitles[e.Type]
		if !ok || title == "" {
			continue
		}
		end, ended := status.Closing(timeline[e.ApplicationID])
		if ended && end.Type != "offer" && e.OccurredAt.After(end.OccurredAt) {
			continue
		}
		found = append(found, calendar.Appointment{
			ID: e.ID, Start: e.OccurredAt.Time, Title: title + ": " + application.Company, Place: application.Location,
		})
	}
	return found, nil
}

// calendarFeed answers the link. Every wrong one is simply not found.
func (s *server) calendarFeed(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutSuffix(r.PathValue("file"), calendarSuffix)
	if !ok || len(token) != base64.RawURLEncoding.EncodedLen(calendarTokenBytes) {
		plainAnswer(w, http.StatusNotFound)
		return
	}
	var found []calendar.Appointment
	err := s.inTx(r.Context(), func(ctx context.Context, tx *q.Queries) (err error) {
		if _, err = tx.ActiveUserByCalendarToken(ctx, sql.NullString{String: token, Valid: true}); err != nil {
			return err
		}
		found, err = appointments(ctx, tx)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		plainAnswer(w, http.StatusNotFound)
	case err != nil:
		slog.Error("The calendar can't be made", "error", inbound.Private(err))
		plainAnswer(w, http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-store")
		_, _ = w.Write([]byte(calendar.Feed(found, s.now())))
	}
}

// plainAnswer is an error as the other routes answer it.
func plainAnswer(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(`{"detail":"` + http.StatusText(code) + `"}`))
}

func (s *server) calendarRoutes(mux *http.ServeMux) {
	const mine = "/api/me/calendar"

	huma.Register(s.api, s.route("calendar_link", http.MethodGet, mine, "calendar"),
		func(ctx context.Context, in *struct{ hubInput }) (*calendarLinkOutput, error) {
			row, err := q.New(s.DB).UserByID(ctx, auth.From(ctx).ID)
			return calendarLink(row.CalendarToken, in), err
		})

	set := func(ctx context.Context, in *struct{ hubInput }, token sql.NullString) (*calendarLinkOutput, error) {
		err := s.changeUser(ctx, auth.From(ctx).ID, func(ctx context.Context, tx *q.Queries, row q.User) error {
			return tx.SetCalendarToken(ctx, q.SetCalendarTokenParams{CalendarToken: token, ID: row.ID})
		})
		return calendarLink(token, in), err
	}

	// A new link; the one before no longer works
	create := s.route("create_calendar_link", http.MethodPost, mine, "calendar")
	create.DefaultStatus = http.StatusOK
	huma.Register(s.api, create, func(ctx context.Context, in *struct{ hubInput }) (*calendarLinkOutput, error) {
		secret := make([]byte, calendarTokenBytes)
		_, _ = rand.Read(secret) // never fails (crypto/rand)
		return set(ctx, in, sql.NullString{String: base64.RawURLEncoding.EncodeToString(secret), Valid: true})
	})

	remove := s.route("delete_calendar_link", http.MethodDelete, mine, "calendar")
	remove.DefaultStatus = http.StatusOK
	huma.Register(s.api, remove, func(ctx context.Context, in *struct{ hubInput }) (*calendarLinkOutput, error) {
		return set(ctx, in, sql.NullString{})
	})

	s.handle(mux, "GET "+calendarPath+"{file}", s.calendarFeed)
}
