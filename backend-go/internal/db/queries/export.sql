-- export.py's reads for the readable files; the raw tables are read by internal/export itself, column by column.

-- name: AllSuggestions :many
SELECT * FROM suggestions ORDER BY created_at, id;

-- name: AllEmails :many
SELECT * FROM emails ORDER BY id;

-- name: AllAttachments :many
SELECT * FROM attachments ORDER BY id;
