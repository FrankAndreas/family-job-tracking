// users_api.py: who is logged in, and the app's people. They come from the family hub: login, name and admin (a parent
// there) are managed there; the app keeps each person's e-mail and reminders, and deletes the data of people the hub
// removed.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/auth"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
)

// UserOut is a person as answered (schemas.UserOut).
type UserOut struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	IsAdmin        bool    `json:"is_admin"`
	Email          *string `json:"email" nullable:"true"`
	WantsReminders bool    `json:"wants_reminders"`
	// The address comes from the family hub: changed there
	EmailFromHub bool `json:"email_from_hub"`
	// The person's look from the family hub; the page shows the default for one it doesn't know
	Theme string `json:"theme"`
}

// MePatch is what people change of their own (schemas.MePatch).
type MePatch struct {
	Email          emailChange `json:"email,omitempty" required:"false"`
	WantsReminders flagChange  `json:"wants_reminders,omitempty" required:"false"`
}

// UserPatch is what an admin changes of a person (schemas.UserPatch).
type UserPatch struct {
	Name           nameChange  `json:"name,omitempty" required:"false"`
	IsAdmin        flagChange  `json:"is_admin,omitempty" required:"false"`
	Email          emailChange `json:"email,omitempty" required:"false"`
	WantsReminders flagChange  `json:"wants_reminders,omitempty" required:"false"`
}

type hubLinkOutput struct {
	Body struct {
		LoginURL  string `json:"login_url"`
		LogoutURL string `json:"logout_url"`
	}
}

type userOutput struct{ Body UserOut }
type usersOutput struct{ Body []UserOut }

// UserPath is the person of the path. Exported: Huma skips the parameters of an embedded type that is not.
type UserPath struct {
	UserID int64 `path:"user_id"`
}

func userOut(u *auth.User) UserOut {
	theme := u.Theme
	if theme == "" {
		theme = "aurora"
	}
	return UserOut{ID: u.ID, Name: u.Name, IsAdmin: u.IsAdmin, Email: u.Email, WantsReminders: u.WantsReminders,
		EmailFromHub: u.EmailFromHub, Theme: theme}
}

// hubInput notes whether the request came through Cloudflare's tunnel: the header counts also when it is empty, which
// Huma's header parameters can't tell from none.
type hubInput struct{ outside bool }

// Resolve implements huma.Resolver.
func (i *hubInput) Resolve(ctx huma.Context) []error {
	r, _ := humago.Unwrap(ctx)
	_, i.outside = r.Header[auth.TunnelHeader]
	return nil
}

// loginInput is the request's login, for a route that asks the hub itself.
type loginInput struct {
	login hub.Login
	found bool
}

// Resolve implements huma.Resolver.
func (i *loginInput) Resolve(ctx huma.Context) []error {
	r, _ := humago.Unwrap(ctx)
	i.login, i.found, _ = auth.RequestLogin(r)
	return nil
}

// askTheHub: the people lists show the hub's current state, not the one of up to a minute ago.
func (s *server) askTheHub(ctx context.Context, in *loginInput) error {
	if !in.found {
		return nil
	}
	_, err := s.Auth.People.Refresh(ctx, in.login, true)
	if errors.Is(err, hub.ErrUnavailable) {
		return apierr.New(http.StatusServiceUnavailable, "hub_unavailable")
	}
	return err
}

// storedUser is the row of this id, or users_api._get_user's 404.
func storedUser(ctx context.Context, tx *q.Queries, id int64) (q.User, error) {
	row, err := tx.UserByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return q.User{}, apierr.New(http.StatusNotFound, "Benutzer nicht gefunden")
	}
	return row, err
}

// keepHubEmail: an address from the family hub is changed there: here it would be overwritten at the next sync.
func keepHubEmail(user q.User, email emailChange) error {
	was := auth.FromRow(user)
	same := email.Value == nil && was.Email == nil || email.Value != nil && was.Email != nil && *email.Value == *was.Email
	if was.EmailFromHub && email.Set && !same {
		return apierr.New(http.StatusBadRequest, "from_hub")
	}
	return nil
}

// saveContact writes what the change sets of the person's address and reminders, and gives the person as they are then.
// A null for the reminders is no change here: PATCH /me deals with it before.
func saveContact(ctx context.Context, tx *q.Queries, row q.User, email emailChange, reminders flagChange) (UserOut, error) {
	if email.Set {
		row.Email = sql.NullString{}
		if email.Value != nil {
			row.Email = sql.NullString{String: *email.Value, Valid: true}
		}
	}
	if reminders.Value != nil {
		row.WantsReminders = *reminders.Value
	}
	err := tx.UpdateUserContact(ctx, q.UpdateUserContactParams{
		Email: row.Email, WantsReminders: row.WantsReminders, ID: row.ID,
	})
	return userOut(auth.FromRow(row)), err
}

