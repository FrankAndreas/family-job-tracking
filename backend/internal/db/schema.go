package db

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// added are the columns this backend has added to the Python backend's schema. They must allow NULL: a database of
// before gets them at the start, with NULL in every row.
var added = []struct{ table, column, kind string }{
	{"applications", "snoozed_until", "DATE"},
	{"users", "last_reminder_sent_at", "DATETIME"},
	{"users", "calendar_token", "VARCHAR(43)"},
}

// addColumns gives the database the added columns it lacks.
func addColumns(conn *sql.DB) error {
	have, err := columns(conn)
	if err != nil {
		return err
	}
	for _, a := range added {
		if slices.Contains(have[a.table], a.column) {
			continue
		}
		if _, err := conn.Exec("ALTER TABLE " + a.table + " ADD COLUMN " + a.column + " " + a.kind); err != nil {
			return err
		}
	}
	return nil
}

// columns are the names of the database's tables and of each table's columns. Their order, types and constraints are
// left out: databases made fresh and ones upgrade.py brought up to date differ there.
func columns(conn *sql.DB) (map[string][]string, error) {
	rows, err := conn.Query(`SELECT m.name, c.name FROM sqlite_master AS m, pragma_table_xinfo(m.name) AS c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY m.name, c.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string][]string{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return nil, err
		}
		found[table] = append(found[table], column)
	}
	return found, rows.Err()
}

// todays are the tables and columns of create.sql, read from a database made of it in memory.
func todays() (map[string][]string, error) {
	conn, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// Every new connection would be a new, empty database
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(createSchema); err != nil {
		return nil, err
	}
	return columns(conn)
}

// checkSchema refuses a database whose tables and columns are not today's, or where two users could have the same
// hub_id, naming all that is wrong. Added columns may be missing: addColumns makes them.
func checkSchema(conn *sql.DB) error {
	want, err := todays()
	if err != nil {
		return err
	}
	have, err := columns(conn)
	if err != nil {
		return err
	}
	var wrong []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if have[table] == nil {
			wrong = append(wrong, "table "+table+" is missing")
			continue
		}
		missing := slices.DeleteFunc(without(want[table], have[table]), func(column string) bool {
			return slices.ContainsFunc(added, func(a struct{ table, column, kind string }) bool {
				return a.table == table && a.column == column
			})
		})
		if len(missing) > 0 {
			wrong = append(wrong, fmt.Sprintf("table %s lacks %s", table, strings.Join(missing, ", ")))
		}
		if unknown := without(have[table], want[table]); len(unknown) > 0 {
			wrong = append(wrong, fmt.Sprintf("table %s has the unknown columns %s", table, strings.Join(unknown, ", ")))
		}
	}
	for _, table := range without(slices.Sorted(maps.Keys(have)), slices.Collect(maps.Keys(want))) {
		wrong = append(wrong, "table "+table+" is unknown")
	}
	if slices.Contains(have["users"], "hub_id") {
		// By the table's constraint (a fresh database) or by an index of its own (an upgraded one)
		var unique bool
		err := conn.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_index_list('users') AS l
			WHERE l."unique" AND NOT l.partial
				AND (SELECT group_concat(name) FROM pragma_index_info(l.name)) = 'hub_id')`).Scan(&unique)
		if err != nil {
			return err
		}
		if !unique {
			wrong = append(wrong, "users.hub_id is not unique")
		}
	}
	if len(wrong) > 0 {
		return errors.New("the database is not on today's schema (" + strings.Join(wrong, "; ") +
			"): an older one is first started once with the last Python backend")
	}
	return nil
}

// without are the names that are not among the others.
func without(names, others []string) (rest []string) {
	for _, name := range names {
		if !slices.Contains(others, name) {
			rest = append(rest, name)
		}
	}
	return rest
}
