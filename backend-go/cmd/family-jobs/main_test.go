// From the budget's backend-go, c6e67bc.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
)

func TestServeListensOn8000OrTheGivenPort(t *testing.T) {
	cases := []struct {
		args []string
		addr string
	}{
		{nil, ":8000"},
		{[]string{"--port", "8101"}, ":8101"},
		{[]string{"--port=8101"}, ":8101"},
	}
	for _, c := range cases {
		addr, err := serveAddr(c.args)
		if err != nil || addr != c.addr {
			t.Errorf("%v: %q %v, want %q", c.args, addr, err, c.addr)
		}
	}
	for _, bad := range [][]string{{"--port"}, {"--port", "x"}, {"--port", "0"}, {"--port", "70000"}, {"other"}} {
		if addr, err := serveAddr(bad); err == nil {
			t.Errorf("%v: %q, want an error", bad, addr)
		}
	}
}

// environment points the commands at a database of this test's own, not there yet, in its data folder; every other
// setting is unset.
func environment(t *testing.T) (url string) {
	t.Helper()
	for _, name := range []string{"DATA_DIR", "TZ", "INBOUND_SECRET", "RESEND_API_KEY", "MAIL_FROM", "APP_URL",
		"HUB_URL", "HUB_PUBLIC_URL", "HUB_APP_KEY"} {
		t.Setenv(name, "")
	}
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	url = "sqlite:///" + filepath.Join(dir, "jobs.db")
	t.Setenv("DATABASE_URL", url)
	// serve removes left uploads from the temporary folder: not from the one other tests write theirs to
	t.Setenv("TMPDIR", t.TempDir())
	return url
}

func TestServeRemovesLeftUploads(t *testing.T) {
	environment(t)
	left := filepath.Join(os.TempDir(), "family-jobs-upload-123")
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if err := serve(stopped, []string{"--port", freePort(t)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("the left upload is there: %v", err)
	}
}

func opened(t *testing.T, url string) *sql.DB {
	t.Helper()
	conn, err := db.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestBackupAndRestoreUseTheDatabaseOfDatabaseURL(t *testing.T) {
	url := environment(t)
	conn := opened(t, url)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := backup([]string{"-"}, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out.Bytes(), []byte("SQLite format 3\x00")) {
		t.Error("not an SQLite file")
	}
	if _, err := conn.Exec("DROP TABLE suggestions"); err != nil {
		t.Fatal(err)
	}
	if err := restore([]string{"-"}, &out); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := conn.QueryRow("SELECT count(*) FROM suggestions").Scan(&rows); err != nil {
		t.Errorf("after the restore: %v", err)
	}
	for _, bad := range [][]string{nil, {"a", "b"}} {
		if err := backup(bad, &out); err == nil {
			t.Errorf("backup %v: no error", bad)
		}
		if err := restore(bad, &out); err == nil {
			t.Errorf("restore %v: no error", bad)
		}
	}
}

// The container has no tzdata of its own to rely on: time/tzdata is linked in (main.go), so the family's zone loads
// even where ZONEINFO points nowhere.
func TestTimeZoneIsBuiltIn(t *testing.T) {
	t.Setenv("ZONEINFO", t.TempDir())
	if _, err := time.LoadLocation("Europe/Zurich"); err != nil {
		t.Fatal(err)
	}
}

// Building the app does nothing yet; starting it brings the database up.
func TestImportingTheAppTouchesNoDatabase(t *testing.T) {
	url := environment(t)
	settings, err := config.FromEnv(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	api.New(api.Deps{Settings: settings})
	wantUntouched(t, url)
}

// wantUntouched: the start never reached the database.
func wantUntouched(t *testing.T, url string) {
	t.Helper()
	if _, err := os.Stat(strings.TrimPrefix(url, "sqlite:///")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the start made the database: %v", err)
	}
}

func TestATakenPortEndsServeBeforeTheStart(t *testing.T) {
	url := environment(t)
	captureLog(t)
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	ended := make(chan error, 1)
	go func() {
		ended <- serve(t.Context(), []string{"--port", strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)})
	}()
	if err := within(t, "serve", ended); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("serve: %v, want the port in use", err)
	}
	wantUntouched(t, url)
}

func TestAWrongSettingEndsServeBeforeTheStart(t *testing.T) {
	url := environment(t)
	t.Setenv("DATABASE_URL", "postgresql://host/db")
	ended := make(chan error, 1)
	go func() { ended <- serve(t.Context(), []string{"--port", freePort(t)}) }()
	if err := within(t, "serve", ended); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("serve: %v, want an error naming DATABASE_URL", err)
	}
	wantUntouched(t, url)
}

