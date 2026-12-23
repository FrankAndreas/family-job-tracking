-- suggestions.py's and suggestions_api.py's reads and writes.

-- name: SuggestionByID :one
SELECT * FROM suggestions WHERE id = ?;

-- name: SuggestionsNewestFirst :many
SELECT * FROM suggestions ORDER BY created_at DESC, id DESC;

-- name: SuggestionsByKey :many
SELECT * FROM suggestions WHERE url_key = ? ORDER BY created_at, id;

-- name: SuggestionKeys :many
SELECT url_key FROM suggestions;

-- name: ApplicationsWithPostingURL :many
SELECT * FROM applications WHERE posting_url != '' ORDER BY created_at, id;

-- name: InsertSuggestion :one
INSERT INTO suggestions (url, url_key, company, position, location, deadline, note, status, decline_reason, source,
    created_by, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateSuggestion :exec
UPDATE suggestions SET url = ?, url_key = ?, company = ?, position = ?, location = ?, deadline = ?, note = ?,
    status = ?, decline_reason = ?, application_id = ?, decided_by = ?, decided_at = ?
WHERE id = ?;

-- name: DeleteSuggestion :exec
DELETE FROM suggestions WHERE id = ?;
