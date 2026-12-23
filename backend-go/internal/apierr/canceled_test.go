// From the budget's backend-go, c6e67bc.
package apierr

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logged
}

// A client that went away mid-request is no error of the app
func TestAClientHangingUpIsNotLoggedAsAnError(t *testing.T) {
	logged := captureLog(t)
	newError(500, "unexpected error occurred", fmt.Errorf("applications: application 25: %w", context.Canceled))
	if strings.Contains(logged.String(), "level=ERROR") {
		t.Fatalf("log = %q", logged.String())
	}
}

// A deadline is worth seeing: a slow database or hub
func TestADeadlineIsStillLogged(t *testing.T) {
	logged := captureLog(t)
	newError(500, "unexpected error occurred", fmt.Errorf("hub: %w", context.DeadlineExceeded))
	if !strings.Contains(logged.String(), "level=ERROR") || !strings.Contains(logged.String(), "deadline") {
		t.Fatalf("log = %q", logged.String())
	}
}
