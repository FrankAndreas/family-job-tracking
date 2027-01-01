-- The people (users): hub_people.py's writes, and what auth.py and users_api.py read.

-- name: UserByID :one
SELECT * FROM users WHERE id = ?;

-- name: ActiveUserByHubID :one
SELECT * FROM users WHERE hub_id = ? AND is_active = 1;

-- name: AllUsers :many
SELECT * FROM users ORDER BY id;

-- name: ActiveUsers :many
SELECT * FROM users WHERE is_active = 1 ORDER BY name;

-- name: RemovedUsers :many
SELECT * FROM users WHERE is_active = 0 ORDER BY name;

-- name: SetUserName :exec
UPDATE users SET name = ? WHERE id = ?;

-- name: UpdateUserFromHub :exec
UPDATE users SET hub_id = ?, name = ?, is_admin = ?, email = ?, email_from_hub = ?, theme = ?, is_active = 1
WHERE id = ?;

-- name: InsertUser :exec
INSERT INTO users (name, is_admin, email, wants_reminders, hub_id, is_active, email_from_hub, theme, created_at)
VALUES (?, ?, ?, 0, ?, 1, ?, ?, ?);

-- name: HideUser :exec
UPDATE users SET is_active = 0 WHERE id = ?;

-- name: UpdateUserContact :exec
UPDATE users SET email = ?, wants_reminders = ? WHERE id = ?;

-- name: DeleteUser :exec
DELETE FROM users WHERE id = ?;

-- name: ActiveUserByCalendarToken :one
SELECT id FROM users WHERE calendar_token = ? AND is_active = 1;

-- name: SetCalendarToken :exec
UPDATE users SET calendar_token = ? WHERE id = ?;
