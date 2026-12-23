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
