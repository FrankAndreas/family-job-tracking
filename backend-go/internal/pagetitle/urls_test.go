package pagetitle

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pyurl"
)

func TestURLsAsPython(t *testing.T) {
	var values struct {
		Split []struct {
			URL          string
			OK           bool `json:"ok"`
			Scheme, Host string
			Port         int
			Target       string
		}
		Join []struct {
			Base, Location, Out string
			Raises              bool
		}
	}
	raw, err := os.ReadFile("testdata/urls.json")
	if err == nil {
		err = json.Unmarshal(raw, &values)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range values.Split {
		scheme, host, port, target, ok := split(c.URL)
		if ok != c.OK || ok && (scheme != c.Scheme || host != c.Host || port != c.Port || target != c.Target) {
			t.Errorf("%q: %v %q %q %d %q, want %v %q %q %d %q", c.URL, ok, scheme, host, port, target,
				c.OK, c.Scheme, c.Host, c.Port, c.Target)
		}
	}
	for _, c := range values.Join {
		got, err := pyurl.Join(c.Base, c.Location)
		if (err != nil) != c.Raises || !c.Raises && got != c.Out {
			t.Errorf("join %q %q: %q %v, want %q %v", c.Base, c.Location, got, err, c.Out, c.Raises)
		}
	}
}
