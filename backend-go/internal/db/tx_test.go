// From the budget's backend-go, c6e67bc.
package db_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
)

// These tests write the settings row, so it is gone at their start.

func unset(t *testing.T) *sql.DB {
	t.Helper()
	conn := ready(t)
	exec(t, conn, "DELETE FROM settings")
	return conn
}

func recorded(t *testing.T, conn *sql.DB) bool {
	t.Helper()
	return count(t, conn, "settings") > 0
}

func TestInTxCommitsOnSuccess(t *testing.T) {
	conn := unset(t)
	err := db.InTx(t.Context(), conn, func(tx *q.Queries) error { return tx.EnsureSettings(t.Context()) })
	if err != nil || !recorded(t, conn) {
		t.Fatalf("InTx = %v, stored: %v; want nil, true", err, recorded(t, conn))
	}
}

func TestInTxRollsBackOnAnError(t *testing.T) {
	conn := unset(t)
	boom := errors.New("boom")
	err := db.InTx(t.Context(), conn, func(tx *q.Queries) error {
		if err := tx.EnsureSettings(t.Context()); err != nil {
			t.Error(err)
		}
		return boom
	})
	if err != boom || recorded(t, conn) {
		t.Fatalf("InTx = %v, stored: %v; want boom, false", err, recorded(t, conn))
	}
}

func TestInTxRollsBackOnAPanicAndLetsItGoOn(t *testing.T) {
	conn := unset(t)
	func() {
		defer func() {
			if r := recover(); r != "oops" {
				t.Errorf("recovered %v; want the panic to go on", r)
			}
		}()
		_ = db.InTx(t.Context(), conn, func(tx *q.Queries) error {
			if err := tx.EnsureSettings(t.Context()); err != nil {
				t.Error(err)
			}
			panic("oops")
		})
	}()
	// This also needs the one connection, which a transaction left open would hold
	if recorded(t, conn) {
		t.Error("what the panicking transaction wrote was stored")
	}
}

// A client may leave between the last query and the commit: that is its going away, not a fault of the database.
func TestInTxSaysTheContextEndedWhenItEndsAtTheCommit(t *testing.T) {
	conn := unset(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := db.InTx(ctx, conn, func(tx *q.Queries) error {
		if err := tx.EnsureSettings(t.Context()); err != nil {
			t.Error(err)
		}
		cancel()
		// database/sql rolls back in a goroutine of its own: the commit comes after it
		for {
			if _, err := tx.GetSettings(t.Context()); errors.Is(err, sql.ErrTxDone) {
				return nil
			}
			time.Sleep(time.Millisecond)
		}
	})
	if !errors.Is(err, context.Canceled) || recorded(t, conn) {
		t.Errorf("InTx = %v, stored: %v; want context canceled, false", err, recorded(t, conn))
	}
}

// A command (`backup`, `restore`) writes beside the running server: a transaction that reads first and then writes
// waits its turn, too.
func TestInTxWaitsForAnotherProcess(t *testing.T) {
	url := "sqlite:///" + filepath.Join(t.TempDir(), "jobs.db")
	var conns [2]*sql.DB
	for i := range conns {
		conn, err := db.Open(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conns[i] = conn
	}
	if err := db.Setup(conns[0]); err != nil {
		t.Fatal(err)
	}
	exec(t, conns[0], "DELETE FROM settings")
	writing, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- db.InTx(t.Context(), conns[0], func(tx *q.Queries) error {
			err := tx.EnsureSettings(t.Context())
			close(writing)
			time.Sleep(200 * time.Millisecond)
			return err
		})
	}()
	<-writing
	err := db.InTx(t.Context(), conns[1], func(tx *q.Queries) error {
		if _, err := tx.GetSettings(t.Context()); err != nil {
			return err
		}
		return tx.EnsureSettings(t.Context())
	})
	if other := <-done; err != nil || other != nil || !recorded(t, conns[0]) {
		t.Errorf("%v and %v, want both done", err, other)
	}
}
