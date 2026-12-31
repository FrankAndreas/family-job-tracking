// Package suggestions is suggestions.py: links to open apprenticeships, their duplicates and the links in e-mails.
package suggestions

import (
	"context"
	"database/sql"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend/internal/pyurl"
)

// Tag makes an address the suggestions': bewerbungen+vorschlag@<domain>. Application tags never contain an "o", so
// this can't clash.
const Tag = "vorschlag"

const maxMailLinks = 10

// How much is looked at, so a hostile mail takes no time: far more than the ten links read of a mail, and than the 500
// characters a link may have.
const (
	maxLinkBytes = 4000
	maxSchemes   = 1000 // of a text
)

// space is Python's \s of a str.
const space = `\t-\r\x1c- \x85\xa0\p{Z}`

var (
	scheme        = regexp.MustCompile(`(?i)https?://`)
	forwardPrefix = regexp.MustCompile(`(?i)^[` + space + `]*((fwd?|wg)[` + space + `]*:[` + space + `]*)+`)
)

// NormalizeURL is the form of a link used to find duplicates: no www., fragment, tracking parameters or trailing slash.
// What is no link (an application's posting_url may be free text) is compared as text, and so is one Python can't
// split.
func NormalizeURL(raw string) string {
	parts, err := pyurl.Split(pytext.Strip(raw))
	netloc := ""
	if err == nil {
		netloc = strings.TrimPrefix(pytext.Lower(parts.Hostname()), "www.")
		// A port that is none counts as not written
		if port, _, err := parts.Port(); err == nil && port != 0 {
			netloc += ":" + strconv.Itoa(port)
		}
	}
	if netloc == "" {
		return pytext.Lower(strings.Join(strings.FieldsFunc(raw, pytext.IsSpace), " "))
	}
	query := slices.DeleteFunc(pyurl.ParseQSL(parts.Query), func(p pyurl.Pair) bool {
		key := pytext.Lower(p.Name)
		return strings.HasPrefix(key, "utm_") || key == "fbclid" || key == "gclid"
	})
	slices.SortFunc(query, func(a, b pyurl.Pair) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Value, b.Value)
	})
	encoded := make([]string, len(query))
	for i, p := range query {
		encoded[i] = url.QueryEscape(p.Name) + "=" + url.QueryEscape(p.Value)
	}
	return pyurl.Parts{
		Scheme: parts.Scheme, Netloc: netloc, HasNetloc: true, Path: strings.TrimRight(parts.Path, "/"),
		Query: strings.Join(encoded, "&"), HasQuery: len(encoded) > 0,
	}.Unsplit()
}

// soonDays is how near a deadline is worth a line in the reminder and a tile on the overview.
const soonDays = 7

// DeadlineSoon says whether the deadline is today or in the next days. Both are dates at midnight UTC.
func DeadlineSoon(deadline, today time.Time) bool {
	return !deadline.Before(today) && !deadline.After(today.AddDate(0, 0, soonDays))
}

// Label is "Company – position", either one alone, or the link's host if both are empty.
func Label(company, position, link string) string {
	if text := join(company, position); text != "" {
		return text
	}
	host := link
	if parts, err := pyurl.Split(link); err == nil && parts.Hostname() != "" {
		host = parts.Hostname()
	}
	return strings.TrimPrefix(pytext.Lower(host), "www.")
}

func join(company, position string) string {
	if company == "" || position == "" {
		return company + position
	}
	return company + " – " + position
}

// Duplicate is an earlier suggestion or application with the same link. Only a suggestion has a status.
type Duplicate struct {
	Kind   string  `json:"kind" enum:"suggestion,application"`
	ID     int64   `json:"id"`
	Label  string  `json:"label"`
	Date   string  `json:"date"`
	Status *string `json:"status,omitempty" required:"false"`
}

