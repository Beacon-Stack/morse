package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
	"github.com/beacon-stack/morse/internal/events"
)

// ── History ───────────────────────────────────────────────────────────────

// HistoryEntry is one line of the log of what Morse did.
type HistoryEntry struct {
	ID string
	// MediaItemID is empty once the video is no longer tracked.
	MediaItemID        string
	Action             string
	Title              string
	Language           language.Code
	Provider           string
	ProviderSubtitleID string
	Score              int
	Detail             string
	CreatedAt          string
}

func insertHistory(ctx context.Context, q *dbgen.Queries, e HistoryEntry, now string) error {
	return q.CreateHistory(ctx, dbgen.CreateHistoryParams{
		ID: newID(), MediaItemID: nullString(e.MediaItemID), Action: e.Action, Title: e.Title,
		Language: e.Language.String(), Provider: e.Provider, ProviderSubtitleID: e.ProviderSubtitleID,
		Score: int64(e.Score), Detail: e.Detail, CreatedAt: now,
	})
}

// addHistory writes a history entry outside a transaction. The log is not
// worth failing an operation for, so an error is only logged.
func (s *Service) addHistory(ctx context.Context, q *dbgen.Queries, e HistoryEntry) {
	if err := insertHistory(ctx, q, e, s.stamp()); err != nil {
		s.logger.Warn("could not write history entry", "action", e.Action, "error", err)
	}
}

// AddHistory appends to the log.
func (s *Service) AddHistory(ctx context.Context, e HistoryEntry) {
	s.addHistory(ctx, s.q, e)
}

// History returns the log, newest first, and the total number of entries.
// mediaID, when set, limits it to one video.
func (s *Service) History(ctx context.Context, mediaID string, limit, offset int) ([]HistoryEntry, int, error) {
	var (
		rows  []dbgen.History
		total int64
		err   error
	)
	if mediaID != "" {
		rows, err = s.q.ListHistoryForMedia(ctx, dbgen.ListHistoryForMediaParams{MediaItemID: &mediaID, Limit: int64(limit), Offset: int64(offset)})
		if err == nil {
			total, err = s.q.CountHistoryForMedia(ctx, &mediaID)
		}
	} else {
		rows, err = s.q.ListHistory(ctx, dbgen.ListHistoryParams{Limit: int64(limit), Offset: int64(offset)})
		if err == nil {
			total, err = s.q.CountHistory(ctx)
		}
	}
	if err != nil {
		return nil, 0, fmt.Errorf("reading history: %w", err)
	}
	out := make([]HistoryEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, HistoryEntry{
			ID: r.ID, MediaItemID: deref(r.MediaItemID), Action: r.Action, Title: r.Title,
			Language: language.Code(r.Language), Provider: r.Provider, ProviderSubtitleID: r.ProviderSubtitleID,
			Score: int(r.Score), Detail: r.Detail, CreatedAt: r.CreatedAt,
		})
	}
	return out, int(total), nil
}

// ── Blocklist ─────────────────────────────────────────────────────────────

// BlockEntry is a subtitle Morse must not pick again for one video.
type BlockEntry struct {
	ID                 string
	MediaItemID        string
	Title              string // display title of the video
	Provider           string
	ProviderSubtitleID string
	Language           language.Code
	Reason             string
	CreatedAt          string
}

// Block adds a provider's subtitle to a video's blocklist. If that
// subtitle is the one Morse downloaded for the video, the file is removed
// and the language goes back on the wanted list, to be searched again
// straight away.
func (s *Service) Block(ctx context.Context, mediaID, providerName, subtitleID, reason string) (*Detail, error) {
	if providerName == "" || !provider.ValidID(subtitleID) {
		return nil, fmt.Errorf("%w: a provider and one of its subtitle ids are required", ErrInvalid)
	}
	d, err := s.Get(ctx, mediaID)
	if err != nil {
		return nil, err
	}
	var lang language.Code
	var removed []string
	for _, sub := range d.Subtitles {
		if sub.Origin != OriginDownloaded || sub.Provider != providerName || sub.ProviderSubtitleID != subtitleID {
			continue
		}
		lang = sub.Language
		s.removeSubtitleFile(sub.Path)
		removed = append(removed, sub.ID)
	}
	now := s.stamp()
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		for _, id := range removed {
			if err := q.DeleteSubtitle(ctx, id); err != nil {
				return err
			}
		}
		if err := q.CreateBlocklistEntry(ctx, dbgen.CreateBlocklistEntryParams{
			ID: newID(), MediaItemID: mediaID, Provider: providerName, ProviderSubtitleID: subtitleID,
			Language: lang.String(), Reason: reason, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := insertHistory(ctx, q, HistoryEntry{
			MediaItemID: mediaID, Action: ActionBlocklisted, Title: d.DisplayTitle(), Language: lang,
			Provider: providerName, ProviderSubtitleID: subtitleID, Detail: reason,
		}, now); err != nil {
			return err
		}
		return recomputeWanted(ctx, q, mediaID, d.Profile, now)
	})
	if err != nil {
		return nil, fmt.Errorf("blocklisting subtitle: %w", err)
	}
	s.publish(ctx, events.TypeMediaUpdated, mediaID, map[string]any{"file_path": d.FilePath})
	return s.Get(ctx, mediaID)
}

// Blocked returns the blocklisted subtitles of one video as a set keyed by
// BlockKey.
func (s *Service) Blocked(ctx context.Context, mediaID string) (map[string]bool, error) {
	rows, err := s.q.ListBlocklistForMedia(ctx, mediaID)
	if err != nil {
		return nil, fmt.Errorf("reading blocklist: %w", err)
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[BlockKey(r.Provider, r.ProviderSubtitleID)] = true
	}
	return out, nil
}

