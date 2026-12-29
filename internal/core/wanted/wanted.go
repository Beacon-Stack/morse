// Package wanted runs the queue of missing subtitles: for every language a
// tracked video still wants, it searches the providers, downloads the best
// match that clears the profile's threshold, and otherwise tries again
// later, less and less often.
//
// The worker never replaces a subtitle file. It only writes a name that is
// free; anything already beside the video is the person's file.
package wanted

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/release"
	"github.com/beacon-stack/morse/internal/core/scoring"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/core/subfile"
	"github.com/beacon-stack/morse/internal/events"
)

const (
	// tickInterval is how often the queue is checked when nothing wakes
	// the worker sooner.
	tickInterval = time.Minute
	// batchSize is how many videos one pass takes from the queue.
	batchSize = 25
	// searchTimeout bounds one search across all providers.
	searchTimeout = 60 * time.Second
	// maxDownloadTries is how many candidates are tried for one language
	// before giving up until the next search.
	maxDownloadTries = 3
	// unavailableRetry is how soon to look again when no provider could
	// be asked at all (errors, rate limits).
	unavailableRetry = 15 * time.Minute
)

// backoffSteps are the waits after the first, second, ... search that
// found nothing. Subtitles for a new release usually appear within hours
// or days, so the queue looks often at first and then settles to weekly.
var backoffSteps = []time.Duration{
	time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
	24 * time.Hour, 3 * 24 * time.Hour,
}

// weekly is the wait once backoffSteps is used up.
const weekly = 7 * 24 * time.Hour

// Backoff is how long to wait before the next search after attempts
// searches have found nothing.
func Backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > len(backoffSteps) {
		return weekly
	}
	return backoffSteps[attempts-1]
}

// Worker processes the wanted queue.
type Worker struct {
	lib    *library.Service
	search *search.Service
	bus    *events.Bus
	logger *slog.Logger
	now    func() time.Time

	metrics *workerMetrics

	wake      chan struct{}
	recompute atomic.Bool
}

// New returns a Worker. bus may be nil.
func New(lib *library.Service, searchSvc *search.Service, bus *events.Bus, logger *slog.Logger) *Worker {
	return &Worker{
		lib: lib, search: searchSvc, bus: bus, logger: logger, now: time.Now,
		wake: make(chan struct{}, 1),
	}
}

// Wake asks the worker to look at the queue now instead of at its next
// tick. It never blocks.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// ProfilesChanged tells the worker a language profile was created,
// changed or deleted, so every video's wanted list needs rebuilding.
func (w *Worker) ProfilesChanged() {
	w.recompute.Store(true)
	w.Wake()
}

// Run processes the queue until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	if err := w.lib.ResetSearching(ctx); err != nil {
		w.logger.Warn("wanted queue: could not reset interrupted searches", "error", err)
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		w.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.wake:
		}
	}
}

// Pass does one round: a pending wanted-list rebuild, then up to one batch
// of due videos. It returns how many videos it processed.
func (w *Worker) Pass(ctx context.Context) int {
	start := time.Now()
	w.metrics.passStarted()
	done, err := w.pass(ctx)
	w.metrics.passEnded(ctx, start, done, err)
	return done
}

// pass is Pass; the error says the queue could not be rebuilt or read,
// and has been logged.
func (w *Worker) pass(ctx context.Context) (int, error) {
	var rebuildErr error
	if w.recompute.Swap(false) {
		err := w.lib.RecomputeAll(ctx)
		w.metrics.rebuilt(ctx, err)
		if err != nil {
			rebuildErr = err
			if ctx.Err() == nil {
				w.logger.Error("wanted queue: could not rebuild wanted lists", "error", err)
			}
			w.recompute.Store(true)
		}
	}
	ids, err := w.lib.DueMedia(ctx, batchSize)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Error("wanted queue: could not read due items", "error", err)
		}
		return 0, err
	}
	done := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return done, rebuildErr
		}
		w.process(ctx, id)
		done++
	}
	if len(ids) == batchSize {
		w.Wake() // more may be waiting
	}
	return done, rebuildErr
}

