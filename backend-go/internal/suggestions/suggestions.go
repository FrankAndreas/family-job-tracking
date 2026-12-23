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

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pyurl"
)

// Tag makes an address the suggestions': bewerbungen+vorschlag@<domain>. Application tags never contain an "o", so
// this can't clash.
const Tag = "vorschlag"

const maxMailLinks = 10

// space is Python's \s of a str.
const space = `\t-\r\x1c- \x85\xa0\p{Z}`

var (
	link          = regexp.MustCompile(`(?i)https?://[^` + space + `<>"'()\[\]]+`)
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

// ExtractLinks are the http(s) links in the texts, in order, without repeats; trailing punctuation is not part of a
// link.
func ExtractLinks(texts ...string) []string {
	links := []string{}
	seen := map[string]bool{}
	for _, text := range texts {
		for _, match := range link.FindAllString(text, -1) {
			if found := strings.TrimRight(match, ".,;:!?"); !seen[found] {
				seen[found] = true
				links = append(links, found)
			}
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
		if known[key] || pytext.Len(link) > 500 {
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
