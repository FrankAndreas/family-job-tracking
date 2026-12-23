// Package people is hub_people.py: the app's people come from the family hub.
//
// Everyone the hub lets use the app gets a row here, linked by hub_id; the name follows the hub, and a hub parent is
// admin here. A row the hub no longer lists is hidden (is_active 0) with its e-mail and reminders, until the person
// comes back or an admin deletes it here. Linking rows from before the hub by name is not ported: an older database is
// first started once with the Python backend.
//
// The refresh state is a Refresher's, not the package's: each test gets its own.
//
// From the budget's backend-go, c6e67bc.
package people

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

const (
	RefreshSeconds = 60
	// BackoffSeconds: after the hub failed to answer, the next try waits this long (requests go on with the people
	// kept here).
	BackoffSeconds = 10
)

// RoleParent is the hub's role of who is admin here.
const RoleParent = "PARENT"

// Refresher takes the people from the hub: at most every RefreshSeconds unless forced, one refresh at a time.
type Refresher struct {
	DB  *sql.DB
	Hub *hub.Client

	// mu guards the fields below
	mu      sync.Mutex
	last    time.Time     // when the last refresh finished (monotonic); zero: not yet
	running chan struct{} // closed when the running refresh has ended; nil: none runs
}

// Forget makes the next chance refresh (tests).
func (r *Refresher) Forget() {
	r.mu.Lock()
	r.last = time.Time{}
	r.mu.Unlock()
}

// Refresh takes the app's people from the hub. Asked with the login of the person using the app; when the hub answers
// no one (that person has no access), nothing changes. Other requests meanwhile go on with the people kept here instead
// of waiting for a slow hub. ran says whether it went to the hub (false: skipped). Never call it inside a transaction.
func (r *Refresher) Refresh(ctx context.Context, login hub.Login, force bool) (ran bool, err error) {
	r.mu.Lock()
	if r.running != nil || !force && !r.last.IsZero() && time.Since(r.last) < RefreshSeconds*time.Second {
		r.mu.Unlock()
		return false, nil
	}
	done := make(chan struct{})
	r.running = done
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running = nil
		r.mu.Unlock()
		close(done)
	}()

	people, err := r.Hub.FetchPeople(login)
	if err != nil {
		if errors.Is(err, hub.ErrUnavailable) {
			r.finished(time.Now().Add(-(RefreshSeconds - BackoffSeconds) * time.Second))
		}
		return true, err
	}
	if len(people) == 0 {
		return true, nil
	}
	// The request that started it may hang up meanwhile: the write still ends
	ctx = context.WithoutCancel(ctx)
	err = r.apply(ctx, people)
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
		// Another process got there first: start from what it wrote
		err = r.apply(ctx, people)
	}
	if err != nil {
		return true, fmt.Errorf("people: %w", err)
	}
	r.finished(time.Now())
	return true, nil
}

func (r *Refresher) finished(at time.Time) {
	r.mu.Lock()
	r.last = at
	r.mu.Unlock()
}

// WaitForRunning waits until a refresh another request is running has finished, at most max. Only for a person the app
// doesn't know yet: their first requests often come together, and the one that didn't refresh would answer "no access" a
// moment before the other one adds them. Everyone else goes on without waiting.
func (r *Refresher) WaitForRunning(ctx context.Context, max time.Duration) {
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if running == nil {
		return
	}
	timer := time.NewTimer(max)
	defer timer.Stop()
	select {
	case <-running:
	case <-ctx.Done():
	case <-timer.C:
	}
}

// apply writes the hub's people into users, in one transaction.
func (r *Refresher) apply(ctx context.Context, people []hub.Person) error {
	return db.InTx(ctx, r.DB, func(tx *q.Queries) error {
		rows, err := tx.AllUsers(ctx)
		if err != nil {
			return err
		}
		byHub := map[int64]q.User{}
		for _, row := range rows {
			if row.HubID.Valid {
				byHub[row.HubID.Int64] = row
			}
		}
		matched := map[int]q.User{}   // by the hub person's id
		hubName := map[int64]string{} // the listed rows' ids: their names in the hub
		for _, person := range people {
			if row, ok := byHub[int64(person.ID)]; ok {
				matched[person.ID] = row
				hubName[row.ID] = person.Name
			}
		}

		// Names are unique here too: before renaming, every row in the way steps aside (names may be swapped in the
		// hub, or a hidden person's name taken by someone new, who then keeps it)
		key := func(name string) string { return pytext.Casefold(pytext.Strip(name)) }
		wanted := map[string]bool{}
		for _, name := range hubName {
			wanted[key(name)] = true
		}
		for _, person := range people {
			if _, ok := matched[person.ID]; !ok {
				wanted[key(person.Name)] = true
			}
		}
		for _, row := range rows {
			name, listed := hubName[row.ID]
			var aside string
			switch {
			case listed && row.Name != name:
				aside = fmt.Sprintf("~%d", row.ID)
			case !listed && wanted[key(row.Name)]:
				aside = fmt.Sprintf("%s (%d)", row.Name, row.ID)
			default:
				continue
			}
			if err := tx.SetUserName(ctx, q.SetUserNameParams{Name: aside, ID: row.ID}); err != nil {
				return err
			}
		}

		// Changed rows before new ones, as SQLAlchemy writes them
		for _, person := range people {
			row, ok := matched[person.ID]
			if !ok {
				continue
			}
			// With the hub sharing addresses, the hub's confirmed one is the address here (one place to keep them);
			// without, the app keeps its own
			email := row.Email
			if person.EmailShared {
				email = address(person.Email)
			}
			err := tx.UpdateUserFromHub(ctx, q.UpdateUserFromHubParams{
				HubID: id(person.ID), Name: person.Name, IsAdmin: person.Role == RoleParent, Email: email,
				EmailFromHub: person.EmailShared, Theme: text(person.Theme), ID: row.ID,
			})
			if err != nil {
				return err
			}
		}
		for _, row := range rows {
			if _, listed := hubName[row.ID]; !listed {
				if err := tx.HideUser(ctx, row.ID); err != nil {
					return err
				}
			}
		}
		for _, person := range people {
			if _, ok := matched[person.ID]; ok {
				continue
			}
			err := tx.InsertUser(ctx, q.InsertUserParams{
				Name: person.Name, IsAdmin: person.Role == RoleParent, Email: address(person.Email), HubID: id(person.ID),
				EmailFromHub: person.EmailShared, Theme: text(person.Theme), CreatedAt: stored.Time{Time: time.Now()},
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func id(n int) sql.NullInt64       { return sql.NullInt64{Int64: int64(n), Valid: true} }
func text(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// address is the hub's address, none for "" (the hub client has "" for null, and for a hub that doesn't share them).
func address(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
