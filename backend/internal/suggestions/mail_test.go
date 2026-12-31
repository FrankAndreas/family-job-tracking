package suggestions_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

// Which links of a mail are suggestions: not those of a signature, and sites' home pages and profiles only when there
// is nothing else.
func TestLinksOfAMail(t *testing.T) {
	const job, other = "https://yousty.ch/lehrstelle/1", "https://jobs.ch/2"
	for name, c := range map[string]struct {
		body            string
		html, signature []string
		want            []string
	}{
		"plain":                      {"Schau " + job + " und " + other, nil, nil, []string{job, other}},
		"text and html, once":        {job, []string{job, other}, nil, []string{job, other}},
		"signature":                  {job + "\n\n-- \nPapa\nhttps://firma.ch/team", nil, nil, []string{job}},
		"signature, Windows lines":   {job + "\r\n-- \r\nhttps://firma.ch/team\r\n", nil, nil, []string{job}},
		"signature above a forward":  {"Schau!\n-- \nPapa https://firma.ch/team\n---------- Forwarded message ---------\nVon: x\n" + job, nil, nil, []string{job}},
		"signature above Outlook's":  {"-- \nPapa https://firma.ch/team\nVon: Yousty <a@yousty.ch>\n" + job, nil, nil, []string{job}},
		"signature of the forwarded": {"> " + job + "\n> -- \n> https://firma.ch/team", nil, nil, []string{job}},
		"a line of two dashes":       {job + "\n--\n" + other, nil, nil, []string{job, other}},
		"signature in both parts":    {job + "\nPapa https://firma.ch/team/", []string{job}, []string{"https://www.firma.ch/team"}, []string{job}},
		"text signature, html not":   {job + "\n-- \nhttps://firma.ch/team", []string{job, "https://firma.ch/team"}, nil, []string{job}},
		"in the text, too":           {job + "\n-- \n" + job, nil, nil, []string{job}},
		"only a signature":           {"Siehe Anhang\n-- \nhttps://firma.ch/team", nil, nil, nil},
		"home page beside a job":     {job + "\nPapa, https://www.firma.ch/ https://firma.ch", nil, nil, []string{job}},
		"home page alone":            {"Bewirb dich da: https://www.schreinerei.ch", nil, nil, []string{"https://www.schreinerei.ch"}},
		"home page with a question":  {job + " https://firma.ch/?job=3", nil, nil, []string{job, "https://firma.ch/?job=3"}},
		"home page with a fragment":  {job + " https://firma.ch/#/jobs/3", nil, nil, []string{job, "https://firma.ch/#/jobs/3"}},
		"profiles beside a job":      {job + " https://www.instagram.com/firma https://ch.linkedin.com/company/firma https://aka.ms/o0ukef", nil, nil, []string{job}},
		"a job on LinkedIn":          {job + " https://www.linkedin.com/jobs/view/3", nil, nil, []string{job, "https://www.linkedin.com/jobs/view/3"}},
		"a post alone":               {"https://www.instagram.com/p/abc", nil, nil, []string{"https://www.instagram.com/p/abc"}},
	} {
		if got := suggestions.LinksOfMail(c.body, c.html, c.signature); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestLinksOfAHostileMail(t *testing.T) {
	html := slices.Repeat([]string{"https://a.ch/" + strings.Repeat("a&", 200)}, 20000)
	for i := range html {
		html[i] += strings.Repeat("x", i%977)
	}
	start := time.Now()
	suggestions.LinksOfMail(strings.Repeat("-- \nVon: https://b.ch/\n", 200000), html, html)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestKnownLinksMail(t *testing.T) {
	status := func(s string) *string { return &s }
	known := []suggestions.KnownLink{
		{URL: "https://jobs.ch/1?a=1&b=2", Earlier: &suggestions.Duplicate{Label: "Migros – Koch", Date: "2026-10-01T22:30:00Z", Status: status("open")}},
		{URL: "https://jobs.ch/2", Earlier: &suggestions.Duplicate{Label: "<Coop>", Date: "2026-10-02T08:00:00Z", Status: status("declined")}},
		{URL: "https://jobs.ch/3", Earlier: &suggestions.Duplicate{Label: "jobs.ch", Date: "2026-10-02T08:00:00Z", Status: status("applied")}},
		{URL: "https://jobs.ch/long"},
	}
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	subject, text, html := suggestions.KnownMail(known, "https://app.example.ch/", zone)
	if subject != "Bewerbungen: kein neuer Vorschlag" {
		t.Error(subject)
	}
	want := "Aus deiner Mail ist kein neuer Vorschlag entstanden:\n\n" +
		"- Migros – Koch: am 02.10.2026 vorgeschlagen, noch offen\n  https://jobs.ch/1?a=1&b=2\n" +
		"- <Coop>: am 02.10.2026 vorgeschlagen, nicht interessiert\n  https://jobs.ch/2\n" +
		"- jobs.ch: am 02.10.2026 vorgeschlagen, beworben\n  https://jobs.ch/3\n" +
		"- Der Link ist zu lang (über 500 Zeichen)\n  https://jobs.ch/long\n\n" +
		"Zu den Vorschlägen: https://app.example.ch/vorschlaege\n"
	if text != want {
		t.Errorf("%q\nwant\n%q", text, want)
	}
	if !strings.Contains(html, "&lt;Coop&gt;") || !strings.Contains(html, "a=1&amp;b=2") || strings.Contains(html, "<Coop>") {
		t.Error(html)
	}
}
