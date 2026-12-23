package api_test

// tests/test_settings.py: the two on /settings; the rest comes with the integrations and the export.

import (
	"maps"
	"testing"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apitest"
)

func TestSettingsDefaultsAndAdminUpdate(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	want := map[string]any{"followup_days": 10.0, "reminder_time": "07:00", "inbound_address": ""}
	if got := me.Get("/api/settings").Want(200).JSON(); !maps.Equal(got, want) {
		t.Errorf("defaults %v", got)
	}
	got := me.Patch("/api/settings", map[string]any{
		"followup_days": 7, "reminder_time": "18:30", "inbound_address": " Bewerbungen@Example.ch ",
	}).Want(200).JSON()
	want = map[string]any{"followup_days": 7.0, "reminder_time": "18:30", "inbound_address": "bewerbungen@example.ch"}
	if !maps.Equal(got, want) {
		t.Errorf("after the change %v", got)
	}
	// Null and left out stay; an empty address takes it away
	got = me.Patch("/api/settings", map[string]any{"followup_days": nil, "inbound_address": nil}).Want(200).JSON()
	if !maps.Equal(got, want) {
		t.Errorf("after nulls %v", got)
	}
	want["inbound_address"] = ""
	if got = me.Patch("/api/settings", map[string]any{"inbound_address": "  "}).Want(200).JSON(); !maps.Equal(got, want) {
		t.Errorf("after an empty address %v", got)
	}
}

func TestSettingsValidationAndPermissions(t *testing.T) {
	w := apitest.New(t)
	me := w.Client(w.Login(admin))
	for _, body := range []map[string]any{
		{"followup_days": 0}, {"followup_days": 366}, {"reminder_time": "25:00"}, {"reminder_time": "7:00"},
		{"inbound_address": "keine-adresse"},
	} {
		me.Patch("/api/settings", body).Want(422)
	}
	w.CreateUser("Sohn", false, nil)
	son := w.Client(w.Login("Sohn"))
	son.Get("/api/settings").Want(200)
	wantRefusal(t, son.Patch("/api/settings", map[string]any{"followup_days": 5}), 403, "admins_only")
}
