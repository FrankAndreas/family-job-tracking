package api

import (
	"encoding/json"
	"os"
	"testing"
)

// The headers of a download, against Starlette's (testdata/disposition.json).
func TestDownloadHeadersAsPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/disposition.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Names []struct{ Name, Header string }
		Types []struct{ Type, Header string }
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Names) < 20 {
		t.Fatal(len(table.Names), err)
	}
	for _, c := range table.Names {
		if got := disposition("attachment", c.Name); got != c.Header {
			t.Errorf("disposition(%q) = %q, want %q", c.Name, got, c.Header)
		}
	}
	for _, c := range table.Types {
		if got := withCharset(c.Type); got != c.Header {
			t.Errorf("withCharset(%q) = %q, want %q", c.Type, got, c.Header)
		}
	}
}