// changeUser runs one change of a person in a transaction, which finishes when the client hangs up.
func (s *server) changeUser(ctx context.Context, id int64, change func(context.Context, *q.Queries, q.User) error) error {
	ctx = context.WithoutCancel(ctx)
	return db.InTx(ctx, s.DB, func(tx *q.Queries) error {
		row, err := storedUser(ctx, tx, id)
		if err != nil {
			return err
		}
		return change(ctx, tx, row)
	})
}

func (s *server) userRoutes() {
	loggedIn := huma.Middlewares{s.Auth.LoggedIn(s.api)}
	admins := huma.Middlewares{s.Auth.LoggedIn(s.api), s.Auth.Admin(s.api)}
	route := func(id, method, path string, guard huma.Middlewares) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Middlewares: guard, Tags: []string{"users"}}
	}

	// Where browsers log in (the family hub's address at home) and out: at home the hub's logout page, which ends the
	// login for every app; from outside Cloudflare Access's logout
	huma.Register(s.api, route("hub_link", http.MethodGet, "/api/hub", nil),
		func(_ context.Context, in *struct{ hubInput }) (*hubLinkOutput, error) {
			out := &hubLinkOutput{}
			out.Body.LoginURL = s.Hub.PublicURL()
			out.Body.LogoutURL = s.Hub.PublicURL() + "/logout"
			if in.outside {
				out.Body.LogoutURL = "/cdn-cgi/access/logout"
			}
			return out, nil
		})

	huma.Register(s.api, route("me", http.MethodGet, "/api/me", loggedIn),
		func(ctx context.Context, _ *struct{}) (*userOutput, error) {
			return &userOutput{userOut(auth.From(ctx))}, nil
		})

	huma.Register(s.api, route("update_me", http.MethodPatch, "/api/me", loggedIn),
		func(ctx context.Context, in *struct{ Body MePatch }) (*userOutput, error) {
			out := &userOutput{}
			err := s.changeUser(ctx, auth.From(ctx).ID, func(ctx context.Context, tx *q.Queries, row q.User) (err error) {
				if err := keepHubEmail(row, in.Body.Email); err != nil {
					return err
				}
				// As in Python, where the NOT NULL column refuses it: a 500, and nothing of the change is stored
				if in.Body.WantsReminders.Set && in.Body.WantsReminders.Value == nil {
					return apierr.New(http.StatusUnprocessableEntity, "wants_reminders darf nicht leer sein")
				}
				out.Body, err = saveContact(ctx, tx, row, in.Body.Email, in.Body.WantsReminders)
				return err
			})
			return out, err
		})

	// The people the hub lists for the app, and those it no longer lists: hidden until an admin deletes them
	list := func(id, path string, rows func(*q.Queries, context.Context) ([]q.User, error)) {
		huma.Register(s.api, route(id, http.MethodGet, path, admins),
			func(ctx context.Context, in *struct{ loginInput }) (*usersOutput, error) {
				if err := s.askTheHub(ctx, &in.loginInput); err != nil {
					return nil, err
				}
				found, err := rows(q.New(s.DB), ctx)
				if err != nil {
					return nil, err
				}
				out := &usersOutput{}
				for _, row := range found {
					out.Body = append(out.Body, userOut(auth.FromRow(row)))
				}
				return out, nil
			})
	}
	list("list_users", "/api/users", (*q.Queries).ActiveUsers)
	list("removed_users", "/api/users/removed", (*q.Queries).RemovedUsers)

	// An admin sets a person's e-mail and reminders; the name and admin come from the family hub
	huma.Register(s.api, route("update_user", http.MethodPatch, "/api/users/{user_id}", admins),
		func(ctx context.Context, in *struct {
			UserPath
			Body UserPatch
		}) (*userOutput, error) {
			out := &userOutput{}
			err := s.changeUser(ctx, in.UserID, func(ctx context.Context, tx *q.Queries, row q.User) (err error) {
				name, isAdmin := in.Body.Name, in.Body.IsAdmin
				// A null is another value than the row's, too
				if name.Set && (name.Value == nil || *name.Value != row.Name) ||
					isAdmin.Set && (isAdmin.Value == nil || *isAdmin.Value != row.IsAdmin) {
					return apierr.New(http.StatusBadRequest, "from_hub")
				}
				if err := keepHubEmail(row, in.Body.Email); err != nil {
					return err
				}
				out.Body, err = saveContact(ctx, tx, row, in.Body.Email, in.Body.WantsReminders)
				return err
			})
			return out, err
		})

	huma.Register(s.api, route("delete_user", http.MethodDelete, "/api/users/{user_id}", admins),
		func(ctx context.Context, in *UserPath) (*struct{}, error) {
			err := s.changeUser(ctx, in.UserID, func(ctx context.Context, tx *q.Queries, row q.User) error {
				// Only people the hub no longer lists: an active family member's data is never deleted by mistake
				if row.IsActive {
					return apierr.New(http.StatusConflict, "still_in_hub")
				}
				// Their applications and events stay; "created_by" becomes empty (ON DELETE SET NULL)
				return tx.DeleteUser(ctx, row.ID)
			})
			return nil, err
		})
}
