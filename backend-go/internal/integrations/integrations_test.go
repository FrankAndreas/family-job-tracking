package integrations_test

// integrations.status as Python answers it, under different settings, people and bookkeeping.

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/config"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/integrations"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

func TestStatusIsPythons(t *testing.T) {
	var table struct {
		Now    []string
		Worlds []struct {
			State string
			World []string
		}
		Cases []struct {
			State  string
			Env    map[string]string
			Status any
		}
	}
	raw, err := os.ReadFile("testdata/status.json")
	if err == nil {
		err = json.Unmarshal(raw, &table)
	}
	if err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse("2006-01-02T15:04:05.999999", table.Now[0])
	if err != nil {
		t.Fatal(err)
	}
	worlds := map[string]*apitest.World{}
	for _, state := range table.Worlds {
		w := apitest.New(t)
		// The start makes the settings row, which the statements bring themselves
		w.Exec("DELETE FROM settings")
		for _, statement := range state.World {
			w.Exec(statement)
		}
		worlds[state.State] = w
	}
	for i, c := range table.Cases {
		w := worlds[c.State]
		settings, err := config.FromEnv(func(name string) (string, bool) {
			value, ok := c.Env[name]
			return value, ok
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := pytext.Strip(c.Env["MAIL_FROM"]); settings.MailFrom != want {
			t.Fatal(settings.MailFrom)
		}
		var found integrations.Status
		err = db.InTx(t.Context(), w.DB, func(tx *q.Queries) (err error) {
			found, err = integrations.Read(t.Context(), tx, settings, now)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(found)
		var got any
		if err == nil {
			err = json.Unmarshal(encoded, &got)
		}
		if err != nil || !reflect.DeepEqual(got, c.Status) {
			want, _ := json.Marshal(c.Status)
			t.Errorf("case %d (%s, %v):\n%s\nwant\n%s", i, c.State, c.Env, encoded, want)
		}
	}
}
