-- The single settings row, with models.Settings' defaults (settings_store.get_settings).

-- name: EnsureSettings :exec
INSERT INTO settings (id, followup_days, reminder_time, inbound_address) VALUES (1, 10, '07:00', '')
ON CONFLICT (id) DO NOTHING;

-- name: GetSettings :one
SELECT * FROM settings WHERE id = 1;
