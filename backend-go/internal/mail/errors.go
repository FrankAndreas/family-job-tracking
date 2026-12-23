package mail

// The reader's parsers follow Python's and fail as they do: where Python raises out of the whole read (a broken header
// its own parser trips over, an unknown charset), and where a mail is larger or deeper than what is read, they panic with
// an *Error. Catch turns it into the error of the call; nothing is ever left out without one.

import "fmt"

// Error is why a mail can't be read.
type Error struct {
	Text string
	// Limit says the mail is beyond what is read here; Python might read it
	Limit bool
}

func (e *Error) Error() string { return e.Text }

func fail(format string, args ...any) {
	panic(&Error{Text: fmt.Sprintf(format, args...)})
}

func limit(format string, args ...any) {
	panic(&Error{Text: "ValueError: " + fmt.Sprintf(format, args...), Limit: true})
}

// Catch is deferred by whoever calls the reader: any *Error raised below becomes *err. A crash of Go's own is not
// caught.
func Catch(err *error) {
	switch r := recover().(type) {
	case nil:
	case *Error:
		*err = r
	default:
		panic(r)
	}
}
