-- name: GetProviderByName :one
SELECT * FROM providers WHERE name = ?;

-- name: UpsertProviderSettings :exec
INSERT INTO providers (id, kind, name, settings, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (name) DO UPDATE SET
    settings = excluded.settings,
    updated_at = excluded.updated_at;

-- name: DeleteProvider :exec
DELETE FROM providers WHERE name = ?;