// process handles every due language of one video.
func (w *Worker) process(ctx context.Context, mediaID string) {
	// A subtitle may have appeared beside the video since the last look
	// (another app imported one, or someone added it by hand).
	syncErr := w.lib.Sync(ctx, mediaID, false)
	if errors.Is(syncErr, library.ErrNotFound) {
		return
	}
	d, err := w.lib.Get(ctx, mediaID)
	if err != nil {
		return
	}
	now := w.now().UTC().Format(time.RFC3339)
	var due []library.Wanted
	for _, row := range d.Wanted {
		if row.State == library.StateWanted && row.NextSearchAt != "" && row.NextSearchAt <= now {
			due = append(due, row)
		}
	}
	if len(due) == 0 {
		return
	}
	if syncErr != nil {
		// The video cannot be used: missing, or no longer inside a media
		// folder. Searching would be pointless until that changes; a new
		// request or a move for this file queues it again.
		msg := "The video file could not be read."
		switch {
		case errors.Is(syncErr, os.ErrNotExist):
			msg = "The video file was not found."
		case errors.Is(syncErr, subfile.ErrOutsideRoots):
			msg = "The video file is not inside one of Morse's media folders."
		}
		for _, row := range due {
			w.metrics.searched(ctx, resultFileUnusable)
			w.finish(ctx, row, library.SearchOutcome{State: library.StateFailed, Attempts: row.Attempts, Error: msg})
		}
		return
	}
	if d.Profile == nil {
		return
	}
	for _, row := range due {
		if err := w.lib.MarkSearching(ctx, row.ID); err != nil {
			w.logger.Warn("wanted queue: could not mark item as searching", "error", err)
		}
	}

	// One search covers every due language with the same hearing-impaired
	// preference; usually that is all of them.
	for _, hi := range []bool{false, true} {
		var rows []library.Wanted
		for _, row := range due {
			if row.HearingImpaired == hi {
				rows = append(rows, row)
			}
		}
		if len(rows) > 0 {
			w.searchRows(ctx, d, rows, hi)
		}
	}
}

func (w *Worker) searchRows(ctx context.Context, d *library.Detail, rows []library.Wanted, hearingImpaired bool) {
	req := search.Request{Video: video(d.Item, hearingImpaired)}
	for _, row := range rows {
		req.Languages = append(req.Languages, row.Language)
	}
	sctx, cancel := context.WithTimeout(ctx, searchTimeout)
	resp, err := w.search.Search(sctx, req)
	cancel()
	if ctx.Err() != nil {
		return // shutting down; the rows are reset at the next start
	}
	if err != nil {
		for _, row := range rows {
			w.metrics.searched(ctx, resultUnavailable)
			w.finish(ctx, row, w.retryLater(row, err.Error()))
		}
		return
	}
	blocked, err := w.lib.Blocked(ctx, d.ID)
	if err != nil {
		w.logger.Warn("wanted queue: could not read the blocklist", "error", err)
		blocked = map[string]bool{}
	}
	minScore := d.Profile.MinScore(d.MediaType)
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		w.pick(ctx, d, row, resp, blocked, minScore)
	}
}

// video builds the search description of a tracked video.
func video(item library.Item, hearingImpaired bool) scoring.Video {
	name := item.ReleaseName
	if name == "" {
		name = filepath.Base(item.FilePath)
	}
	info := release.Parse(name)
	if info.Group == "" && item.ReleaseGroup != "" {
		info.Group = strings.ToLower(item.ReleaseGroup)
	}
	return scoring.Video{
		Query: provider.Query{
			MediaType: item.MediaType, Title: item.Title, Year: item.Year,
			Season: item.Season, Episode: item.Episode,
			IMDBID: item.IMDBID, TMDBID: item.TMDBID, TVDBID: item.TVDBID,
		},
		Release:         info,
		HearingImpaired: hearingImpaired,
	}
}