// A database on another schema is refused at the start, naming what is wrong; and nothing is written to it.
func TestADatabaseOfAnotherSchemaEndsServe(t *testing.T) {
	url := environment(t)
	captureLog(t)
	conn := opened(t, url)
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("ALTER TABLE users ADD COLUMN pin_hash VARCHAR"); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(url, "sqlite:///")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- serve(t.Context(), []string{"--port", freePort(t)}) }()
	if err := within(t, "serve", ended); err == nil || !strings.Contains(err.Error(), "pin_hash") {
		t.Errorf("serve: %v, want an error naming pin_hash", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the refused database changed (%v)", err)
	}
}

// freePort is a port that was free a moment ago.
func freePort(t *testing.T) string {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer free.Close()
	return strconv.Itoa(free.Addr().(*net.TCPAddr).Port)
}

// started is `family-jobs serve` as the environment says, once it answers at base. stop is the stop signal; ended is
// what serve returned.
func started(t *testing.T) (base string, client *http.Client, stop func(), ended <-chan error) {
	t.Helper()
	port := freePort(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	done := make(chan error, 1)
	go func() { done <- serve(ctx, []string{"--port", port}) }()
	// Each request on a connection of its own: one opened ahead and never used would hold the stop
	client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	base = "http://127.0.0.1:" + port
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		answer, err := client.Get(base + "/health")
		if err == nil {
			answer.Body.Close()
			return base, client, stop, done
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// startedAndStopped is one start of `serve` and its stop; it answers /health in between.
func startedAndStopped(t *testing.T) {
	t.Helper()
	base, client, stop, ended := started(t)
	answer, err := client.Get(base + "/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(answer.Body)
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
		t.Errorf("health: %s %s", answer.Status, body)
	}
	stop()
	if err := within(t, "the end", ended); err != nil {
		t.Error(err)
	}
}

func TestStartCreatesTheSchema(t *testing.T) {
	url := environment(t)
	captureLog(t)
	for range 2 { // a second start changes nothing
		startedAndStopped(t)
	}
	var rows int
	if err := opened(t, url).QueryRow("SELECT count(*) FROM settings").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d settings rows, %v", rows, err)
	}
}

// main.py's three lines, with both integrations off and on; never a secret.
func TestTheStartSaysWhatIsOn(t *testing.T) {
	environment(t)
	logged := captureLog(t)
	startedAndStopped(t)
	wantInOrder(t, logged.String(),
		"Family hub: http://localhost:8086 (logins at http://localhost:8086, app key jobs)",
		"Inbound e-mail: not configured (INBOUND_SECRET empty)",
		"Reminder e-mails: not configured (RESEND_API_KEY or MAIL_FROM empty)")

	t.Setenv("HUB_URL", "http://hub:8000/")
	t.Setenv("HUB_PUBLIC_URL", "https://home.example.ch")
	t.Setenv("HUB_APP_KEY", "jobs2")
	t.Setenv("INBOUND_SECRET", "test-secret")
	t.Setenv("RESEND_API_KEY", "re_test_key")
	t.Setenv("MAIL_FROM", "jobs@example.ch")
	logged.Reset()
	startedAndStopped(t)
	wantInOrder(t, logged.String(),
		"Family hub: http://hub:8000 (logins at https://home.example.ch, app key jobs2)",
		"Inbound e-mail: configured", "Reminder e-mails: configured")
	if strings.Contains(logged.String(), "test-secret") || strings.Contains(logged.String(), "re_test_key") {
		t.Errorf("logged %q", logged)
	}
}

func wantInOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	rest := text
	for _, part := range parts {
		_, after, found := strings.Cut(rest, part)
		if !found {
			t.Errorf("logged %q, lacks %q after what came before", text, part)
			return
		}
		rest = after
	}
}

// captureLog collects what is logged through the default logger until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &out
}

