package mailparse

// What this app takes from an HTML part: its text, and its links.

import (
	"slices"
	"strings"

	"github.com/frankandreas/family-job-tracking/backend/internal/mail"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
)

// blocks are the elements that start and end a line.
var blocks = []string{"p", "div", "br", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6"}

// htmlToText is mailparse.html_to_text.
func htmlToText(page string) string {
	var parts strings.Builder
	skip := 0
	mail.ParseHTML(page, mail.HTMLHandler{
		Start: func(tag string, _ []mail.HTMLAttr) {
			if tag == "script" || tag == "style" {
				skip++
			} else if slices.Contains(blocks, tag) {
				parts.WriteByte('\n')
			}
		},
		End: func(tag string) {
			if tag == "script" || tag == "style" {
				skip = max(0, skip-1)
			} else if slices.Contains(blocks, tag) {
				parts.WriteByte('\n')
			}
		},
		Data: func(text string) {
			if skip == 0 {
				parts.WriteString(text)
			}
		},
	})
	// Each line's white space made one blank and trimmed, at most one empty line between two, the whole trimmed
	var out strings.Builder
	empty := 0
	for _, line := range splitLines(parts.String()) {
		words := strings.FieldsFunc(line, pytext.IsSpace)
		if len(words) == 0 {
			empty++
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n")
			if empty > 0 {
				out.WriteString("\n")
			}
		}
		empty = 0
		out.WriteString(strings.Join(words, " "))
	}
	return out.String()
}

// splitLines is str.splitlines.
func splitLines(s string) []string {
	var out []string
	start := 0
	for i, c := range s {
		switch c {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			if c == '\n' && i > 0 && s[i-1] == '\r' {
				start = i + 1
				continue
			}
			out = append(out, s[start:i])
			start = i + len(string(c))
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// linksOf is _LinkCollector: the hrefs of a page, those inside a signature apart. Gmail, Outlook and Thunderbird put it
// into a div with "signature" in its class or id.
func linksOf(page string) (links, signature []string) {
	inside := 0 // open divs, from the signature's on
	mail.ParseHTML(page, mail.HTMLHandler{
		Attributes: true,
		Start: func(tag string, attrs []mail.HTMLAttr) {
			if tag == "div" && (inside > 0 || isSignature(attrs)) {
				inside++
			}
			if tag != "a" {
				return
			}
			// dict(attrs): the last one counts
			href := ""
			for _, a := range attrs {
				if a.Name == "href" {
					href = a.Value
				}
			}
			switch href = pytext.Strip(href); {
			case href == "":
			case inside > 0:
				signature = append(signature, href)
			default:
				links = append(links, href)
			}
		},
		End: func(tag string) {
			if tag == "div" && inside > 0 {
				inside--
			}
		},
	})
	return links, signature
}

func isSignature(attrs []mail.HTMLAttr) bool {
	return slices.ContainsFunc(attrs, func(a mail.HTMLAttr) bool {
		return (a.Name == "class" || a.Name == "id") && strings.Contains(strings.ToLower(a.Value), "signature")
	})
}