// pick downloads the best acceptable candidate for one wanted language,
// or records why there was none.
func (w *Worker) pick(ctx context.Context, d *library.Detail, row library.Wanted, resp search.Response, blocked map[string]bool, minScore int) {
	best := -1 // best score among candidates for this language, acceptable or not
	var eligible []search.Candidate
	for _, c := range resp.Candidates { // sorted best first
		if !row.Language.Matches(c.Language) || c.Forced != row.Forced {
			continue
		}
		if blocked[library.BlockKey(c.Provider, c.ID)] {
			continue
		}
		if c.Score.Percent > best {
			best = c.Score.Percent
		}
		if c.Score.Percent >= minScore {
			eligible = append(eligible, c)
		}
	}

	lastFailure := ""
	for i, c := range eligible {
		if i == maxDownloadTries || ctx.Err() != nil {
			break
		}
		saved, err := w.download(ctx, d, c)
		if err == nil {
			w.metrics.searched(ctx, resultDownloaded)
			dl := library.Download{
				Path: saved.Path, Language: c.Language, Forced: c.Forced, HearingImpaired: c.HearingImpaired,
				Provider: c.Provider, ProviderSubtitleID: c.ID, Score: c.Score.Percent,
				Detail: "Matched on " + strings.Join(c.Score.Matches, ", ") + ".",
			}
			if len(c.Releases) > 0 {
				dl.ReleaseName = c.Releases[0]
			}
			if err := w.lib.RecordDownload(ctx, d.ID, dl); err != nil {
				w.logger.Error("wanted queue: subtitle saved but not recorded", "path", saved.Path, "error", err)
				// The next pass finds the file on disk and records it.
				w.finish(ctx, row, library.SearchOutcome{
					State: library.StateWanted, Attempts: row.Attempts,
					NextSearchAt: w.at(tickInterval), Error: "Saved, but the record could not be written.",
				})
				return
			}
			w.logger.Info("subtitle downloaded", "video", d.DisplayTitle(), "language", c.Language,
				"provider", c.Provider, "score", c.Score.Percent, "path", saved.Path)
			w.publish(ctx, events.TypeSubtitleDownloaded, d.ID, map[string]any{
				"path": saved.Path, "video_path": d.FilePath, "language": c.Language.String(),
				"provider": c.Provider, "subtitle_id": c.ID, "score": c.Score.Percent,
			})
			return
		}
		if errors.Is(err, subfile.ErrExists) {
			// A file took the name between the sync and the save. It is
			// not Morse's to replace; record it and move on.
			if err := w.lib.Sync(ctx, d.ID, false); err != nil {
				w.logger.Warn("wanted queue: sync after a name clash failed", "error", err)
			}
			w.metrics.searched(ctx, resultNameTaken)
			w.finish(ctx, row, w.missed(row, "A subtitle file with that name already exists."))
			return
		}
		lastFailure = err.Error()
		w.lib.AddHistory(ctx, library.HistoryEntry{
			MediaItemID: d.ID, Action: library.ActionFailed, Title: d.DisplayTitle(), Language: c.Language,
			Provider: c.Provider, ProviderSubtitleID: c.ID, Score: c.Score.Percent, Detail: lastFailure,
		})
		var throttled *provider.ThrottledError
		if errors.As(err, &throttled) {
			break
		}
	}

	var (
		outcome library.SearchOutcome
		result  string
	)
	switch {
	case lastFailure != "":
		result = resultDownloadFailed
		outcome = w.missed(row, "The download failed: "+lastFailure)
	case best >= 0:
		result = resultBelowThreshold
		outcome = w.missed(row, fmt.Sprintf("The best match scored %d%%, below the %d%% this profile requires.", best, minScore))
	default:
		outcome, result = w.noResults(row, resp)
	}
	w.metrics.searched(ctx, result)
	w.finish(ctx, row, outcome)
	w.publish(ctx, events.TypeSubtitleSearchFailed, d.ID, map[string]any{
		"language": row.Language.String(), "reason": outcome.Error, "next_search_at": outcome.NextSearchAt,
	})
}

