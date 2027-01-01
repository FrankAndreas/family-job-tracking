// All tables as CSV, column by column as models.py has them (the database's own order differs after upgrade.py).

package export

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
)

// Kind is how a column's stored value is written.
type Kind int

const (
	// Plain is written as stored: texts, numbers and dates.
	Plain Kind = iota
	// Boolean is True or False.
	Boolean
	// DateTime is written as the API writes it.
	DateTime
)

// Column is an exported column.
type Column struct {
	Name string
	Kind Kind
}

// Table is an exported table.
type Table struct {
	Name    string
	Columns []Column
}

func columns(list string) []Column {
	var out []Column
	for _, name := range strings.Fields(list) {
		column := Column{Name: name}
		if bare, ok := strings.CutSuffix(name, "?"); ok {
			column = Column{bare, Boolean}
		} else if bare, ok := strings.CutSuffix(name, "@"); ok {
			column = Column{bare, DateTime}
		}
		out = append(out, column)
	}
	return out
}

// LeftOut stay out of the export: the login secrets of the days before the family hub, the secret of somebody's calendar
// link, and when they got their last reminder, which only the app itself needs.
var LeftOut = map[string]bool{"pin_hash": true, "failed_logins": true, "locked_until": true, "calendar_token": true,
	"last_reminder_sent_at": true}

// Tables are export.TABLES with their columns; "?" marks a truth value, "@" a time. Settings aren't among them.
var Tables = []Table{
	{"users", columns("id name is_admin? email wants_reminders? hub_id is_active? email_from_hub? theme created_at@")},
	{"applications", columns("id company position location contact_name contact_email contact_phone posting_url " +
		"channel notes mail_tag archived? created_at@ created_by snoozed_until")},
	{"events", columns("id application_id occurred_at@ type note created_by email_id created_at@")},
	{"emails", columns("id message_id from_addr to_addrs subject body_text received_at@ raw_path application_id " +
		"parse_error dismissed? created_at@")},
	{"attachments", columns("id event_id email_id filename path content_type size created_at@")},
	{"suggestions", columns("id url url_key company position location deadline note status decline_reason " +
		"application_id source created_by created_at@ decided_by decided_at@")},
	{"documents", columns("id category title issued_on note outdated? in_dossier? position filename path " +
		"content_type size created_by created_at@")},
}

func cell(value sql.NullString, kind Kind) (string, error) {
	switch {
	case !value.Valid:
		return "", nil
	case kind == Boolean:
		return Bool(value.String != "0"), nil
	case kind == DateTime:
		var at stored.Time
		if err := at.Scan(value.String); err != nil {
			return "", err
		}
		return localtime.ISO(at.Time), nil
	}
	return value.String, nil
}

// rawTable reads a table's rows as the texts of its CSV file.
func rawTable(ctx context.Context, tx *sql.Tx, table Table) (string, error) {
	var names, selected []string
	for _, column := range table.Columns {
		names = append(names, column.Name)
		// As text: the driver would turn what it can't read as a time into no time at all
		selected = append(selected, "CAST("+column.Name+" AS TEXT)")
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(selected, ", ")+" FROM "+table.Name+" ORDER BY id")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	values := make([]sql.NullString, len(table.Columns))
	targets := make([]any, len(values))
	for i := range values {
		targets[i] = &values[i]
	}
	var out [][]string
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return "", err
		}
		row := make([]string, len(values))
		for i, value := range values {
			if row[i], err = cell(value, table.Columns[i].Kind); err != nil {
				return "", fmt.Errorf("export: %s.%s: %w", table.Name, names[i], err)
			}
		}
		out = append(out, row)
	}
	return CSV(names, out), rows.Err()
}
