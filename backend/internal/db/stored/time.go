// Package stored has the types of the database's columns. It is apart from db, which offers them too: the generated
// queries (db/q) use them, and db uses the queries.
//
// From the budget's backend-go, c6e67bc.
package stored

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// storedLayout is how a datetime is stored (SQLAlchemy's layout, which all rows have): naive UTC, the fraction
// always present ("2026-12-14 10:16:47.000000" even at zero microseconds).
const storedLayout = "2006-01-02 15:04:05.000000"

// Time is a datetime column: scanned from the stored text (with or without the fraction), written in the stored
// format, always as UTC.
type Time struct{ time.Time }

// NullTime is a nullable datetime column.
type NullTime = sql.Null[Time]

// Scan implements sql.Scanner. The driver may already have parsed a DATETIME column into a time.Time.
func (t *Time) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		t.Time = v.UTC()
	case string:
		return t.parse(v)
	case []byte:
		return t.parse(string(v))
	default:
		return fmt.Errorf("stored.Time: cannot scan %T", src)
	}
	return nil
}

func (t *Time) parse(s string) error {
	// The fraction is optional when parsing: ".999999" accepts a missing one
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05.999999", s, time.UTC)
	if err != nil {
		return fmt.Errorf("stored.Time: %w", err)
	}
	t.Time = parsed
	return nil
}

// Value implements driver.Valuer.
func (t Time) Value() (driver.Value, error) {
	return t.UTC().Format(storedLayout), nil
}
