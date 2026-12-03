-- name: ListLanguageProfiles :many
SELECT * FROM language_profiles ORDER BY name;

-- name: GetLanguageProfile :one
SELECT * FROM language_profiles WHERE id = ?;

-- name: GetDefaultLanguageProfile :one
SELECT * FROM language_profiles WHERE is_default = 1;

-- name: CountLanguageProfiles :one
SELECT COUNT(*) FROM language_profiles;

-- name: CreateLanguageProfile :one
INSERT INTO language_profiles (
    id, name, is_default, items, min_score_episode, min_score_movie,
    upgrade_allowed, upgrade_days, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: UpdateLanguageProfile :one
UPDATE language_profiles SET
    name = ?, is_default = ?, items = ?, min_score_episode = ?,
    min_score_movie = ?, upgrade_allowed = ?, upgrade_days = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: ClearDefaultLanguageProfile :exec
UPDATE language_profiles SET is_default = 0 WHERE is_default = 1;

-- name: DeleteLanguageProfile :execrows
DELETE FROM language_profiles WHERE id = ?;
