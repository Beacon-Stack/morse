-- +goose Up

-- Conventions: IDs are UUID strings, timestamps are RFC3339 UTC strings,
-- booleans are INTEGER 0/1, languages are lower-case codes such as "en"
-- or "pt-br".

-- ── Settings ────────────────────────────────────────────────────────────────

CREATE TABLE settings (
    key        TEXT NOT NULL PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

-- ── Subtitle providers ──────────────────────────────────────────────────────

CREATE TABLE providers (
    id              TEXT    NOT NULL PRIMARY KEY,
    kind            TEXT    NOT NULL,              -- opensubtitles, podnapisi, subdl
    name            TEXT    NOT NULL UNIQUE,
    enabled         INTEGER NOT NULL DEFAULT 1,
    priority        INTEGER NOT NULL DEFAULT 25,   -- lower is tried first
    settings        TEXT    NOT NULL DEFAULT '{}', -- JSON; holds credentials
    throttled_until TEXT,                          -- no searches before this time
    last_error      TEXT,
    created_at      TEXT    NOT NULL,
    updated_at      TEXT    NOT NULL
);

-- ── Language profiles ───────────────────────────────────────────────────────

CREATE TABLE language_profiles (
    id                TEXT    NOT NULL PRIMARY KEY,
    name              TEXT    NOT NULL UNIQUE,
    is_default        INTEGER NOT NULL DEFAULT 0,
    -- JSON array of {"language","forced","hearing_impaired"}, in order of
    -- preference.
    items             TEXT    NOT NULL DEFAULT '[]',
    min_score_episode INTEGER NOT NULL DEFAULT 90, -- percent
    min_score_movie   INTEGER NOT NULL DEFAULT 70, -- percent
    upgrade_allowed   INTEGER NOT NULL DEFAULT 1,
    upgrade_days      INTEGER NOT NULL DEFAULT 7,  -- keep looking for a better match this long
    created_at        TEXT    NOT NULL,
    updated_at        TEXT    NOT NULL
);

-- At most one default profile.
CREATE UNIQUE INDEX idx_language_profiles_default
    ON language_profiles(is_default) WHERE is_default = 1;

-- ── Media items (one row per video file) ────────────────────────────────────

CREATE TABLE media_items (
    id                 TEXT    NOT NULL PRIMARY KEY,
    media_type         TEXT    NOT NULL CHECK (media_type IN ('episode', 'movie')),
    -- Which app asked for this file and its ID there ("pilot" + episode
    -- file ID, "prism" + movie file ID). Empty for manual requests.
    source_service     TEXT    NOT NULL DEFAULT '',
    source_id          TEXT    NOT NULL DEFAULT '',
    file_path          TEXT    NOT NULL UNIQUE,
    title              TEXT    NOT NULL,           -- series or movie title
    year               INTEGER,
    season             INTEGER,
    episode            INTEGER,
    episode_title      TEXT    NOT NULL DEFAULT '',
    imdb_id            TEXT    NOT NULL DEFAULT '',
    tmdb_id            TEXT    NOT NULL DEFAULT '',
    tvdb_id            TEXT    NOT NULL DEFAULT '',
    release_name       TEXT    NOT NULL DEFAULT '',
    release_group      TEXT    NOT NULL DEFAULT '',
    file_size          INTEGER NOT NULL DEFAULT 0,
    file_hash          TEXT    NOT NULL DEFAULT '', -- OpenSubtitles movie hash
    profile_id         TEXT    REFERENCES language_profiles(id) ON DELETE SET NULL,
    embedded_languages TEXT    NOT NULL DEFAULT '[]', -- JSON, from ffprobe
    last_probed_at     TEXT,
    created_at         TEXT    NOT NULL,
    updated_at         TEXT    NOT NULL
);

CREATE INDEX idx_media_items_source ON media_items(source_service, source_id);
CREATE INDEX idx_media_items_profile ON media_items(profile_id);

-- ── Subtitles a media item has ──────────────────────────────────────────────

CREATE TABLE subtitles (
    id                   TEXT    NOT NULL PRIMARY KEY,
    media_item_id        TEXT    NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    language             TEXT    NOT NULL,
    forced               INTEGER NOT NULL DEFAULT 0,
    hearing_impaired     INTEGER NOT NULL DEFAULT 0,
    -- downloaded: Morse wrote the file. existing: a sidecar file Morse
    -- found on disk. embedded: a track inside the video (path is NULL).
    origin               TEXT    NOT NULL CHECK (origin IN ('downloaded', 'existing', 'embedded')),
    path                 TEXT,
    provider             TEXT    NOT NULL DEFAULT '',
    provider_subtitle_id TEXT    NOT NULL DEFAULT '',
    release_name         TEXT    NOT NULL DEFAULT '',
    score                INTEGER NOT NULL DEFAULT 0, -- percent; 0 when unknown
    created_at           TEXT    NOT NULL
);

CREATE INDEX idx_subtitles_media_item ON subtitles(media_item_id);
CREATE UNIQUE INDEX idx_subtitles_path ON subtitles(path) WHERE path IS NOT NULL;

-- ── Wanted queue (one row per missing language per media item) ──────────────

CREATE TABLE wanted_items (
    id               TEXT    NOT NULL PRIMARY KEY,
    media_item_id    TEXT    NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    language         TEXT    NOT NULL,
    forced           INTEGER NOT NULL DEFAULT 0,
    hearing_impaired INTEGER NOT NULL DEFAULT 0,
    state            TEXT    NOT NULL DEFAULT 'wanted'
                     CHECK (state IN ('wanted', 'searching', 'failed', 'ignored')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    next_search_at   TEXT,
    last_searched_at TEXT,
    last_error       TEXT,
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL,
    UNIQUE (media_item_id, language, forced, hearing_impaired)
);

CREATE INDEX idx_wanted_items_due ON wanted_items(state, next_search_at);

-- ── History ─────────────────────────────────────────────────────────────────

CREATE TABLE history (
    id                   TEXT    NOT NULL PRIMARY KEY,
    -- Kept when the media item is deleted, so the log stays complete.
    media_item_id        TEXT    REFERENCES media_items(id) ON DELETE SET NULL,
    action               TEXT    NOT NULL, -- downloaded, upgraded, failed, deleted, blocklisted
    title                TEXT    NOT NULL DEFAULT '', -- display title at the time
    language             TEXT    NOT NULL DEFAULT '',
    provider             TEXT    NOT NULL DEFAULT '',
    provider_subtitle_id TEXT    NOT NULL DEFAULT '',
    score                INTEGER NOT NULL DEFAULT 0,
    detail               TEXT    NOT NULL DEFAULT '',
    created_at           TEXT    NOT NULL
);

CREATE INDEX idx_history_created ON history(created_at DESC);
CREATE INDEX idx_history_media_item ON history(media_item_id);

-- ── Blocklist (subtitles never to pick again for a media item) ──────────────

CREATE TABLE blocklist (
    id                   TEXT NOT NULL PRIMARY KEY,
    media_item_id        TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    provider             TEXT NOT NULL,
    provider_subtitle_id TEXT NOT NULL,
    language             TEXT NOT NULL DEFAULT '',
    reason               TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL,
    UNIQUE (media_item_id, provider, provider_subtitle_id)
);

-- +goose Down

DROP TABLE blocklist;
DROP TABLE history;
DROP TABLE wanted_items;
DROP TABLE subtitles;
DROP TABLE media_items;
DROP TABLE language_profiles;
DROP TABLE providers;
DROP TABLE settings;
