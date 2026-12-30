// From the budget's backend-go, c6e67bc.

package stored

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// dateLayout is how a date is stored: "2026-12-14", as Python's Date column writes it.
const dateLayout = "2006-01-02"

// Date is a date column: scanned from the stored "YYYY-MM-DD" text (or a time.Time the driver made of it), written the
// same way. The time of day is always midnight UTC. Without this the driver would write a time.Time as
// "2026-12-14 00:00:00+00:00", which Python and a WHERE on the text don't match.
type Date struct{ time.Time }

// NullDate is a nullable date column.
type NullDate = sql.Null[Date]

// Scan implements sql.Scanner.
func (d *Date) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		d.Time = time.Date(v.Year(), v.Month(), v.Day(), 0, 0, 0, 0, time.UTC)
	case string:
		return d.parse(v)
	case []byte:
		return d.parse(string(v))
	default:
		return fmt.Errorf("stored.Date: cannot scan %T", src)
	}
	return nil
}

func (d *Date) parse(s string) error {
	parsed, err := time.ParseInLocation(dateLayout, s, time.UTC)
	if err != nil {
		return fmt.Errorf("stored.Date: %w", err)
	}
	d.Time = parsed
	return nil
}

// Value implements driver.Valuer.
func (d Date) Value() (driver.Value, error) {
	return d.Format(dateLayout), nil
}
