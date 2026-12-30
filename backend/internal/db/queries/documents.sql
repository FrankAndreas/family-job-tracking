-- documents_api.py's reads and writes.

-- name: AllDocuments :many
SELECT * FROM documents ORDER BY id;

-- name: DocumentByID :one
SELECT * FROM documents WHERE id = ?;

-- name: LowestPosition :one
SELECT position FROM documents WHERE category = ? ORDER BY position LIMIT 1;

-- name: InsertDocument :one
INSERT INTO documents (category, title, issued_on, note, outdated, in_dossier, position, filename, path, content_type,
    size, created_by, created_at)
VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateDocument :exec
UPDATE documents SET category = ?, title = ?, issued_on = ?, note = ?, outdated = ?, in_dossier = ?, position = ?,
    path = ?
WHERE id = ?;

-- name: SetDocumentPosition :exec
UPDATE documents SET position = ? WHERE id = ?;

-- name: SetDocumentPath :exec
UPDATE documents SET path = ? WHERE id = ?;

-- name: DeleteDocument :exec
DELETE FROM documents WHERE id = ?;
