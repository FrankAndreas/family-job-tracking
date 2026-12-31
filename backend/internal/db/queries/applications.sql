-- applications_api.py's reads and writes. Lists are read in id order, as SQLite gives Python's queries without one.

-- name: ApplicationByID :one
SELECT * FROM applications WHERE id = ?;

-- name: AllApplications :many
SELECT * FROM applications ORDER BY id;

-- name: MailTagTaken :one
SELECT count(*) FROM applications WHERE mail_tag = ?;

-- name: InsertApplication :one
INSERT INTO applications (company, position, location, contact_name, contact_email, contact_phone, posting_url,
    channel, notes, mail_tag, archived, created_at, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
RETURNING *;

-- name: UpdateApplication :exec
UPDATE applications SET company = ?, position = ?, location = ?, contact_name = ?, contact_email = ?,
    contact_phone = ?, posting_url = ?, channel = ?, notes = ?, archived = ?, snoozed_until = ?
WHERE id = ?;

-- name: DeleteApplication :exec
DELETE FROM applications WHERE id = ?;

-- name: AllEvents :many
SELECT * FROM events ORDER BY id;

-- name: EventsOfApplication :many
SELECT * FROM events WHERE application_id = ? ORDER BY id;

-- name: EventByID :one
SELECT * FROM events WHERE id = ?;

-- name: InsertEvent :one
INSERT INTO events (application_id, occurred_at, type, note, created_by, created_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateEvent :exec
UPDATE events SET type = ?, occurred_at = ?, note = ? WHERE id = ?;

-- name: DeleteEvent :exec
DELETE FROM events WHERE id = ?;

-- name: AttachmentByID :one
SELECT * FROM attachments WHERE id = ?;

-- name: AttachmentsOfEvent :many
SELECT * FROM attachments WHERE event_id = ? ORDER BY id;

-- name: AttachmentsOfEmail :many
SELECT * FROM attachments WHERE email_id = ? ORDER BY id;

-- name: InsertAttachment :one
INSERT INTO attachments (event_id, filename, path, content_type, size, created_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: DeleteAttachment :exec
DELETE FROM attachments WHERE id = ?;

-- name: EmailByID :one
SELECT * FROM emails WHERE id = ?;

-- name: EmailsOfApplication :many
SELECT * FROM emails WHERE application_id = ? ORDER BY id;

-- name: CountInboxEmails :one
SELECT count(*) FROM emails WHERE application_id IS NULL AND dismissed = 0;

-- name: CountOpenSuggestions :one
SELECT count(*) FROM suggestions WHERE status = 'open';
