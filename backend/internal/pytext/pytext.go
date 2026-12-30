// Package pytext has Python's string operations the rules rely on, as the Python backend has them: names and limits in
// the database follow them, and Go's own differ in places.
//
// From the budget's backend-go, c6e67bc.
package pytext

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// isSpace is Python's whitespace: Go's unicode.IsSpace lacks the separators U+001C..U+001F.
func isSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

// IsSpace is str.isspace of one character.
func IsSpace(r rune) bool { return isSpace(r) }

// Strip is Python's str.strip(): Python's whitespace trimmed from both ends.
func Strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

// Casefold is Python's str.casefold(). A cases.Caser keeps state, so each call has its own.
func Casefold(s string) string {
	// x/text folds Cherokee to the small letters; Unicode, and Python, to the capitals
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cherokee, r) {
			return unicode.ToUpper(r)
		}
		return r
	}, cases.Fold().String(s))
}

// Lower is Python's str.lower(): the full lower case ("İ" is two characters), and a Greek sigma at a word's end.
func Lower(s string) string { return cases.Lower(language.Und).String(s) }

// Len is Python's len() of a str: code points, as the limits count them.
func Len(s string) int { return utf8.RuneCountInString(s) }

// Cut is s[:n] of a Python str: the first n code points.
func Cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
