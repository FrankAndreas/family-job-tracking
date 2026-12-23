// Command family-jobs is the family job tracking's backend: serve (default; --port for another port than 8000),
// healthcheck, backup <path|-> and restore <path|-> (a consistent copy of the database and back, for the update script).
//
// From the budget's backend-go, c6e67bc.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the family's time zone, also where the system has none

	"github.com/frankandreas/family-job-tracking/backend-go/internal/api"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/reminders"
)

func main() {
	cmd, args := "serve", []string{}
	if len(os.Args) > 1 {
		cmd, args = os.Args[1], os.Args[2:]
	}
	var err error
	switch cmd {
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = serve(ctx, args)
	case "healthcheck":
		err = healthcheck()
	case "backup":
		err = backup(args, os.Stdout)
	case "restore":
		err = restore(args, os.Stdin)
	default:
		err = fmt.Errorf("unknown command %q (serve, healthcheck, backup, restore)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "family-jobs:", err)
		os.Exit(1)
	}
}

// serve runs the backend until ctx ends (the stop signal).
func serve(ctx context.Context, args []string) error {
	addr, err := serveAddr(args)
	if err != nil {
		return err
	}
	settings, err := config.FromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	// Before the database is touched: a start that can't serve leaves it alone
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close() // for a start that fails; app.serve closes it itself
	// Only now: with the port taken, another instance could be writing one
	api.RemoveLeftUploads()
	api.RemoveLeftExports()
	dossiers := api.NewDossier(settings)
	if err := dossiers.Fresh(); err != nil {
		return err
	}
	conn, err := db.Open(settings.DatabaseURL)
	if err != nil {
		return err
	}
	defer conn.Close() // for a start that fails; app.serve closes it itself
	if err := db.Setup(conn); err != nil {
		return err
	}
	client := api.NewHubClient()
	settings.LogSummary(client)
	remind := &reminders.Service{DB: conn, Settings: settings}
	a := &app{
		conn:    conn,
		handler: api.New(api.Deps{DB: conn, Settings: settings, Hub: client, Dossier: dossiers, Reminders: remind}),
		// A qpdf that still runs ends with the app
		stop: dossiers.Runner.Stop,
		// A mail on its way gets the rest of the stop's time, and its result is stored
		drain: remind.Shutdown,
	}
	if settings.RemindersConfigured() {
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			remind.Loop(ctx)
		}()
		a.background = append(a.background, ended)
	}
	return a.serve(ctx, listener, stopWithin)
}

// stopWithin is how long stopping may take in all: Docker kills the app 10 seconds after the stop signal.
const stopWithin = 8 * time.Second

// app is the running backend: the handler, and the database it uses.
type app struct {
	conn    *sql.DB
	handler http.Handler
	// background is closed by each work beside the requests when it has ended; the database waits for them
	background []<-chan struct{}
	// stop ends what still runs once the requests have had their time (nil: nothing)
	stop func()
	// drain lets what is being sent finish until its context ends, then cancels it (nil: nothing)
	drain func(context.Context)
}

// serve answers the listener's requests until ctx ends. Then it takes no more and lets those running finish, up to
// grace, waits for the work beside them, and closes the database last.
func (a *app) serve(ctx context.Context, listener net.Listener, grace time.Duration) error {
	srv := &http.Server{Handler: a.handler, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	var failed error
	select {
	case failed = <-served:
	case <-ctx.Done():
	}
	stopping, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// Shutdown returns when the running requests are done, or when stopping ends
	if err := srv.Shutdown(stopping); err != nil {
		slog.Warn("Requests were still running at the stop and are cut off", "error", err)
		srv.Close()
	}
	if a.stop != nil {
		a.stop()
	}
	if a.drain != nil {
		a.drain(stopping)
	}
	// Only after the stop: when the server failed, ctx goes on, and closing the database ends the work
	if ctx.Err() != nil {
		for _, ended := range a.background {
			// Looked at first: once the stop's time is used up, both cases below would be ready
			select {
			case <-ended:
				continue
			default:
			}
			select {
			case <-ended:
			case <-stopping.Done():
				slog.Warn("Work beside the requests was still running at the stop")
			}
		}
	}
	if errors.Is(failed, http.ErrServerClosed) {
		failed = nil
	}
	return errors.Join(failed, a.conn.Close())
}

// backup writes a consistent copy of the database to the path given, or to out for "-" (the update script's backup).
func backup(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: family-jobs backup <path|->")
	}
	return db.Backup(config.DatabaseURL(os.LookupEnv), args[0], out)
}

// restore puts a backup back, from the path given or from in for "-"; the server must be stopped.
func restore(args []string, in io.Reader) error {
	if len(args) != 1 {
		return errors.New("usage: family-jobs restore <path|->")
	}
	return db.Restore(config.DatabaseURL(os.LookupEnv), args[0], in)
}

// serveAddr reads serve's options: the port, 8000 unless --port says otherwise (the browser tests run it on another).
func serveAddr(args []string) (string, error) {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	port := flags.Int("port", 8000, "the port to listen on")
	if err := flags.Parse(args); err != nil {
		return "", err
	}
	if flags.NArg() > 0 {
		return "", fmt.Errorf("serve takes no arguments, only --port")
	}
	if *port < 1 || *port > 65535 {
		return "", fmt.Errorf("--port %d is no port", *port)
	}
	return fmt.Sprintf(":%d", *port), nil
}

// healthcheck exits 0 when the running server answers /health (for the compose healthcheck).
func healthcheck() error {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://localhost:8000/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health answered %s", resp.Status)
	}
	return nil
}
