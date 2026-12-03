-- name: GetMediaItem :one
SELECT * FROM media_items WHERE id = ?;

-- name: GetMediaItemByPath :one
SELECT * FROM media_items WHERE file_path = ?;

-- name: ListMediaItems :many
SELECT * FROM media_items
ORDER BY title, season, episode, file_path
LIMIT ? OFFSET ?;

-- name: ListMediaItemsBySource :many
SELECT * FROM media_items
WHERE source_service = ?
ORDER BY title, season, episode, file_path
LIMIT ? OFFSET ?;

-- name: ListMediaItemsBySourceIDs :many
SELECT * FROM media_items
WHERE source_service = sqlc.arg(source_service)
  AND source_id IN (sqlc.slice('source_ids'))
ORDER BY title, season, episode, file_path;

-- name: ListMediaItemIDs :many
SELECT id FROM media_items ORDER BY id;

-- name: CreateMediaItem :one
INSERT INTO media_items (
    id, media_type, source_service, source_id, file_path, title, year,
    season, episode, episode_title, imdb_id, tmdb_id, tvdb_id,
    release_name, release_group, profile_id, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateMediaItem :one
UPDATE media_items SET
    media_type = ?, source_service = ?, source_id = ?, title = ?, year = ?,
    season = ?, episode = ?, episode_title = ?, imdb_id = ?, tmdb_id = ?,
    tvdb_id = ?, release_name = ?, release_group = ?, profile_id = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- name: UpdateMediaItemPath :exec
UPDATE media_items SET file_path = ?, updated_at = ? WHERE id = ?;

-- name: UpdateMediaItemProbe :exec
UPDATE media_items SET
    file_size = ?, embedded_languages = ?, last_probed_at = ?, updated_at = ?
WHERE id = ?;

-- name: UpdateMediaItemFileSize :exec
UPDATE media_items SET file_size = ? WHERE id = ?;

-- name: DeleteMediaItem :execrows
DELETE FROM media_items WHERE id = ?;
