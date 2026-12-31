// Package db opens the SQLite database and checks that it has today's schema: the Python backend's, and the columns
// added since. An empty database gets the schema, one that only lacks added columns gets these, one whose tables and
// columns are today's is used as it is, anything else is refused. There is no schema version in this database.
//
// From the budget's backend-go, c6e67bc.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"

	_ "github.com/mattn/go-sqlite3"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
)

// create.sql is the schema an empty database gets.
//
//go:embed create.sql
var createSchema string

// Open opens the database of a URL (sqlite:///relative.db, sqlite:////absolute.db). Its folder must exist, as in
// Python: a mistyped path must not start an empty app. Every connection enforces foreign keys; there is exactly one
// connection, which serialises all access (SQLite allows one writer anyway, and the default rollback journal blocks
// readers during a write: one handle avoids "database is locked" without retries). No WAL. A transaction takes the
// write lock at its start, waiting for another process (a command beside the server): taking it only after a read would
// fail at once.
func Open(url string) (*sql.DB, error) {
	const prefix = "sqlite:///"
	path, ok := strings.CutPrefix(url, prefix)
	if !ok || path == "" {
		return nil, fmt.Errorf("db: %w", errNotSQLite(url))
	}
	dsn := "file::memory:"
	if path != ":memory:" {
		// A path with "?" or "#" is not supported (the driver would read it as DSN options)
		dsn = "file:" + path
	}
	conn, err := sql.Open("sqlite3", dsn+"?_foreign_keys=on&_busy_timeout=5000&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	return conn, nil
}

var schemeOf = regexp.MustCompile(`^([a-z][a-z0-9+.-]*)://`)

// errNotSQLite says what is wrong with DATABASE_URL, with no more of it than its scheme: a URL of another kind of
// database may have a password.
func errNotSQLite(url string) error {
	if strings.HasPrefix(url, "sqlite://") {
		return errors.New("DATABASE_URL names no file after sqlite:///; it must be like sqlite:////app/data/jobs.db")
	}
	if scheme := schemeOf.FindStringSubmatch(url); scheme != nil {
		return fmt.Errorf("DATABASE_URL must be the sqlite:/// URL of a file, not this %s:// one", scheme[1])
	}
	return errors.New("DATABASE_URL must be the sqlite:/// URL of a file")
}

// Setup creates the schema in an empty database and refuses every other one that is not on today's, or whose people were
// never linked to the hub, with an error naming what is wrong; nothing is written to a refused database. A database of
// before a column was added gets the column. Then, as main.py, it makes the settings row if there is none.
func Setup(conn *sql.DB) error {
	var tables int
	if err := conn.QueryRow(`SELECT count(*) FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`).Scan(&tables); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	if tables == 0 {
		if err := create(conn); err != nil {
			return err
		}
	} else if err := checkSchema(conn); err != nil {
		return fmt.Errorf("db: %w", err)
	} else if err := checkLinked(conn); err != nil {
		return fmt.Errorf("db: %w", err)
	} else if err := addColumns(conn); err != nil {
		return fmt.Errorf("db: adding a column: %w", err)
	}
	if err := q.New(conn).EnsureSettings(context.Background()); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	return nil
}

// checkLinked refuses a database that has people but none with a hub_id. The Python backend links the people of before
// the hub by name at the first login; this one doesn't, and its first login would hide them all, with their addresses
// and reminders. A database without people is a fresh one.
func checkLinked(conn *sql.DB) error {
	var unlinked bool
	if err := conn.QueryRow(`SELECT EXISTS (SELECT 1 FROM users)
		AND NOT EXISTS (SELECT 1 FROM users WHERE hub_id IS NOT NULL)`).Scan(&unlinked); err != nil {
		return err
	}
	if unlinked {
		return errors.New("none of the database's people is linked to the family hub: " +
			"first start the last Python image with it and log in there once")
	}
	return nil
}

func create(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(createSchema); err != nil {
		return fmt.Errorf("db: creating the schema: %w", err)
	}
	return tx.Commit()
}

// InTx runs fn in a transaction: committed when fn returns nil, rolled back when it returns an error or panics (the
// panic goes on). There is one database connection: inside fn use the tx, never the *sql.DB, which would wait for
// the connection the transaction holds. A write must run with a detached context (context.WithoutCancel of the
// request's), so it finishes when the client hangs up instead of being rolled back half way. When ctx ends before
// the commit, the error is ctx's.
func InTx(ctx context.Context, conn *sql.DB, fn func(tx *q.Queries) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback()
		}
	}()
	if err := fn(q.New(tx)); err != nil {
		return err
	}
	done = true
	err = tx.Commit()
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		// database/sql has rolled back already because ctx ended, and says only that the transaction is over
		return ctx.Err()
	}
	return err
}