// within is what comes through the channel; the test ends when nothing does.
func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: nothing after 5 seconds", what)
		panic("unreachable")
	}
}

// blocked is a step that tells when it is reached and then waits to be released, at the latest when the test ends.
type blocked struct{ entered, release chan struct{} }

func newBlocked(t *testing.T) (b blocked, release func()) {
	b = blocked{make(chan struct{}), make(chan struct{})}
	release = sync.OnceFunc(func() { close(b.release) })
	t.Cleanup(release)
	return b, release
}

func (b blocked) wait() {
	close(b.entered)
	<-b.release
}

// running is the app with this handler, serving on an address of its own. stop is the stop signal; ended is what serve
// returned.
func running(t *testing.T, conn *sql.DB, handler http.Handler, grace time.Duration) (addr string, stop func(), ended <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	a := &app{conn: conn, handler: handler}
	go func() { done <- a.serve(ctx, listener, grace) }()
	return listener.Addr().String(), cancel, done
}

// wantStopping: the app takes no more connections, but hasn't ended, and its database is still open.
func wantStopping(t *testing.T, conn *sql.DB, addr string, ended <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("still takes connections")
		}
	}
	select {
	case err := <-ended:
		t.Fatalf("ended before its work did: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := conn.Ping(); err != nil {
		t.Errorf("the database: %v", err)
	}
}

func wantEnded(t *testing.T, conn *sql.DB, ended <-chan error) {
	t.Helper()
	if err := within(t, "the end", ended); err != nil {
		t.Error(err)
	}
	if conn.Ping() == nil {
		t.Error("the database is still open")
	}
}

// A request that is running gets its answer when the app is told to stop, and the database closes after it.
func TestARunningRequestGetsItsAnswerWhenTheAppStops(t *testing.T) {
	conn := opened(t, environment(t))
	if err := db.Setup(conn); err != nil {
		t.Fatal(err)
	}
	jobs := api.New(api.Deps{DB: conn})
	request, release := newBlocked(t)
	addr, stop, ended := running(t, conn, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		request.wait()
		jobs.ServeHTTP(rw, r)
	}), 5*time.Second)
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() {
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			answer <- err.Error()
			return
		}
		answer <- r.Status + " " + string(body)
	}()
	within(t, "the request", request.entered)
	stop()
	wantStopping(t, conn, addr, ended)
	release()
	if got := within(t, "the answer", answer); !strings.HasPrefix(got, "200 OK") || !strings.Contains(got, `"ok"`) {
		t.Errorf("answered %s", got)
	}
	wantEnded(t, conn, ended)
}

// What never ends is cut off when the grace is over: the stop waits for it, but not longer.
func TestWhatNeverEndsDoesNotHoldTheStop(t *testing.T) {
	conn := opened(t, environment(t))
	logged := captureLog(t)
	entered, cutOff := make(chan struct{}), make(chan struct{})
	addr, stop, ended := running(t, conn, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(cutOff)
	}), 100*time.Millisecond)
	go func() {
		if r, err := http.Get("http://" + addr); err == nil {
			r.Body.Close()
		}
	}()
	within(t, "the request", entered)
	stop()
	wantEnded(t, conn, ended)
	within(t, "the request's end", cutOff)
	if !strings.Contains(logged.String(), "Requests") {
		t.Errorf("logged %q, want a line about the requests", logged)
	}
}

