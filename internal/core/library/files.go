package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/subfile"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
	"github.com/beacon-stack/morse/internal/events"
)

// Moved records that a tracked video was renamed or moved from oldPath to
// newPath (the file is already at newPath), and renames its subtitle files
// to match so the media server keeps finding them.
//
// A subtitle is never moved over another file: when something is already
// at the new name, the old file is left where it is.
func (s *Service) Moved(ctx context.Context, oldPath, newPath string) (*Detail, error) {
	newReal, err := subfile.ResolveVideo(s.roots, newPath)
	if err != nil {
		return nil, err
	}
	formerPaths, err := subfile.FormerVideo(s.roots, oldPath)
	if err != nil {
		return nil, err
	}

	var row dbgen.MediaItem
	found := false
	for _, p := range formerPaths {
		r, err := s.q.GetMediaItemByPath(ctx, p)
		if err == nil {
			row, found = r, true
			break
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("reading media item: %w", err)
		}
	}
	if !found {
		// Repeating a move that already happened is not an error.
		if d, err := s.GetByPath(ctx, newReal); err == nil {
			return d, nil
		}
		return nil, ErrNotFound
	}
	if row.FilePath == newReal {
		return s.Get(ctx, row.ID)
	}

	subs, err := s.q.ListSubtitlesForMedia(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("reading subtitles: %w", err)
	}
	oldStem := strings.TrimSuffix(filepath.Base(row.FilePath), filepath.Ext(row.FilePath))
	newBase := strings.TrimSuffix(newReal, filepath.Ext(newReal))
	renamed := map[string]string{} // subtitle row ID -> new path
	for _, sub := range subs {
		if sub.Path == nil {
			continue
		}
		src, err := subfile.ResolveSubtitle(s.roots, *sub.Path)
		if err != nil {
			continue // gone, or no longer inside the library
		}
		name := filepath.Base(src)
		suffix, ok := strings.CutPrefix(name, oldStem)
		if !ok || !strings.HasPrefix(suffix, ".") {
			continue
		}
		dst := newBase + suffix
		if dst == src {
			continue
		}
		if err := subfile.Move(src, dst); err != nil {
			s.logger.Warn("could not move a subtitle with its video", "from", src, "to", dst, "error", err)
			continue
		}
		renamed[sub.ID] = dst
	}

	now := s.stamp()
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		// Whatever was tracked at the new path was replaced on disk.
		if other, err := q.GetMediaItemByPath(ctx, newReal); err == nil {
			if _, err := q.DeleteMediaItem(ctx, other.ID); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := q.UpdateMediaItemPath(ctx, dbgen.UpdateMediaItemPathParams{ID: row.ID, FilePath: newReal, UpdatedAt: now}); err != nil {
			return err
		}
		for id, dst := range renamed {
			if err := q.DeleteSubtitleByPath(ctx, &dst); err != nil {
				return err
			}
			if err := q.UpdateSubtitlePath(ctx, dbgen.UpdateSubtitlePathParams{ID: id, Path: &dst}); err != nil {
				return err
			}
		}
		return q.RetryFailedWantedForMedia(ctx, dbgen.RetryFailedWantedForMediaParams{
			MediaItemID: row.ID, NextSearchAt: &now, UpdatedAt: now,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("recording the move: %w", err)
	}
	// The tracks inside the file did not change; only the folder did.
	if err := s.Sync(ctx, row.ID, false); err != nil {
		return nil, err
	}
	s.publish(ctx, events.TypeMediaUpdated, row.ID, map[string]any{"file_path": newReal})
	return s.Get(ctx, row.ID)
}

// Delete stops tracking a video. With deleteFiles, the subtitle files
// Morse downloaded for it are removed too; files Morse did not write are
// never touched.
func (s *Service) Delete(ctx context.Context, id string, deleteFiles bool) error {
	d, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if deleteFiles {
		for _, sub := range d.Subtitles {
			if sub.Origin != OriginDownloaded || sub.Path == "" {
				continue
			}
			if s.removeSubtitleFile(sub.Path) {
				s.addHistory(ctx, s.q, HistoryEntry{
					MediaItemID: id, Action: ActionDeleted, Title: d.DisplayTitle(),
					Language: sub.Language, Provider: sub.Provider, ProviderSubtitleID: sub.ProviderSubtitleID,
					Detail: "Removed " + filepath.Base(sub.Path) + " with its video.",
				})
			}
		}
	}
	n, err := s.q.DeleteMediaItem(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting media item: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	s.publish(ctx, events.TypeMediaUpdated, id, map[string]any{"deleted": true})
	return nil
}

// removeSubtitleFile deletes a subtitle file named by a database row,
// after checking it is still a subtitle inside the media folders.
func (s *Service) removeSubtitleFile(path string) bool {
	real, err := subfile.ResolveSubtitle(s.roots, path)
	if err != nil {
		return false
	}
	if err := os.Remove(real); err != nil {
		s.logger.Warn("could not remove subtitle file", "path", real, "error", err)
		return false
	}
	return true
}

// ── Downloads ─────────────────────────────────────────────────────────────

// Download describes a subtitle file Morse has just written.
type Download struct {
	Path               string
	Language           language.Code
	Forced             bool
	HearingImpaired    bool
	Provider           string
	ProviderSubtitleID string
	ReleaseName        string
	Score              int // percent; 0 when unknown
	Detail             string
}

// RecordDownload notes a subtitle Morse wrote for a tracked video: the
// subtitle record, a history entry, and a wanted list without the
// language it now has.
func (s *Service) RecordDownload(ctx context.Context, id string, dl Download) error {
	row, err := s.q.GetMediaItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("reading media item: %w", err)
	}
	item := itemFromRow(row)
	prof, err := s.profiles.Effective(ctx, item.ProfileID)
	if err != nil && !errors.Is(err, profile.ErrNotFound) {
		return err
	}
	now := s.stamp()
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		if err := q.DeleteSubtitleByPath(ctx, &dl.Path); err != nil {
			return err
		}
		if err := q.CreateSubtitle(ctx, dbgen.CreateSubtitleParams{
			ID: newID(), MediaItemID: id, Language: dl.Language.String(),
			Forced: b2i(dl.Forced), HearingImpaired: b2i(dl.HearingImpaired),
			Origin: OriginDownloaded, Path: &dl.Path,
			Provider: dl.Provider, ProviderSubtitleID: dl.ProviderSubtitleID,
			ReleaseName: dl.ReleaseName, Score: int64(dl.Score), TextBased: 1, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := insertHistory(ctx, q, HistoryEntry{
			MediaItemID: id, Action: ActionDownloaded, Title: item.DisplayTitle(),
			Language: dl.Language, Provider: dl.Provider, ProviderSubtitleID: dl.ProviderSubtitleID,
			Score: dl.Score, Detail: dl.Detail,
		}, now); err != nil {
			return err
		}
		return recomputeWanted(ctx, q, id, prof, now)
	})
	if err != nil {
		return fmt.Errorf("recording the download: %w", err)
	}
	s.publish(ctx, events.TypeMediaUpdated, id, map[string]any{"file_path": item.FilePath})
	return nil
}

// RecordManualDownload is RecordDownload for a subtitle saved through the
// Search page or POST /download. A video Morse does not track is fine:
// there is nothing to record.
func (s *Service) RecordManualDownload(ctx context.Context, videoPath string, dl Download) error {
	row, err := s.q.GetMediaItemByPath(ctx, videoPath)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading media item: %w", err)
	}
	if dl.Detail == "" {
		dl.Detail = "Chosen by hand."
	}
	return s.RecordDownload(ctx, row.ID, dl)
}