// BlockKey is the key Blocked uses for a provider's subtitle.
func BlockKey(providerName, subtitleID string) string { return providerName + "\x00" + subtitleID }

// Blocklist returns blocklist entries, newest first, and their total.
func (s *Service) Blocklist(ctx context.Context, limit, offset int) ([]BlockEntry, int, error) {
	rows, err := s.q.ListBlocklist(ctx, dbgen.ListBlocklistParams{Limit: int64(limit), Offset: int64(offset)})
	if err != nil {
		return nil, 0, fmt.Errorf("reading blocklist: %w", err)
	}
	total, err := s.q.CountBlocklist(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("reading blocklist: %w", err)
	}
	out := make([]BlockEntry, 0, len(rows))
	for _, r := range rows {
		item := Item{MediaType: provider.MediaType(r.MediaType), Title: r.Title, Season: int(deref(r.Season)), Episode: int(deref(r.Episode))}
		out = append(out, BlockEntry{
			ID: r.ID, MediaItemID: r.MediaItemID, Title: item.DisplayTitle(),
			Provider: r.Provider, ProviderSubtitleID: r.ProviderSubtitleID,
			Language: language.Code(r.Language), Reason: r.Reason, CreatedAt: r.CreatedAt,
		})
	}
	return out, int(total), nil
}

// Unblock removes a blocklist entry, so the subtitle may be picked again.
func (s *Service) Unblock(ctx context.Context, id string) error {
	n, err := s.q.DeleteBlocklistEntry(ctx, id)
	if err != nil {
		return fmt.Errorf("removing blocklist entry: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ── Wanted queue ──────────────────────────────────────────────────────────

// WantedEntry is a wanted item with the video it belongs to, for lists.
type WantedEntry struct {
	Wanted
	Title    string // display title of the video
	FileName string
}

// WantedList returns the queue, newest first, and its total size.
func (s *Service) WantedList(ctx context.Context, limit, offset int) ([]WantedEntry, int, error) {
	rows, err := s.q.ListWanted(ctx, dbgen.ListWantedParams{Limit: int64(limit), Offset: int64(offset)})
	if err != nil {
		return nil, 0, fmt.Errorf("reading the wanted queue: %w", err)
	}
	total, err := s.q.CountWanted(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the wanted queue: %w", err)
	}
	out := make([]WantedEntry, 0, len(rows))
	for _, r := range rows {
		item := Item{MediaType: provider.MediaType(r.MediaType), Title: r.Title, Season: int(deref(r.Season)), Episode: int(deref(r.Episode))}
		out = append(out, WantedEntry{
			Wanted: wantedFromRow(dbgen.WantedItem{
				ID: r.ID, MediaItemID: r.MediaItemID, Language: r.Language, Forced: r.Forced,
				HearingImpaired: r.HearingImpaired, State: r.State, Attempts: r.Attempts,
				NextSearchAt: r.NextSearchAt, LastSearchedAt: r.LastSearchedAt, LastError: r.LastError,
				CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			}),
			Title: item.DisplayTitle(), FileName: filepath.Base(r.FilePath),
		})
	}
	return out, int(total), nil
}

// SearchNow puts a wanted item at the front of the queue, whatever its
// back-off or state, and returns it. The caller wakes the worker.
func (s *Service) SearchNow(ctx context.Context, id string) (*Wanted, error) {
	now := s.stamp()
	if err := s.q.SetWantedDue(ctx, dbgen.SetWantedDueParams{ID: id, NextSearchAt: &now, UpdatedAt: now}); err != nil {
		return nil, fmt.Errorf("queueing the search: %w", err)
	}
	row, err := s.q.GetWantedItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading wanted item: %w", err)
	}
	w := wantedFromRow(row)
	return &w, nil
}

// DueMedia returns the IDs of up to limit videos with a search due, the
// longest-waiting first.
func (s *Service) DueMedia(ctx context.Context, limit int) ([]string, error) {
	now := s.stamp()
	rows, err := s.q.ListDueWantedMedia(ctx, dbgen.ListDueWantedMediaParams{NextSearchAt: &now, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("reading the wanted queue: %w", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.MediaItemID)
	}
	return out, nil
}

// SearchOutcome is what the worker records on a wanted item after a
// search that did not end in a download.
type SearchOutcome struct {
	State        string
	Attempts     int
	NextSearchAt string
	Error        string
}

// MarkSearching flags a wanted item as being searched.
func (s *Service) MarkSearching(ctx context.Context, id string) error {
	return s.q.SetWantedState(ctx, dbgen.SetWantedStateParams{ID: id, State: StateSearching, UpdatedAt: s.stamp()})
}

// FinishSearch records how a search for a wanted item ended.
func (s *Service) FinishSearch(ctx context.Context, id string, o SearchOutcome) error {
	now := s.stamp()
	return s.q.UpdateWantedSearch(ctx, dbgen.UpdateWantedSearchParams{
		ID: id, State: o.State, Attempts: int64(o.Attempts), NextSearchAt: nullString(o.NextSearchAt),
		LastSearchedAt: &now, LastError: nullString(o.Error), UpdatedAt: now,
	})
}

// ResetSearching returns items a crash or restart left in "searching" to
// the queue. Call it once at startup, before the worker runs.
func (s *Service) ResetSearching(ctx context.Context) error {
	return s.q.ResetSearchingWanted(ctx, s.stamp())
}
