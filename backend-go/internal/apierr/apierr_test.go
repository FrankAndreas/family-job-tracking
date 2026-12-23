// From the budget's backend-go, c6e67bc.
package apierr

import (
	"encoding/json"
	"errors"
	"testing"
)

// A refusal is {"detail": text}, nothing more.
func TestRefusalsAreTheText(t *testing.T) {
	err := New(403, "no_access")
	var e *Error
	if !errors.As(err, &e) || e.GetStatus() != 403 {
		t.Fatalf("%#v", err)
	}
	if body, err := json.Marshal(e); err != nil || string(body) != `{"detail":"no_access"}` {
		t.Errorf("body = %s, %v", body, err)
	}
}
