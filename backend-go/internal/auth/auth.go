// Package auth is auth.py: who is logged in, by the family hub's login.
//
// At home the browser sends the hub's cookie hub_session (set for local.<domain>, so every family app gets it); tests
// and scripts may send the same token as Authorization: Bearer. From outside, through Cloudflare's tunnel, only
// Cloudflare Access's login counts. The hub says whose login it is and whether they may use this app; the app's people
// come from the hub too (package people). No token, cookie or address is ever logged.
//
// From the budget's backend-go, c6e67bc.
package auth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/people"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

const (
	CookieName = "hub_session"
	// CSRFHeader: with the cookie, a change must carry this header. Another site can make the browser send the cookie
	// (sibling apps share the site), but not a custom header without this app allowing it.
	CSRFHeader = "X-Requested-With"
	CSRFValue  = "jobs"
	// TunnelHeader: Cloudflare sets it on everything through its tunnel. A hub login arriving that way can only be a
	// stolen home cookie, and Cloudflare's own cookie comes with every request: there only CloudflareHeader counts.
	TunnelHeader = "Cf-Connecting-Ip"
	// CloudflareHeader is the login Cloudflare Access checked (the person's e-mail code).
	CloudflareHeader = "Cf-Access-Jwt-Assertion"
	// RenewHeader: the hub login is in its last week; the page sends the browser once through the hub, which renews it.
	RenewHeader = "X-Hub-Renew"
)

var safeMethods = map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true}

// wait is how long a request waits for another's refresh (hub.TIMEOUT_SECONDS).
const wait = hub.TimeoutSeconds * time.Second

type forcedKey struct {
	person int
	login  string // hub.Key of the login
}

// Auth resolves the requests' logins. It owns the app's Refresher and the memory of forced refreshes, so each test
// starts afresh.
type Auth struct {
	DB     *sql.DB
	Hub    *hub.Client
	People *people.Refresher
	Log    *slog.Logger // nil: slog.Default()

	mu sync.Mutex
	// The login theme a people refresh was last forced for, per person and login: one person's logins on several
	// devices can carry different looks and mustn't take turns forcing (family-sized, so never pruned)
	forcedFor map[forcedKey]string
}

// New is the login of the app's database, asked through client.
func New(conn *sql.DB, client *hub.Client) *Auth {
	return &Auth{DB: conn, Hub: client, People: &people.Refresher{DB: conn, Hub: client}}
}

func (a *Auth) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Forget drops the memory of forced refreshes (tests).
func (a *Auth) Forget() {
	a.mu.Lock()
	a.forcedFor = nil
	a.mu.Unlock()
}

// RequestToken is the hub token of the request (empty: none), and whether it came as the cookie.
func RequestToken(r *http.Request) (token string, fromCookie bool) {
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "bearer") && pytext.Strip(value) != "" {
		return pytext.Strip(value), false
	}
	// Starlette keeps the last of two cookies of a name
	for _, cookie := range r.Cookies() {
		if cookie.Name == CookieName {
			token = cookie.Value
		}
	}
	return token, token != ""
}

// session is a checked request: the person, and whether the hub login asks to be renewed.
type session struct {
	user  *User
	renew bool
}

// RequestLogin is the request's login (false: none), and whether a change needs the header. Where the request came from
// decides which login counts, never the token's text: from outside Cloudflare's, passed on to the hub with the
// visitor's address; at home the hub's token.
func RequestLogin(r *http.Request) (login hub.Login, found, needsHeader bool) {
	if values, outside := r.Header[TunnelHeader]; outside {
		var ip string
		if len(values) > 0 {
			ip = values[0]
		}
		assertion := r.Header.Get(CloudflareHeader)
		return hub.Login{Token: assertion, OutsideIP: &ip}, assertion != "", true
	}
	token, fromCookie := RequestToken(r)
	return hub.Login{Token: token}, token != "", fromCookie
}

func refusal(status int, code string) error { return apierr.New(status, code) }

func notLoggedIn() error {
	return &apierr.Error{Status: http.StatusUnauthorized, Detail: "not_logged_in",
		Headers: http.Header{"Www-Authenticate": {"Bearer"}}}
}

// resolve is auth._resolve. The refusals come in this order: 401 not_logged_in, 403 csrf, 503 hub_unavailable, 401
// (no hub login; from outside 403 no_access), 403 no_access. The hub is asked outside any transaction.
func (a *Auth) resolve(r *http.Request) (session, error) {
	ctx := r.Context()
	login, ok, needsHeader := RequestLogin(r)
	if !ok {
		return session{}, notLoggedIn()
	}
	if needsHeader && !safeMethods[r.Method] && r.Header.Get(CSRFHeader) != CSRFValue {
		return session{}, refusal(http.StatusForbidden, "csrf")
	}

	found, err := a.Hub.Session(login)
	var user *User
	if err == nil {
		if found.Person == nil {
			// Outside, Cloudflare let the address in, but the hub knows no one with it (not confirmed there)
			if login.OutsideIP != nil {
				return session{}, refusal(http.StatusForbidden, "no_access")
			}
			return session{}, notLoggedIn()
		}
		if !found.Access {
			return session{}, refusal(http.StatusForbidden, "no_access")
		}
		user, err = a.person(ctx, login, *found.Person)
	}
	if errors.Is(err, hub.ErrUnavailable) {
		a.log().Warn("The family hub can't be reached", "error", err)
		return session{}, refusal(http.StatusServiceUnavailable, "hub_unavailable")
	}
	if err != nil {
		return session{}, err
	}
	if user == nil {
		return session{}, refusal(http.StatusForbidden, "no_access")
	}
	return session{user: user, renew: found.Renew}, nil
}

