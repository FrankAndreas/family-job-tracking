// From the budget's backend-go, c6e67bc.
package pytext

import (
	"encoding/json"
	"os"
	"testing"
	"unicode/utf8"
)

func load(t *testing.T, file string, into any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

type fold struct {
	Point rune
	Text  string
}

func (f *fold) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &[]any{&f.Point, &f.Text})
}

func TestCasefoldAndStripAsPython(t *testing.T) {
	var table struct {
		Texts      []struct{ In, Casefold, Strip string }
		Folds      []fold
		Lowers     []fold
		Lowered    []struct{ In, Lower string }
		Space      []rune `json:"spaces"`
		Unassigned [][2]rune
	}
	load(t, "casefold.json", &table)
	for _, c := range table.Texts {
		if Casefold(c.In) != c.Casefold || Strip(c.In) != c.Strip {
			t.Errorf("%q: %q %q, want %q %q", c.In, Casefold(c.In), Strip(c.In), c.Casefold, c.Strip)
		}
	}
	for _, c := range table.Lowered {
		if got := Lower(c.In); got != c.Lower {
			t.Errorf("Lower(%q) = %q, want %q", c.In, got, c.Lower)
		}
	}
	// Every code point there is
	lowers := map[rune]string{}
	for _, f := range table.Lowers {
		lowers[f.Point] = f.Text
	}
	folds, spaces := map[rune]string{}, map[rune]bool{}
	for _, f := range table.Folds {
		folds[f.Point] = f.Text
	}
	for _, r := range table.Space {
		spaces[r] = true
	}
	// A later Unicode version than the table's Python has characters that Python didn't know; the production image's
	// newer Python does
	unknown := map[rune]bool{}
	for _, span := range table.Unassigned {
		for r := span[0]; r <= span[1]; r++ {
			unknown[r] = true
		}
	}
	wrong := 0
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) || unknown[r] {
			continue
		}
		want, changes := folds[r]
		if !changes {
			want = string(r)
		}
		if got := Casefold(string(r)); got != want || (Strip(string(r)) == "") != spaces[r] {
			if wrong++; wrong <= 20 {
				t.Errorf("U+%04X: casefold %q, space %v; want %q, %v", r, got, Strip(string(r)) == "", want, spaces[r])
			}
		}
	}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		want, changes := lowers[r]
		if !changes {
			want = string(r)
		}
		if got := Lower(string(r)); utf8.ValidRune(r) && !unknown[r] && got != want {
			if wrong++; wrong <= 20 {
				t.Errorf("U+%04X: lower %q, want %q", r, got, want)
			}
		}
	}
	if wrong > 0 {
		t.Errorf("%d code points differ", wrong)
	}
}
