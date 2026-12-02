-- +goose Up

-- An image-based embedded track (PGS, VobSub) cannot be restyled and some
-- players cannot show it at all, so it does not count as "this video has
-- that language". These two columns record what kind of track a row is.
ALTER TABLE subtitles ADD COLUMN codec TEXT NOT NULL DEFAULT '';
ALTER TABLE subtitles ADD COLUMN text_based INTEGER NOT NULL DEFAULT 1;

-- +goose Down

ALTER TABLE subtitles DROP COLUMN text_based;
ALTER TABLE subtitles DROP COLUMN codec;
