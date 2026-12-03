-- name: CreateBlocklistEntry :exec
INSERT INTO blocklist (
    id, media_item_id, provider, provider_subtitle_id, language, reason, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (media_item_id, provider, provider_subtitle_id) DO NOTHING;

-- name: GetBlocklistEntry :one
SELECT * FROM blocklist
WHERE media_item_id = ? AND provider = ? AND provider_subtitle_id = ?;

-- name: ListBlocklist :many
SELECT b.*, m.title, m.season, m.episode, m.media_type
FROM blocklist b
JOIN media_items m ON m.id = b.media_item_id
ORDER BY b.created_at DESC, b.id
LIMIT ? OFFSET ?;

-- name: CountBlocklist :one
SELECT COUNT(*) FROM blocklist;

-- name: ListBlocklistForMedia :many
SELECT * FROM blocklist WHERE media_item_id = ?;

-- name: DeleteBlocklistEntry :execrows
DELETE FROM blocklist WHERE id = ?;