// person is the row of the hub's person (nil: the hub doesn't list them for this app), after the refreshes their
// request calls for.
func (a *Auth) person(ctx context.Context, login hub.Login, person hub.Person) (*User, error) {
	key := forcedKey{person.ID, hub.Key(login)}
	if _, err := a.People.Refresh(ctx, login, false); err != nil {
		return nil, err
	}
	user, err := a.active(ctx, person.ID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		// Given access a moment ago: the people kept here are older than that
		if _, err := a.People.Refresh(ctx, login, true); err != nil {
			return nil, err
		}
		if user, err = a.active(ctx, person.ID); err != nil {
			return nil, err
		}
	}
	if user == nil {
		// Another request of theirs was refreshing at the same moment: wait for it, then look again
		a.People.WaitForRunning(ctx, wait)
		if user, err = a.active(ctx, person.ID); err != nil || user == nil {
			return nil, err
		}
	}
	switch {
	// The hub's role may be newer than the row's (refreshed once a minute)
	case user.IsAdmin != (person.Role == people.RoleParent):
		if _, err := a.People.Refresh(ctx, login, true); err != nil {
			return nil, err
		}
		return a.again(ctx, user.ID)
	case user.Theme != person.Theme && !a.forced(key, person.Theme):
		// The look picked in the hub a moment ago. The kept login can also be older than the people: during an outage
		// the person kept here still answers. Once per person and login theme: when the login is the older one, another
		// refresh can't settle it
		ran, err := a.People.Refresh(ctx, login, true)
		if errors.Is(err, hub.ErrUnavailable) {
			ran = true
		} else if err != nil {
			return nil, err
		}
		if ran {
			a.setForced(key, person.Theme)
		} else {
			// Skipped, another refresh is running and may have fetched before the change: wait, and force again at the
			// next request
			a.People.WaitForRunning(ctx, wait)
		}
		return a.again(ctx, user.ID)
	case user.Theme == person.Theme:
		// Settled: a look set back to an earlier one must be forced anew
		a.settled(key)
	}
	return user, nil
}

// again reads the row anew after a refresh.
func (a *Auth) again(ctx context.Context, id int64) (*User, error) {
	row, err := q.New(a.DB).UserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return FromRow(row), nil
}

func (a *Auth) active(ctx context.Context, hubID int) (*User, error) {
	row, err := q.New(a.DB).ActiveUserByHubID(ctx, sql.NullInt64{Int64: int64(hubID), Valid: true})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return FromRow(row), nil
}

func (a *Auth) forced(key forcedKey, theme string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	was, ok := a.forcedFor[key]
	return ok && was == theme
}

func (a *Auth) setForced(key forcedKey, theme string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.forcedFor == nil {
		a.forcedFor = map[forcedKey]string{}
	}
	a.forcedFor[key] = theme
}

func (a *Auth) settled(key forcedKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.forcedFor, key)
}

type sessionKey struct{}

// From is the person LoggedIn resolved for the request (nil: nobody is logged in).
func From(ctx context.Context) *User {
	s, _ := ctx.Value(sessionKey{}).(session)
	return s.user
}

// LoggedIn is the operation middleware of the routes behind the login (get_current_user). It runs before the
// parameters and the body are read, so the login's refusals come first.
func (a *Auth) LoggedIn(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		r, _ := humago.Unwrap(ctx)
		s, err := a.resolve(r.WithContext(ctx.Context()))
		if err != nil {
			apierr.Write(api, ctx, err)
			return
		}
		ctx = huma.WithContext(ctx, context.WithValue(ctx.Context(), sessionKey{}, s))
		if s.renew {
			ctx = &renewing{ctx}
		}
		next(ctx)
	}
}

// Admin is the operation middleware of the routes only admins use (require_admin). It follows LoggedIn.
func (a *Auth) Admin(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		user := From(ctx.Context())
		if user == nil {
			apierr.Write(api, ctx, errors.New("auth: Admin without LoggedIn"))
			return
		}
		if !user.IsAdmin {
			apierr.Write(api, ctx, refusal(http.StatusForbidden, "admins_only"))
			return
		}
		next(ctx)
	}
}

// renewing adds X-Hub-Renew to an answer that went well, as FastAPI does: an error answer doesn't ask for the renewal
// (the next request will).
type renewing struct{ inner }

// inner names the embedded context otherwise than Context, which huma.Context has as a method
type inner = huma.Context

func (c *renewing) SetStatus(code int) {
	if code < http.StatusBadRequest {
		c.inner.SetHeader(RenewHeader, "1")
	}
	c.inner.SetStatus(code)
}

// Unwrap lets humago.Unwrap reach the request.
func (c *renewing) Unwrap() huma.Context { return c.inner }
