// From the budget's backend-go, c6e67bc.
package pytext

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestISOAsPython(t *testing.T) {
	var table struct {
		ISO []struct {
			Text, Wall string
			OK         bool
			Offset     *int64
		}
	}
	raw, err := os.ReadFile("testdata/iso.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	for _, c := range table.ISO {
		got, ok := FromISO(c.Text)
		if ok != c.OK {
			t.Errorf("%q: %v, Python %v", c.Text, ok, c.OK)
			continue
		}
		if !ok {
			continue
		}
		wall := got.Wall.Format("2006-01-02T15:04:05")
		if micro := got.Wall.Nanosecond() / 1000; micro != 0 {
			wall = got.Wall.Format("2006-01-02T15:04:05.000000")
		}
		offset := "-"
		if got.Offset != nil {
			offset = got.Offset.String()
		}
		want := "-"
		if c.Offset != nil {
			want = (time.Duration(*c.Offset) * time.Microsecond).String()
		}
		if wall != c.Wall || offset != want {
			t.Errorf("%q: %s %s, Python %s %s", c.Text, wall, offset, c.Wall, want)
		}
	}
}

// date.fromisoformat, as Python 3.14 answered these.
func TestDateFromISOAsPython(t *testing.T) {
	for text, want := range map[string]string{
		"2026-02-01": "2026-02-01", "20260201": "2026-02-01", "2026-W05": "2026-01-26", "2026-W05-1": "2026-01-26",
		"2026W051": "2026-01-26", "2026W05": "2026-01-26", "2026-02-00": "", "0000-01-01": "", "2026-2-1": "",
		" 2026-01-01": "", "2026-01": "", "2026-001": "", "abcdefg": "",
	} {
		got := ""
		if day, ok := DateFromISO(text); ok {
			got = day.Format("2006-01-02")
		}
		if got != want {
			t.Errorf("DateFromISO(%q) = %q, want %q", text, got, want)
		}
	}
}
