package inbound

import (
	"regexp"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// space is Python's \s of a str, and word its \w: Go's own are ASCII.
const (
	space = `\t-\r\x1c- \x85\xa0\p{Z}`
	word  = `\p{L}\p{N}_`
)

var (
	forwardSubject = regexp.MustCompile(`(?i)^[` + space + `]*(wg|fwd?)[` + space + `]*:`)
	// The header block a mail client puts above a forwarded mail: "Von: Personal <hr@migros.ch>"
	forwardedFrom = regexp.MustCompile(`(?im)^[` + space + `>*]*(?:von|from)[` + space + `]*:[` + space + `]*(.+)$`)
	bracketed     = regexp.MustCompile(`<([^<>@` + space + `]+@[^<>` + space + `]+)>`)
	plainAddress  = regexp.MustCompile(`[` + word + `.+'-]+@[` + word + `-]+(?:\.[` + word + `-]+)+`)
)

func isForward(subject string) bool { return forwardSubject.MatchString(subject) }

// forwardedSender is the original sender named in a forwarded mail's text, "" if there is none.
func forwardedSender(body string) string {
	for _, line := range forwardedFrom.FindAllStringSubmatch(body, -1) {
		if found := bracketed.FindStringSubmatch(line[1]); found != nil {
			return pytext.Lower(found[1])
		}
		if found := plainAddress.FindString(line[1]); found != "" {
			return pytext.Lower(found)
		}
	}
	return ""
}
