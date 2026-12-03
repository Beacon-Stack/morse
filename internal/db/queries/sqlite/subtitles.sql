-- name: ListSubtitlesForMedia :many
SELECT * FROM subtitles
WHERE media_item_id = ?
ORDER BY origin, language, forced, hearing_impaired, path;

-- name: CreateSubtitle :exec
INSERT INTO subtitles (
    id, media_item_id, language, forced, hearing_impaired, origin, path,
    provider, provider_subtitle_id, release_name, score, codec, text_based,
    created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateSubtitlePath :exec
UPDATE subtitles SET path = ? WHERE id = ?;

-- name: DeleteSubtitle :exec
DELETE FROM subtitles WHERE id = ?;

-- name: DeleteSubtitleByPath :exec
DELETE FROM subtitles WHERE path = ?;

-- name: DeleteEmbeddedSubtitles :exec
DELETE FROM subtitles WHERE media_item_id = ? AND origin = 'embedded';
