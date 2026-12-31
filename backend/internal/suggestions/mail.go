package suggestions

// Which of a mail's links are suggestions, and the answer to a mail that brings nothing new.

import (
	"context"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/localtime"
	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend/internal/pyurl"
)

// maxLinkLength is how many characters a suggestion's link may have.
const maxLinkLength = 500

// forwardStart is a line where a forwarded mail begins, below the signature of the one who forwards it.
var forwardStart = regexp.MustCompile(`(?i)^[` + space + `*]*(-{5,}|_{10,}|(von|from)[` + space + `*]*:|begin forwarded message|anfang der weitergeleiteten)`)

// profiles are sites whose links in a mail are mostly a company's profile or an app's advertisement.
var profiles = []string{"aka.ms", "facebook.com", "instagram.com", "linkedin.com", "tiktok.com", "twitter.com", "x.com",
	"xing.com", "youtube.com"}

// splitSignature divides a mail's text into the signatures, from a line "-- " to the end or a forwarded mail, and the
// rest.
func splitSignature(body string) (rest, signature string) {
	var texts [2]strings.Builder
	in := 0
	for line := range strings.Lines(body) {
		bare := strings.TrimLeft(strings.TrimRight(line, "\r\n"), "> ")
		switch {
		case bare == "-- ":
			in = 1
		case in == 1 && forwardStart.MatchString(bare):
			in = 0
		}
		texts[in].WriteString(line)
	}
	return texts[0].String(), texts[1].String()
}

// aside says whether a link next to others is hardly a job: a site's home page, or a profile.
func aside(link string) bool {
	parts, err := pyurl.Split(link)
	if err != nil {
		return false
	}
	if strings.Trim(parts.Path, "/") == "" && parts.Query == "" && !strings.Contains(link, "#") {
		return true
	}
	host := pytext.Lower(parts.Hostname())
	if strings.HasSuffix("."+host, ".linkedin.com") && strings.HasPrefix(parts.Path, "/jobs/") {
		return false
	}
	return slices.ContainsFunc(profiles, func(site string) bool { return strings.HasSuffix("."+host, "."+site) })
}

// LinksOfMail are the links of a mail's text and HTML to make suggestions of: none of a signature, and home pages and
// profiles only when there is nothing else.
func LinksOfMail(body string, inHTML, inSignature []string) []string {
	rest, below := splitSignature(body)
	keys := func(links []string) map[string]bool {
		out := map[string]bool{}
		for _, link := range links {
			out[NormalizeURL(link)] = true
		}
		return out
	}
	// A bounded number of links, as everywhere here
	page := ExtractLinks(inHTML[:min(len(inHTML), maxSchemes)]...)
	text := ExtractLinks(rest)
	inText, inPage := keys(text), keys(page)
	signed := keys(ExtractLinks(below))
	marked := keys(ExtractLinks(inSignature[:min(len(inSignature), maxSchemes)]...))
	var links, asides []string
	for _, link := range ExtractLinks(append(text, page...)...) {
		key := NormalizeURL(link)
		if signed[key] && !inText[key] || marked[key] && !inPage[key] {
			continue
		}
		if aside(link) {
			asides = append(asides, link)
		} else {
			links = append(links, link)
		}
	}
	if len(links) == 0 {
		return asides
	}
	return links
}

// KnownLink is a mail's link that makes no suggestion: an earlier one has it, or (nil) it is too long.
type KnownLink struct {
	URL     string
	Earlier *Duplicate
}

// KnownLinks are the links CreateFromMail read of a mail, when it made no suggestion of any.
func KnownLinks(ctx context.Context, tx *q.Queries, links []string) ([]KnownLink, error) {
	var out []KnownLink
	for _, link := range links[:min(len(links), maxMailLinks)] {
		known := KnownLink{URL: link}
		if pytext.Len(link) <= maxLinkLength {
			found, err := FindDuplicates(ctx, tx, link, 0)
			if err != nil {
				return nil, err
			}
			if i := slices.IndexFunc(found, func(d Duplicate) bool { return d.Kind == "suggestion" }); i >= 0 {
				known.Earlier = &found[i]
			}
		}
		out = append(out, known)
	}
	return out, nil
}

// statusNames are what became of a suggestion, in words.
var statusNames = map[string]string{"open": "noch offen", "applied": "beworben", "declined": "nicht interessiert"}

// KnownMail is the answer to a mail whose links are all known: subject, plain text and HTML, in German.
func KnownMail(links []KnownLink, appURL string, zone *time.Location) (subject, text, page string) {
	const intro = "Aus deiner Mail ist kein neuer Vorschlag entstanden:"
	var plain, rich strings.Builder
	plain.WriteString(intro + "\n\n")
	rich.WriteString("<p>" + intro + "</p><ul>")
	for _, link := range links {
		what := "Der Link ist zu lang (über 500 Zeichen)"
		if link.Earlier != nil {
			what = link.Earlier.Label + ":"
			if made, err := time.Parse(time.RFC3339, link.Earlier.Date); err == nil {
				what += " am " + localtime.Day(made, zone).Format("02.01.2006")
			}
			what += " vorgeschlagen"
			if link.Earlier.Status != nil {
				what += ", " + statusNames[*link.Earlier.Status]
			}
		}
		plain.WriteString("- " + what + "\n  " + link.URL + "\n")
		rich.WriteString("<li>" + html.EscapeString(what) + `<br><a href="` + html.EscapeString(link.URL) + `">` +
			html.EscapeString(link.URL) + "</a></li>")
	}
	rich.WriteString("</ul>")
	if appURL != "" {
		to := strings.TrimRight(appURL, "/") + "/vorschlaege"
		plain.WriteString("\nZu den Vorschlägen: " + to + "\n")
		rich.WriteString(`<p><a href="` + html.EscapeString(to) + `">Zu den Vorschlägen</a></p>`)
	}
	return "Bewerbungen: kein neuer Vorschlag", plain.String(), rich.String()
}
