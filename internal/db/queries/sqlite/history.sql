-- name: CreateHistory :exec
INSERT INTO history (
    id, media_item_id, action, title, language, provider,
    provider_subtitle_id, score, detail, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListHistory :many
SELECT * FROM history ORDER BY created_at DESC, id LIMIT ? OFFSET ?;

-- name: ListHistoryForMedia :many
SELECT * FROM history WHERE media_item_id = ?
ORDER BY created_at DESC, id LIMIT ? OFFSET ?;

-- name: CountHistory :one
SELECT COUNT(*) FROM history;

-- name: CountHistoryForMedia :one
SELECT COUNT(*) FROM history WHERE media_item_id = ?;