// qpdf is ended only once the requests have had their time: a dossier being built still gets its answer.
func TestWhatStillRunsIsStoppedAfterTheRequests(t *testing.T) {
	conn := opened(t, environment(t))
	request, release := newBlocked(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	a := &app{
		conn: conn, stop: func() { close(stopped) },
		handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { request.wait() }),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ended := make(chan error, 1)
	go func() { ended <- a.serve(ctx, listener, 5*time.Second) }()
	go func() {
		if r, err := http.Get("http://" + listener.Addr().String()); err == nil {
			r.Body.Close()
		}
	}()
	within(t, "the request", request.entered)
	cancel()
	select {
	case <-stopped:
		t.Error("stopped while a request was running")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	wantEnded(t, conn, ended)
	select {
	case <-stopped:
	default:
		t.Error("not stopped")
	}
}

// A stop that used up its time says nothing about work that had ended long before.
func TestWorkThatEndedIsNotWarnedAboutAfterALateStop(t *testing.T) {
	conn := opened(t, environment(t))
	logged := captureLog(t)
	ended := make(chan struct{})
	close(ended)
	// Twenty of them: a choice between two ready cases would hide the warning one time in a million
	background := slices.Repeat([]<-chan struct{}{ended}, 20)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// No time at all: the stop's context is over when the background work is looked at
	a := &app{conn: conn, handler: http.NotFoundHandler(), background: background}
	if err := a.serve(ctx, listener, 0); err != nil {
		t.Error(err)
	}
	if strings.Contains(logged.String(), "beside") {
		t.Errorf("logged %q", logged)
	}
}

// The stop waits for Shutdown to finish, up to 8 seconds in all (Docker kills at 10).
func TestTheStopIsGivenEightSeconds(t *testing.T) {
	if stopWithin != 8*time.Second {
		t.Errorf("stopWithin = %v, want 8s", stopWithin)
	}
}

// serve refuses people who were never linked to the hub (db.checkLinked), so a restore of such a backup says so at once.
func TestRestoreWarnsAboutPeopleNeverLinkedToTheHub(t *testing.T) {
	for _, test := range []struct {
		name  string
		users string
		warns bool
	}{
		{"none linked", `INSERT INTO users (name, is_admin, wants_reminders, is_active, email_from_hub, created_at)
			VALUES ('Berta Beispiel', 1, 0, 1, 0, '2026-10-01 10:00:00.000000')`, true},
		{"one linked", `INSERT INTO users (name, is_admin, wants_reminders, is_active, email_from_hub, created_at, hub_id)
			VALUES ('Berta Beispiel', 1, 0, 1, 0, '2026-10-01 10:00:00.000000', 7)`, false},
		{"nobody", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			url := environment(t)
			conn := opened(t, url)
			if err := db.Setup(conn); err != nil {
				t.Fatal(err)
			}
			if test.users != "" {
				if _, err := conn.Exec(test.users); err != nil {
					t.Fatal(err)
				}
			}
			var copied bytes.Buffer
			if err := backup([]string{"-"}, &copied); err != nil {
				t.Fatal(err)
			}
			log := captureLog(t)
			if err := restore([]string{"-"}, &copied); err != nil {
				t.Fatalf("the restore fails: %v", err)
			}
			warned := strings.Contains(log.String(), "level=WARN") &&
				strings.Contains(log.String(), "none of the database's people is linked to the family hub")
			if warned != test.warns {
				t.Errorf("warned %v, want %v; log: %s", warned, test.warns, log)
			}
		})
	}
}

// What is being sent gets the rest of the stop's time, after the requests and before the database is closed.
func TestWhatIsBeingSentIsWaitedForBeforeTheDatabaseCloses(t *testing.T) {
	conn := opened(t, environment(t))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	drained := false
	a := &app{conn: conn, handler: http.NotFoundHandler(), drain: func(stopping context.Context) {
		drained = true
		if err := stopping.Err(); err != nil {
			t.Errorf("no time left: %v", err)
		}
		if err := conn.Ping(); err != nil {
			t.Errorf("the database: %v", err)
		}
	}}
	if err := a.serve(ctx, listener, 5*time.Second); err != nil || !drained {
		t.Errorf("drained %v, %v", drained, err)
	}
}
