package inbound

// What needs a moment inside the service: changes made while a mail is on its way, and a reader that crashes.
// Invented mails only.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/files"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/mailparse"
)

func service(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	return &Service{DB: conn, Files: files.Store{Dir: filepath.Join(dir, "files")}, Zone: zone}
}

func exec(t *testing.T, s *Service, query string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func application(t *testing.T, s *Service, company, tag, contact string) {
	t.Helper()
	exec(t, s, `INSERT INTO applications (company, position, location, contact_name, contact_email, contact_phone,
		posting_url, channel, notes, mail_tag, archived, created_at)
		VALUES (?, '', '', '', ?, '', '', 'email', '', ?, 0, '2026-10-01 10:00:00.000000')`, company, contact, tag)
}

func column(t *testing.T, s *Service, query string) []string {
	t.Helper()
	rows, err := s.DB.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		found = append(found, value)
	}
	return found
}

func onDisk(t *testing.T, s *Service) []string {
	t.Helper()
	found := []string{}
	err := filepath.WalkDir(s.Files.Dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(s.Files.Dir, path)
		found = append(found, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

const mail = "From: hr@migros.ch\r\nTo: bewerbungen+abcd@example.ch\r\nSubject: Einladung\r\n" +
	"Message-ID: <1@migros.ch>\r\n\r\nGuten Tag\r\n"

// once runs change between a mail's files and its rows, the first time.
func once(s *Service, change func()) {
	s.written = func() {
		s.written = nil
		change()
	}
}

func process(t *testing.T, s *Service) Result {
	t.Helper()
	result, err := s.Process(context.Background(), []byte(mail), "")
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestApplicationDeletedWhileItsMailArrives(t *testing.T) {
	for name, after := range map[string]func(*testing.T, *Service){
		"gone": func(*testing.T, *Service) {},
		// SQLite gives the next one the same id: it must not get the mail
		"its id taken again": func(t *testing.T, s *Service) { application(t, s, "Coop", "wxyz", "") },
	} {
		t.Run(name, func(t *testing.T) {
			s := service(t)
			application(t, s, "Migros", "abcd", "")
			once(s, func() {
				exec(t, s, "DELETE FROM applications")
				after(t, s)
			})
			result := process(t, s)
			if result.Status != Stored || result.ApplicationID != nil {
				t.Errorf("%+v", result)
			}
			want := []string{"_posteingang/2026-" + time.Now().Format("01-02") + "_migros-ch_mail-Einladung.eml"}
			if got := onDisk(t, s); !slices.Equal(got, want) {
				t.Errorf("%v, want %v", got, want)
			}
			if got := column(t, s, "SELECT raw_path FROM emails WHERE application_id IS NULL"); !slices.Equal(got, want) {
				t.Errorf("%v", got)
			}
			if got := column(t, s, "SELECT id FROM events"); len(got) != 0 {
				t.Errorf("events %v", got)
			}
		})
	}
}

func TestApplicationRenamedWhileItsMailArrives(t *testing.T) {
	s := service(t)
	application(t, s, "Migros", "abcd", "")
	once(s, func() { exec(t, s, "UPDATE applications SET company = 'Coop'") })
	if result := process(t, s); result.ApplicationID == nil {
		t.Errorf("%+v", result)
	}
	if got := onDisk(t, s); len(got) != 1 || !strings.HasPrefix(got[0], "migros/") {
		t.Errorf("%v", got)
	}
}

// The database is free while a mail's files are written, and whoever waits for the lock doesn't hold it.
func TestDatabaseIsFreeWhileAMailIsStored(t *testing.T) {
	s := service(t)
	writing, goOn := make(chan struct{}), make(chan struct{})
	once(s, func() {
		close(writing)
		<-goOn
	})
	processed, assigned := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := s.Process(context.Background(), []byte(mail), "")
		processed <- err
	}()
	<-writing
	go func() { assigned <- s.Assign(context.Background(), 99, 99, "") }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var rows int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM emails").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d, %v", rows, err)
	}
	select {
	case err := <-assigned:
		t.Errorf("assigned while a mail is stored: %v", err)
	default:
	}
	close(goOn)
	if err := <-processed; err != nil {
		t.Error(err)
	}
	if err := <-assigned; !errors.Is(err, ErrNoMail) {
		t.Error(err)
	}
}

func TestReaderThatCrashesMakesTheMailUnreadable(t *testing.T) {
	s := service(t)
	s.read = func([]byte, string, *time.Location) (*mailparse.Mail, error) {
		var none []int
		_ = none[len(mail)]
		return nil, nil
	}
	if result := process(t, s); result.Status != Stored {
		t.Errorf("%+v", result)
	}
	got := column(t, s, "SELECT subject || '|' || parse_error || '|' || raw_path FROM emails")
	if len(got) != 1 || !strings.HasPrefix(got[0], "(konnte nicht gelesen werden)|Fehler beim Lesen der Mail|_posteingang/") {
		t.Errorf("%v", got)
	}
	raw, err := os.ReadFile(filepath.Join(s.Files.Dir, onDisk(t, s)[0]))
	if err != nil || string(raw) != mail {
		t.Errorf("%q, %v", raw, err)
	}
	if result := process(t, s); result.Status != Duplicate {
		t.Errorf("%+v", result)
	}
}

func TestMovedBackFileThatLostItsNameGetsAnother(t *testing.T) {
	s := service(t)
	process(t, s)
	id := int64(1)
	var places []place
	if err := s.inTx(context.Background(), func(ctx context.Context, tx *q.Queries) (err error) {
		_, places, err = mailFiles(ctx, tx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	old := places[0].path
	move := func(path string) (string, error) { return s.Files.MoveToCompany(path, "Coop") }
	broken := errors.New("broken")
	err := s.moving(context.Background(), id, places, move, func(context.Context, *q.Queries, []place) error {
		// Someone else's file takes the old name meanwhile
		if err := os.WriteFile(filepath.Join(s.Files.Dir, old), []byte("other"), 0o644); err != nil {
			t.Fatal(err)
		}
		return broken
	})
	if !errors.Is(err, broken) {
		t.Fatal(err)
	}
	now := column(t, s, "SELECT raw_path FROM emails")[0]
	if now == old || !strings.HasSuffix(now, "_2.eml") {
		t.Errorf("%q, was %q", now, old)
	}
	for path, want := range map[string]string{old: "other", now: mail} {
		if got, err := os.ReadFile(filepath.Join(s.Files.Dir, path)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
}
