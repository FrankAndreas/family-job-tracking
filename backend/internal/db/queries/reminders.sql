-- reminders.py's reads and writes. The run stores only the reminder's own columns, so that settings somebody saves
-- while a mail is sent stay as saved.

-- name: ReminderRecipients :many
SELECT id, name, email, last_reminder_sent_at FROM users
WHERE wants_reminders = 1 AND email IS NOT NULL AND is_active = 1 ORDER BY name;

-- name: OpenSuggestions :many
SELECT * FROM suggestions WHERE status = 'open' ORDER BY created_at, id;

-- name: SetReminderDate :exec
UPDATE settings SET last_reminder_date = ? WHERE id = 1;

-- name: SetReminderSent :exec
UPDATE settings SET last_reminder_date = ?, last_reminder_attempt_at = ?, last_reminder_sent_at = ?,
    last_reminder_error = NULL
WHERE id = 1;

-- name: SetUserReminderSent :exec
UPDATE users SET last_reminder_sent_at = ? WHERE id = ?;

-- name: SetTestReminderSent :exec
UPDATE settings SET last_reminder_attempt_at = ?, last_reminder_error = NULL WHERE id = 1;

-- name: SetReminderFailed :exec
UPDATE settings SET last_reminder_attempt_at = ?, last_reminder_error = ? WHERE id = 1;
