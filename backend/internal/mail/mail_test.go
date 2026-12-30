package mail

// What the reader takes from Python's tables, compared with Python (scripts/mail-values.py).

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

func read[T any](t *testing.T, file string) T {
	t.Helper()
	text, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var table T
	if err := json.Unmarshal(text, &table); err != nil {
		t.Fatal(err)
	}
	return table
}

type python struct {
	Entities []struct{ In, Out string }
	Charsets []struct {
		Name    string
		In      []byte
		Out     string
		Unknown bool
	}
}

// Every named character reference Python knows, with and without what follows it.
func TestUnescapeAsPython(t *testing.T) {
	table := read[python](t, "python.json")
	if len(table.Entities) < 4000 {
		t.Fatalf("only %d", len(table.Entities))
	}
	for _, c := range table.Entities {
		if got := unescape(c.In); got != c.Out {
			t.Errorf("unescape(%q) = %q, want %q", c.In, got, c.Out)
		}
	}
}

// The names of charsets, which are known, and every byte of the single-byte ones.
func TestCharsetsAsPython(t *testing.T) {
	// Where a mail's bytes are no text of its charset, the decoders of x/text put other signs than Python's for them.
	// What is text reads the same (the mails' table).
	otherSigns := map[string]bool{"gb2312": true, "gbk": true, "gb18030": true, "shift_jis": true, "shift-jis": true}
	for _, c := range read[python](t, "python.json").Charsets {
		got, ok := decode(c.In, c.Name, false)
		if ok == c.Unknown || ok && got != c.Out && !otherSigns[c.Name] {
			t.Errorf("decode in %q = %q, %v; want %q, unknown %v", c.Name, got, ok, c.Out, c.Unknown)
		}
	}
}

// Every short text of the signs that matter to base64 and quoted-printable.
func TestTransferEncodingsAsPython(t *testing.T) {
	cases := read[[][3]string](t, "transfer.json")
	if len(cases) < 2000 {
		t.Fatalf("only %d", len(cases))
	}
	wrong := 0
	for _, c := range cases {
		part := Parse([]byte("Content-Transfer-Encoding: " + c[0] + "\n\n" + c[1]))
		if got := base64.StdEncoding.EncodeToString(part.Payload()); got != c[2] {
			want, _ := base64.StdEncoding.DecodeString(c[2])
			if wrong++; wrong < 10 {
				t.Errorf("%s of %q = %q, want %q", c[0], c[1], part.Payload(), want)
			}
		}
	}
	if wrong > 0 {
		t.Errorf("%d differ", wrong)
	}
}
