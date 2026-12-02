-- name: GetWantedItem :one
SELECT * FROM wanted_items WHERE id = ?;

-- name: ListWantedForMedia :many
SELECT * FROM wanted_items
WHERE media_item_id = ?
ORDER BY language, forced, hearing_impaired;

-- name: ListWanted :many
SELECT w.*, m.media_type, m.title, m.season, m.episode, m.file_path
FROM wanted_items w
JOIN media_items m ON m.id = w.media_item_id
ORDER BY w.created_at DESC, w.id
LIMIT ? OFFSET ?;

-- name: CountWanted :one
SELECT COUNT(*) FROM wanted_items;

-- name: CreateWantedItem :exec
INSERT INTO wanted_items (
    id, media_item_id, language, forced, hearing_impaired, state,
    next_search_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, 'wanted', ?, ?, ?)
ON CONFLICT (media_item_id, language, forced, hearing_impaired) DO NOTHING;

-- name: DeleteWantedItem :exec
DELETE FROM wanted_items WHERE id = ?;

-- name: ListDueWantedMedia :many
-- Media items with at least one search due, the longest-waiting first.
SELECT media_item_id, CAST(MIN(next_search_at) AS TEXT) AS due_at
FROM wanted_items
WHERE state = 'wanted' AND next_search_at <= ?
GROUP BY media_item_id
ORDER BY due_at
LIMIT ?;

-- name: UpdateWantedSearch :exec
UPDATE wanted_items SET
    state = ?, attempts = ?, next_search_at = ?, last_searched_at = ?,
    last_error = ?, updated_at = ?
WHERE id = ?;

-- name: SetWantedState :exec
UPDATE wanted_items SET state = ?, updated_at = ? WHERE id = ?;

-- name: SetWantedDue :exec
UPDATE wanted_items SET state = 'wanted', next_search_at = ?, updated_at = ? WHERE id = ?;

-- name: RetryFailedWantedForMedia :exec
-- A moved or re-requested file is searched again when its rows had failed
-- because the file could not be found. Rows that are merely waiting keep
-- their back-off, so a caller repeating a request does not hammer providers.
UPDATE wanted_items SET state = 'wanted', next_search_at = ?, updated_at = ?
WHERE media_item_id = ? AND state = 'failed';

-- name: ResetSearchingWanted :exec
-- Rows left in 'searching' by a crash or restart go back in the queue.
UPDATE wanted_items SET state = 'wanted', updated_at = ? WHERE state = 'searching';
