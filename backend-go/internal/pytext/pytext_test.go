// From the budget's backend-go, c6e67bc.
package pytext_test

import (
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

func TestStripCasefoldLenCutAsPython(t *testing.T) {
	if got := pytext.Strip("\x1f\u00a0 Lena \x1c\n"); got != "Lena" {
		t.Errorf("Strip = %q", got)
	}
	if got := pytext.Casefold("Straße"); got != "strasse" {
		t.Errorf("Casefold = %q", got)
	}
	if got := pytext.Len("Grüße"); got != 5 {
		t.Errorf("Len = %d", got)
	}
	if got := pytext.Cut("Grüße", 3); got != "Grü" {
		t.Errorf("Cut = %q", got)
	}
	if got := pytext.Cut("ab", 5); got != "ab" {
		t.Errorf("Cut beyond the end = %q", got)
	}
}
