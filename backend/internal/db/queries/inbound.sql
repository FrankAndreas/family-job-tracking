-- inbound.py's and inbox_api.py's reads and writes. Lists are read in id order, as SQLite gives Python's queries
-- without one. The senders' domains are compared in Go, not with LIKE.

-- name: CountEmailsByMessageID :one
SELECT count(*) FROM emails WHERE message_id = ?;

-- name: ActiveUserByEmail :one
SELECT * FROM users WHERE email = ? AND is_active = 1 ORDER BY id LIMIT 1;

-- name: UserEmails :many
SELECT email FROM users WHERE email IS NOT NULL ORDER BY id;

-- name: ActiveApplications :many
SELECT * FROM applications WHERE archived = 0 ORDER BY id;

-- name: MailSenders :many
SELECT application_id, from_addr FROM emails WHERE application_id IS NOT NULL ORDER BY id;

-- name: SetInbound :exec
UPDATE settings SET last_inbound_at = ?, last_inbound_error = ? WHERE id = 1;

-- name: InsertEmail :one
INSERT INTO emails (message_id, from_addr, to_addrs, subject, body_text, received_at, raw_path, application_id,
    parse_error, dismissed, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)
RETURNING id;

-- name: InsertEmailAttachment :exec
INSERT INTO attachments (email_id, filename, path, content_type, size, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: InsertMailEvent :exec
INSERT INTO events (application_id, occurred_at, type, note, email_id, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: SetEmailPlace :exec
UPDATE emails SET application_id = ?, raw_path = ? WHERE id = ?;

-- name: SetEmailRawPath :exec
UPDATE emails SET raw_path = ? WHERE id = ?;

-- name: SetAttachmentPath :exec
UPDATE attachments SET path = ? WHERE id = ?;

-- name: InboxEmails :many
SELECT * FROM emails WHERE application_id IS NULL AND dismissed = 0 ORDER BY received_at DESC, id;

-- name: DismissEmail :exec
UPDATE emails SET dismissed = 1 WHERE id = ?;
