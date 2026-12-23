// From the budget's backend-go, c6e67bc.

package api_test

import (
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

// Python takes only a property's own name, ignores every other key, and takes only what is said to be JSON.
func TestOnlyKnownKeysOfAJSONBodyCount(t *testing.T) {
	w := apitest.New(t)
	client := w.Client(w.Login(apitest.Admin))
	found := client.Patch("/api/me", apitest.Raw(`{"Email":"a@example.ch","WANTS_REMINDERS":true,"other":1}`)).
		Want(200).JSON()
	if found["email"] != nil || found["wants_reminders"] != false {
		t.Errorf("%v", found)
	}
	client.Patch("/api/me", apitest.Raw(`{"email":"a@example.ch"}`),
		apitest.Headers{"Content-Type": "text/plain"}).Want(422)
}
