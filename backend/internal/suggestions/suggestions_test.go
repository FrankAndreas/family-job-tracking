package suggestions_test

// tests/test_suggestions.py (the rules; the routes are in internal/api), and Python's answers in testdata/.

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend/internal/db"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend/internal/suggestions"
)

var ctx = context.Background()

func open(t *testing.T) (*sql.DB, *q.Queries) {
	t.Helper()
	conn, err := db.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	return conn, q.New(conn)
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.Yousty.ch/de-CH/lehrstellen/123/":         "https://yousty.ch/de-CH/lehrstellen/123",
		"HTTPS://jobs.ch/a?b=2&a=1#top":                        "https://jobs.ch/a?a=1&b=2",
		"https://jobs.ch/a?utm_source=x&id=7&fbclid=y&gclid=z": "https://jobs.ch/a?id=7",
		"  https://jobs.ch/a  ":                                "https://jobs.ch/a",
		"Inserat auf Papier":                                   "inserat auf papier",
	} {
		if got := suggestions.NormalizeURL(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func add(t *testing.T, tx *q.Queries, url, company, position string, minute int) q.Suggestion {
	t.Helper()
	row, err := tx.InsertSuggestion(ctx, q.InsertSuggestionParams{
		Url: url, UrlKey: suggestions.NormalizeURL(url), Company: company, Position: position, Status: "open",
		Source: "app", CreatedAt: stored.Time{Time: time.Date(2026, 10, 1, 8, minute, 0, 0, time.UTC)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestLabelFallsBackToHost(t *testing.T) {
	if got := suggestions.Label("", "", "https://www.yousty.ch/x"); got != "yousty.ch" {
		t.Errorf("%q", got)
	}
	if got := suggestions.Label("Migros", "Informatiker", "https://jobs.ch/y"); got != "Migros – Informatiker" {
		t.Errorf("%q", got)
	}
}

func TestFindDuplicatesInSuggestionsAndApplications(t *testing.T) {
	conn, tx := open(t)
	first := add(t, tx, "https://www.yousty.ch/x?utm_source=mail", "Migros", "", 0)
	for _, a := range [][3]string{{"Coop", "https://yousty.ch/x/", "abcd"}, {"Lidl", "Inserat auf Papier", "efgh"}} {
		if _, err := conn.Exec(`INSERT INTO applications (company, position, location, contact_name, contact_email,
			contact_phone, posting_url, channel, notes, mail_tag, archived, created_at)
			VALUES (?, '', '', '', '', '', ?, 'email', '', ?, 0, '2026-10-01 09:00:00.000000')`, a[0], a[1], a[2]); err != nil {
			t.Fatal(err)
		}
	}
	found, err := suggestions.FindDuplicates(ctx, tx, "https://yousty.ch/x", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range found {
		got = append(got, d.Kind+" "+d.Label)
	}
	if !slices.Equal(got, []string{"suggestion Migros", "application Coop"}) || *found[0].Status != "open" ||
		found[1].Status != nil || found[0].Date != "2026-10-01T08:00:00Z" {
		t.Errorf("%v %v", got, found)
	}
	found, err = suggestions.FindDuplicates(ctx, tx, "https://yousty.ch/x", first.ID)
	if err != nil || len(found) != 1 || found[0].Kind != "application" {
		t.Errorf("%v %v", found, err)
	}
}

func TestExtractLinks(t *testing.T) {
	text := "Schau mal: https://yousty.ch/a. Und (https://jobs.ch/b?x=1), nochmals https://yousty.ch/a"
	got := suggestions.ExtractLinks(text, "https://jobs.ch/b?x=1", "mailto:hr@migros.ch", "https://migros.ch/c")
	want := []string{"https://yousty.ch/a", "https://jobs.ch/b?x=1", "https://migros.ch/c"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Brackets and apostrophes can be part of a link; those around it aren't.
func TestExtractLinksWithBrackets(t *testing.T) {
	for in, want := range map[string]string{
		"https://jobs.ch/Koch_(EFZ)":                "https://jobs.ch/Koch_(EFZ)",
		"(siehe https://jobs.ch/Koch_(EFZ)).":       "https://jobs.ch/Koch_(EFZ)",
		"(https://jobs.ch/a)":                       "https://jobs.ch/a",
		"[Stelle](https://jobs.ch/a), gut":          "https://jobs.ch/a",
		"https://jobs.ch/a(siehe unten)":            "https://jobs.ch/a",
		"https://jobs.ch/a?t=L'Oréal&id=3":          "https://jobs.ch/a?t=L'Oréal&id=3",
		"'https://jobs.ch/a', und":                  "https://jobs.ch/a",
		"<a href='https://jobs.ch/a'>":              "https://jobs.ch/a",
		"https://jobs.ch/f?x=(a)(b)&y=1) mehr Text": "https://jobs.ch/f?x=(a)(b)&y=1",
	} {
		if got := suggestions.ExtractLinks(in); !slices.Equal(got, []string{want}) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestExtractLinksSideBySide(t *testing.T) {
	both := []string{"https://jobs.ch/a", "https://jobs.ch/b"}
	for in, want := range map[string][]string{
		"(https://jobs.ch/a)(https://jobs.ch/b)":  both,
		"'https://jobs.ch/a','https://jobs.ch/b'": both,
		"https://jobs.ch/a(https://jobs.ch/b":     both,
		"https://) und https://' und https://...": {},
	} {
		if got := suggestions.ExtractLinks(in); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// Anyone can send a mail: a hostile one takes no time
	begin := time.Now()
	suggestions.ExtractLinks(strings.Repeat("https://(", 1<<20))
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("took %v", took)
	}
}

func TestCleanSubject(t *testing.T) {
	for in, want := range map[string]string{
		"Fwd: Lehrstelle Informatiker": "Lehrstelle Informatiker", "WG: Fw: FWD:  Koch": "Koch", "Koch": "Koch",
	} {
		if got := suggestions.CleanSubject(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// What a mail with links makes: of at most ten links those not there yet; the subject names the position of one alone.
func TestCreateFromMail(t *testing.T) {
	conn, tx := open(t)
	if _, err := conn.Exec(`INSERT INTO users (name, is_admin, wants_reminders, is_active, email_from_hub, created_at)
		VALUES ('Papa', 1, 0, 1, 0, '2026-10-01 08:00:00.000000')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	create := func(links []string, subject string) (ids []int64) {
		t.Helper()
		err := db.InTx(ctx, conn, func(tx *q.Queries) (err error) {
			ids, err = suggestions.CreateFromMail(ctx, tx, 1, links, subject, now)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	ids := create([]string{"https://www.yousty.ch/x?utm_source=share"}, "Fwd: "+strings.Repeat("ä", 300))
	row, err := tx.SuggestionByID(ctx, ids[0])
	if err != nil || len(ids) != 1 || row.Url != "https://www.yousty.ch/x?utm_source=share" ||
		row.UrlKey != "https://yousty.ch/x" || row.Position != strings.Repeat("ä", 200) || row.Source != "mail" ||
		row.Status != "open" || row.CreatedBy.Int64 != 1 || !row.CreatedAt.Time.Equal(now) || row.Company != "" {
		t.Errorf("%v %+v %v", ids, row, err)
	}
	// Ten are read: a known one, one twice, one too long, seven new ones; what follows the tenth isn't
	links := []string{"https://yousty.ch/x/", "https://jobs.ch/1", "https://jobs.ch/1/", "https://jobs.ch/" + strings.Repeat("a", 500)}
	for i := 2; i <= 9; i++ {
		links = append(links, "https://jobs.ch/"+string(rune('0'+i)))
	}
	ids = create(links, "Ideen")
	if len(ids) != 7 {
		t.Fatalf("%v", ids)
	}
	for _, id := range ids {
		if row, err := tx.SuggestionByID(ctx, id); err != nil || row.Position != "" {
			t.Errorf("%+v %v", row, err)
		}
	}
	if ids := create([]string{"https://jobs.ch/1"}, "Koch"); len(ids) != 0 {
		t.Errorf("%v", ids)
	}
}

func table(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

func TestLinksAsPython(t *testing.T) {
	var values struct {
		Normalize []struct {
			In, Out string
			Raises  bool
		}
		Label []struct {
			URL, Out string
			Raises   bool
		}
		Extract []struct {
			In  string
			Out []string
		}
		Subjects []struct{ In, Out string }
	}
	table(t, "testdata/links.json", &values)
	for _, c := range values.Normalize {
		want := c.Out
		if c.Raises {
			// Python answers 500; here such a link counts as text
			want = strings.ToLower(strings.Join(strings.Fields(c.In), " "))
		}
		if got := suggestions.NormalizeURL(c.In); got != want {
			t.Errorf("normalize %q: %q, want %q", c.In, got, want)
		}
	}
	for _, c := range values.Label {
		if got := suggestions.Label("", "", c.URL); !c.Raises && got != c.Out {
			t.Errorf("label %q: %q, want %q", c.URL, got, c.Out)
		}
	}
	for _, c := range values.Extract {
		if got := suggestions.ExtractLinks(c.In); !slices.Equal(got, c.Out) {
			t.Errorf("extract %q: %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range values.Subjects {
		if got := suggestions.CleanSubject(c.In); got != c.Out {
			t.Errorf("subject %q: %q, want %q", c.In, got, c.Out)
		}
	}
}