// FindDuplicates are the earlier suggestions (but exclude) and applications with the same normalised link.
func FindDuplicates(ctx context.Context, tx *q.Queries, link string, exclude int64) ([]Duplicate, error) {
	key := NormalizeURL(link)
	found := []Duplicate{}
	earlier, err := tx.SuggestionsByKey(ctx, key)
	if err != nil {
		return nil, err
	}
	for _, s := range earlier {
		if s.ID != exclude {
			found = append(found, Duplicate{Kind: "suggestion", ID: s.ID, Label: Label(s.Company, s.Position, s.Url),
				Date: localtime.ISO(s.CreatedAt.Time), Status: &s.Status})
		}
	}
	applications, err := tx.ApplicationsWithPostingURL(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range applications {
		if NormalizeURL(a.PostingUrl) != key {
			continue
		}
		title := a.Company
		if a.Position != "" {
			title += " – " + a.Position
		}
		found = append(found, Duplicate{Kind: "application", ID: a.ID, Label: title,
			Date: localtime.ISO(a.CreatedAt.Time)})
	}
	return found, nil
}

// linkEnd is where a link ends whose part after "https://" starts text: before a space, a quote or an angle or square
// bracket, before a round bracket whose other half isn't in the link, and before punctuation at its end. An apostrophe
// belongs to it only inside a word.
func linkEnd(text string) int {
	end := min(len(text), maxLinkBytes)
	var open []int
	var before rune
scan:
	for i, c := range text[:end] {
		switch {
		case pytext.IsSpace(c) || strings.ContainsRune(`<>"[]`, c):
			end = i
			break scan
		case c == '\'':
			after, _ := utf8.DecodeRuneInString(text[i+1:])
			if !inWord(before) || !inWord(after) {
				end = i
				break scan
			}
		case c == '(':
			open = append(open, i)
		case c == ')':
			if len(open) == 0 {
				end = i
				break scan
			}
			open = open[:len(open)-1]
		}
		before = c
	}
	if len(open) > 0 {
		end = open[0]
	}
	return len(strings.TrimRight(text[:end], ".,;:!?"))
}

func inWord(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }

// ExtractLinks are the http(s) links in the texts, in order, without repeats.
func ExtractLinks(texts ...string) []string {
	links := []string{}
	seen := map[string]bool{}
	for _, text := range texts {
		for range maxSchemes {
			at := scheme.FindStringIndex(text)
			if at == nil {
				break
			}
			end := at[1] + linkEnd(text[at[1]:])
			if found := text[at[0]:end]; end > at[1] && !seen[found] {
				seen[found] = true
				links = append(links, found)
			}
			text = text[end:]
		}
	}
	return links
}

// CleanSubject is a forwarded mail's subject without "Fwd:", "Fw:" or "WG:".
func CleanSubject(subject string) string {
	return pytext.Strip(forwardPrefix.ReplaceAllString(subject, ""))
}

// CreateFromMail stores a suggestion for each new link (at most ten read) and gives their ids; the subject names the
// position if there is one.
func CreateFromMail(ctx context.Context, tx *q.Queries, userID int64, links []string, subject string,
	now time.Time) ([]int64, error) {
	keys, err := tx.SuggestionKeys(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, key := range keys {
		known[key] = true
	}
	var created []q.InsertSuggestionParams
	for _, link := range links[:min(len(links), maxMailLinks)] {
		key := NormalizeURL(link)
		if known[key] || pytext.Len(link) > maxLinkLength {
			continue
		}
		known[key] = true
		created = append(created, q.InsertSuggestionParams{
			Url: link, UrlKey: key, Status: "open", Source: "mail",
			CreatedBy: sql.NullInt64{Int64: userID, Valid: true}, CreatedAt: stored.Time{Time: now},
		})
	}
	if len(created) == 1 {
		created[0].Position = pytext.Cut(CleanSubject(subject), 200)
	}
	ids := []int64{}
	for _, params := range created {
		row, err := tx.InsertSuggestion(ctx, params)
		if err != nil {
			return nil, err
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}
