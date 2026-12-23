package inbound

import (
	"encoding/json"
	"os"
	"testing"
)

// The forward patterns against what Python makes of the same texts (scripts/python-values.py).
func TestForwardsAsPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/forwards.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Subjects []struct {
			Subject string
			Forward bool
		}
		Bodies []struct {
			Body   string
			Sender *string
		}
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Subjects) < 40 || len(table.Bodies) < 40 {
		t.Fatal(len(table.Subjects), len(table.Bodies), err)
	}
	for _, c := range table.Subjects {
		if got := isForward(c.Subject); got != c.Forward {
			t.Errorf("isForward(%q) = %v", c.Subject, got)
		}
	}
	for _, c := range table.Bodies {
		want := ""
		if c.Sender != nil {
			want = *c.Sender
		}
		if got := forwardedSender(c.Body); got != want {
			t.Errorf("forwardedSender(%q) = %q, want %q", c.Body, got, want)
		}
	}
}
