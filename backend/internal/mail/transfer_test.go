package mail

import (
	"bytes"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func payload(raw []byte) (out []byte, err error) {
	defer Catch(&err)
	return Parse(raw).Payload(), nil
}

// A real uuencoded attachment is read: 45 bytes a line of 61 characters.
func TestARealUUAttachmentIsRead(t *testing.T) {
	want := bytes.Repeat([]byte("Invented!"), 500) // 100 lines of 45
	var body strings.Builder
	body.WriteString("begin 644 cv.pdf\n")
	for rest := want; len(rest) > 0; {
		n := min(45, len(rest))
		body.WriteByte(byte(' ' + n))
		for i := 0; i < n; i += 3 {
			var group [3]byte
			copy(group[:], rest[i:n])
			bits := int(group[0])<<16 | int(group[1])<<8 | int(group[2])
			for shift := 18; shift >= 0; shift -= 6 {
				body.WriteByte(byte(' ' + bits>>shift&63))
			}
		}
		body.WriteByte('\n')
		rest = rest[n:]
	}
	body.WriteString("`\nend\n")
	got, err := payload([]byte("Content-Transfer-Encoding: x-uuencode\n\n" + body.String()))
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// Blanks at a line's end may be stripped on the way: a line of zeros is then its length alone, and decodes to more
// than the whole body has.
func TestAUUAttachmentWithStrippedLinesIsRead(t *testing.T) {
	got, err := payload([]byte("Content-Transfer-Encoding: x-uuencode\n\nbegin 644 x\nM\nM\n`\nend\n"))
	if err != nil || !bytes.Equal(got, make([]byte, 90)) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// Lines of one character that stands for 63 bytes: 24 MB of them would be 750 MB.
func TestAUUBodyThatGrowsIsOverALimit(t *testing.T) {
	raw := []byte("Content-Transfer-Encoding: uuencode\n\nbegin 644 x\n" + strings.Repeat("_\n", 12<<20))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := payload(raw)
	runtime.ReadMemStats(&after)
	var over *Error
	if !errors.As(err, &over) || !over.Limit || got != nil {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	// All that was allocated, so the peak of the heap, too
	if took := after.TotalAlloc - before.TotalAlloc; took > 200<<20 {
		t.Errorf("%d MB allocated", took>>20)
	}
}