// download fetches one candidate and writes it beside the video.
func (w *Worker) download(ctx context.Context, d *library.Detail, c search.Candidate) (*subfile.Saved, error) {
	// The stored path goes through the gate again right before the write.
	videoPath, err := subfile.ResolveVideo(w.lib.Roots(), d.FilePath)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	file, err := w.search.Download(dctx, c.Provider, c.ID)
	if err != nil {
		return nil, err
	}
	return subfile.Save(videoPath, file.Name, file.Data, subfile.Options{
		Language: c.Language, HearingImpaired: c.HearingImpaired, Forced: c.Forced,
		// Never true here: the queue does not replace files.
		Overwrite: false,
	})
}

// noResults explains a search with no candidates at all for the language,
// in words and as a metrics result.
func (w *Worker) noResults(row library.Wanted, resp search.Response) (library.SearchOutcome, string) {
	asked, unavailable := 0, []string{}
	var throttledUntil time.Time
	for _, o := range resp.Providers {
		switch o.Status {
		case search.StatusOK:
			asked++
		case search.StatusThrottled:
			unavailable = append(unavailable, o.Label+" is rate-limited")
			if o.ThrottledUntil.After(throttledUntil) {
				throttledUntil = o.ThrottledUntil
			}
		case search.StatusError:
			unavailable = append(unavailable, o.Label+" could not be reached")
		}
	}
	switch {
	case asked > 0:
		msg := "No subtitles found."
		if len(unavailable) > 0 {
			msg += " " + strings.Join(unavailable, "; ") + "."
		}
		return w.missed(row, msg), resultNoneFound
	case len(unavailable) > 0:
		// Nobody could be asked, so this was not a real attempt. Wait out
		// a rate limit rather than knocking again while it lasts.
		o := w.retryLater(row, strings.Join(unavailable, "; ")+".")
		if until := throttledUntil.UTC().Format(time.RFC3339); !throttledUntil.IsZero() && until > o.NextSearchAt {
			o.NextSearchAt = until
		}
		return o, resultUnavailable
	}
	return w.missed(row, "No provider carries subtitles for this kind of video."), resultUnsupported
}

// missed counts a search that found nothing usable and schedules the next.
func (w *Worker) missed(row library.Wanted, reason string) library.SearchOutcome {
	attempts := row.Attempts + 1
	return library.SearchOutcome{
		State: library.StateWanted, Attempts: attempts,
		NextSearchAt: w.at(Backoff(attempts)), Error: reason,
	}
}

// retryLater schedules another look soon without counting an attempt.
func (w *Worker) retryLater(row library.Wanted, reason string) library.SearchOutcome {
	return library.SearchOutcome{
		State: library.StateWanted, Attempts: row.Attempts,
		NextSearchAt: w.at(unavailableRetry), Error: reason,
	}
}

func (w *Worker) at(d time.Duration) string {
	return w.now().Add(d).UTC().Format(time.RFC3339)
}

func (w *Worker) finish(ctx context.Context, row library.Wanted, o library.SearchOutcome) {
	if err := w.lib.FinishSearch(ctx, row.ID, o); err != nil && ctx.Err() == nil {
		w.logger.Warn("wanted queue: could not record a search result", "error", err)
	}
}

func (w *Worker) publish(ctx context.Context, t events.Type, mediaID string, data map[string]any) {
	if w.bus != nil {
		w.bus.Publish(ctx, events.Event{Type: t, MediaID: mediaID, Data: data})
	}
}
