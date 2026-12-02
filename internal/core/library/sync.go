package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/subfile"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
)

func newID() string { return uuid.NewString() }

// Sync brings a tracked video's records in line with the disk and with its
// profile: subtitle files beside the video are recorded, records of files
// that are gone are dropped, and the wanted list is recomputed.
//
// probeEmbedded also re-reads the tracks inside the video with ffprobe.
// That is slow next to reading a folder, so the queue worker skips it.
func (s *Service) Sync(ctx context.Context, id string, probeEmbedded bool) error {
	row, err := s.q.GetMediaItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reading media item: %w", err)
	}
	// A path from the database is checked like one from a request: the
	// media folders may have been reconfigured since it was stored.
	videoPath, err := subfile.ResolveVideo(s.roots, row.FilePath)
	if err != nil {
		return err
	}

	// Everything slow or outside the database happens before the
	// transaction (see the package comment).
	sidecars, err := mediaprobe.Sidecars(videoPath)
	if err != nil {
		return err
	}
	var (
		tracks []mediaprobe.Track
		probed bool
	)
	if probeEmbedded && s.prober.Available() {
		tracks, err = s.prober.Embedded(ctx, videoPath)
		if err != nil {
			// Keep what was known rather than recording "no tracks".
			s.logger.Warn("could not read embedded subtitle tracks", "path", videoPath, "error", err)
		} else {
			probed = true
		}
	}
	var size int64
	if st, err := os.Stat(videoPath); err == nil {
		size = st.Size()
	}
	prof, err := s.profiles.Effective(ctx, deref(row.ProfileID))
	if err != nil && !errors.Is(err, profile.ErrNotFound) {
		return err
	}

	now := s.stamp()
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		existing, err := q.ListSubtitlesForMedia(ctx, id)
		if err != nil {
			return err
		}
		onDisk := map[string]bool{}
		for _, sc := range sidecars {
			onDisk[sc.Path] = true
		}
		known := map[string]bool{}
		for _, r := range existing {
			if r.Path == nil {
				continue
			}
			if !onDisk[*r.Path] {
				if err := q.DeleteSubtitle(ctx, r.ID); err != nil {
					return err
				}
				continue
			}
			known[*r.Path] = true
		}
		for _, sc := range sidecars {
			if known[sc.Path] {
				continue
			}
			// The path is unique across the table; clear a stale row
			// another video may hold for it.
			if err := q.DeleteSubtitleByPath(ctx, &sc.Path); err != nil {
				return err
			}
			if err := q.CreateSubtitle(ctx, dbgen.CreateSubtitleParams{
				ID: newID(), MediaItemID: id, Language: sc.Language.String(),
				Forced: b2i(sc.Forced), HearingImpaired: b2i(sc.HearingImpaired),
				Origin: OriginExisting, Path: &sc.Path, TextBased: 1, CreatedAt: now,
			}); err != nil {
				return err
			}
		}

		if probed {
			if err := q.DeleteEmbeddedSubtitles(ctx, id); err != nil {
				return err
			}
			langs := []string{}
			seen := map[language.Code]bool{}
			for _, t := range tracks {
				if err := q.CreateSubtitle(ctx, dbgen.CreateSubtitleParams{
					ID: newID(), MediaItemID: id, Language: t.Language.String(),
					Forced: b2i(t.Forced), HearingImpaired: b2i(t.HearingImpaired),
					Origin: OriginEmbedded, Codec: t.Codec, TextBased: b2i(t.Text), CreatedAt: now,
				}); err != nil {
					return err
				}
				if t.Text && t.Language != "" && !seen[t.Language] {
					seen[t.Language] = true
					langs = append(langs, t.Language.String())
				}
			}
			encoded, err := json.Marshal(langs)
			if err != nil {
				return err
			}
			if err := q.UpdateMediaItemProbe(ctx, dbgen.UpdateMediaItemProbeParams{
				ID: id, FileSize: size, EmbeddedLanguages: string(encoded), LastProbedAt: &now, UpdatedAt: now,
			}); err != nil {
				return err
			}
		} else if size != row.FileSize {
			if err := q.UpdateMediaItemFileSize(ctx, dbgen.UpdateMediaItemFileSizeParams{ID: id, FileSize: size}); err != nil {
				return err
			}
		}
		return recomputeWanted(ctx, q, id, prof, now)
	})
	if err != nil {
		return fmt.Errorf("syncing media item: %w", err)
	}
	return nil
}

// Recompute rebuilds one video's wanted list from its records, without
// touching the disk.
func (s *Service) Recompute(ctx context.Context, id string) error {
	row, err := s.q.GetMediaItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reading media item: %w", err)
	}
	prof, err := s.profiles.Effective(ctx, deref(row.ProfileID))
	if err != nil && !errors.Is(err, profile.ErrNotFound) {
		return err
	}
	now := s.stamp()
	if err := s.tx(ctx, func(q *dbgen.Queries) error {
		return recomputeWanted(ctx, q, id, prof, now)
	}); err != nil {
		return fmt.Errorf("recomputing wanted items: %w", err)
	}
	return nil
}

// RecomputeAll rebuilds every video's wanted list. It runs after a
// language profile changes.
func (s *Service) RecomputeAll(ctx context.Context) error {
	ids, err := s.q.ListMediaItemIDs(ctx)
	if err != nil {
		return fmt.Errorf("listing media items: %w", err)
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.Recompute(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// satisfies reports whether a subtitle the video has covers a profile
// item. Hearing-impaired is a preference and is not compared; an image
// track or a subtitle of unknown language covers nothing.
func satisfies(it profile.Item, sub dbgen.Subtitle) bool {
	return sub.TextBased == 1 && sub.Language != "" &&
		it.Language.Matches(language.Code(sub.Language)) &&
		(sub.Forced == 1) == it.Forced
}

// recomputeWanted makes the wanted rows equal to "profile items the video
// has no subtitle for". Rows that are still right are left alone, so their
// attempt count and back-off survive. prof may be nil (no profile exists).
func recomputeWanted(ctx context.Context, q *dbgen.Queries, id string, prof *profile.Profile, now string) error {
	subs, err := q.ListSubtitlesForMedia(ctx, id)
	if err != nil {
		return err
	}
	type key struct {
		lang       string
		forced, hi int64
	}
	missing := map[key]bool{}
	if prof != nil {
		for _, it := range prof.Items {
			covered := false
			for _, sub := range subs {
				if satisfies(it, sub) {
					covered = true
					break
				}
			}
			if !covered {
				missing[key{it.Language.String(), b2i(it.Forced), b2i(it.HearingImpaired)}] = true
			}
		}
	}
	rows, err := q.ListWantedForMedia(ctx, id)
	if err != nil {
		return err
	}
	for _, r := range rows {
		k := key{r.Language, r.Forced, r.HearingImpaired}
		if missing[k] {
			delete(missing, k)
			continue
		}
		if err := q.DeleteWantedItem(ctx, r.ID); err != nil {
			return err
		}
	}
	for k := range missing {
		if err := q.CreateWantedItem(ctx, dbgen.CreateWantedItemParams{
			ID: newID(), MediaItemID: id, Language: k.lang, Forced: k.forced, HearingImpaired: k.hi,
			NextSearchAt: &now, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
	}
	return nil
}
