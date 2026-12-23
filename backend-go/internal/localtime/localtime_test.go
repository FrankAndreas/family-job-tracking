package localtime_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
)

// Both clock changes of 2026 in Europe/Zurich, as timeutil has them (scripts/python-values.py).
func TestLocalTime(t *testing.T) {
	var table struct {
		ToUTC  []struct{ Wall, UTC string } `json:"to_utc"`
		Stored []struct{ UTC, Day, ISO string }
	}
	raw, err := os.ReadFile("testdata/times.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.ToUTC) == 0 || len(table.Stored) == 0 {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	// Python's isoformat without a zone
	at := func(text string) time.Time {
		v, err := time.Parse("2006-01-02T15:04:05.999999", text)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range table.ToUTC {
		got := localtime.ToUTC(at(c.Wall), zone)
		if !got.Equal(at(c.UTC)) || got.Location() != time.UTC {
			t.Errorf("ToUTC(%s) = %s, Python %s", c.Wall, got, c.UTC)
		}
	}
	for _, c := range table.Stored {
		v := at(c.UTC)
		if got := localtime.Day(v, zone).Format("2006-01-02"); got != c.Day {
			t.Errorf("Day(%s) = %s, Python %s", c.UTC, got, c.Day)
		}
		if got := localtime.ISO(v); got != c.ISO {
			t.Errorf("ISO(%s) = %s, Python %s", c.UTC, got, c.ISO)
		}
		// The same instant in another zone is the same
		if got := localtime.ISO(v.In(zone)); got != c.ISO {
			t.Errorf("ISO(%s in Zurich) = %s", c.UTC, got)
		}
		if got := localtime.Day(v.In(zone), zone).Format("2006-01-02"); got != c.Day {
			t.Errorf("Day(%s in Zurich) = %s", c.UTC, got)
		}
	}
	// What is finer than Python's microseconds is dropped
	if got := localtime.ISO(time.Date(2026, 7, 1, 8, 0, 0, 999, time.UTC)); got != "2026-07-01T08:00:00Z" {
		t.Errorf("ISO with nanoseconds = %s", got)
	}
}
