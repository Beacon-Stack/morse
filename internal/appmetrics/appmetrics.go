// Package appmetrics adds Morse's own figures to what /metrics serves:
// the videos it looks after, the subtitles they have, the wanted queue
// and the state of the subtitle providers. The figures every Beacon app
// has in common (requests, log lines, memory) come from pulse/pkg/metrics.
//
// What is counted as it happens (searches, downloads, queue passes,
// ffprobe runs) is counted by the package that does it, in its
// Instrument method; Register reads the state that is there at the time
// of a scrape.
package appmetrics

import (
	"context"
	"database/sql"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/pulse"
)

// Deps is where the figures are read from. Anything nil is left out.
type Deps struct {
	DB *sql.DB
	// Providers are the subtitle providers searches use.
	Providers []provider.Provider
	// WSClients is how many browsers hold a live-update connection.
	WSClients func() int
	// PulseStatus reports the connection to Pulse.
	PulseStatus func() pulse.Status
	// FFprobe reports whether ffprobe can be run.
	FFprobe func() bool
	// MediaRoots is how many media folders are configured.
	MediaRoots func() int
}

// Register adds Morse's figures to m.
func Register(m *metrics.Registry, d Deps) {
	if d.DB != nil {
		m.Snapshot("library", func(ctx context.Context, s *metrics.Set) error { return libraryFigures(ctx, d.DB, s) })
		m.Snapshot("wanted", func(ctx context.Context, s *metrics.Set) error { return wantedFigures(ctx, d.DB, s, time.Now()) })
	}
	if len(d.Providers) > 0 {
		m.Snapshot("providers", func(_ context.Context, s *metrics.Set) error {
			providerFigures(d.Providers, s)
			return nil
		})
	}
	if d.PulseStatus != nil {
		m.Snapshot("pulse", func(_ context.Context, s *metrics.Set) error {
			now := d.PulseStatus().State
			for _, state := range []string{pulse.StateDisabled, pulse.StateConnecting, pulse.StateConnected, pulse.StateFailed} {
				s.Gauge("morse_pulse_registration", "1 for the state registering with Pulse is in: disabled (not configured), connecting, connected, or failed (gave up; Morse runs on its own until restarted).", flag(state == now), "state", state)
			}
			return nil
		})
	}
	if d.WSClients != nil {
		m.Gauge("morse_websocket_clients", "Browsers holding a live-update connection.", func() float64 { return float64(d.WSClients()) })
	}
	if d.FFprobe != nil {
		m.Gauge("morse_ffprobe_available", "1 when ffprobe was found; without it, subtitle tracks inside videos are not seen.", func() float64 { return flag(d.FFprobe()) })
	}
	if d.MediaRoots != nil {
		m.Gauge("morse_media_roots", "Media folders configured; with 0, Morse cannot write subtitles anywhere.", func() float64 { return float64(d.MediaRoots()) })
	}
}

func flag(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

// providerFigures says, one by one, whether each provider can be used
// right now. It asks nobody: this is what Morse already knows.
func providerFigures(providers []provider.Provider, s *metrics.Set) {
	for _, p := range providers {
		ready := true
		if wa, ok := p.(provider.WithAccount); ok {
			ready, _ = wa.Ready()
		}
		s.Gauge("morse_provider_ready", "1 when a subtitle provider is set up; 0 when it waits for an account or API key, or refused the account.", flag(ready), "provider", p.Name())

		until := search.ThrottledUntil(p)
		s.Gauge("morse_provider_throttled", "1 while a subtitle provider is left alone because it asked Morse to slow down or its daily quota is spent.", flag(!until.IsZero()), "provider", p.Name())
		if !until.IsZero() {
			s.Gauge("morse_provider_throttled_until_timestamp_seconds", "When a throttled subtitle provider may be asked again, in Unix time. Missing while it is not throttled.", float64(until.Unix()), "provider", p.Name())
		}
	}
}

// libraryFigures counts what Morse keeps records of.
func libraryFigures(ctx context.Context, db *sql.DB, s *metrics.Set) error {
	// The app that asked for a video is whatever its request said, so
	// only the known ones become labels.
	videos, err := countBy(ctx, db, `
		SELECT media_type, CASE WHEN source_service IN ('pilot', 'prism') THEN source_service
			WHEN source_service = '' THEN 'none' ELSE 'other' END, COUNT(*)
		FROM media_items GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	for _, mediaType := range []provider.MediaType{provider.Episode, provider.Movie} {
		for _, source := range []string{"pilot", "prism", "none", "other"} {
			s.Gauge("morse_videos", "Videos Morse looks after, by type and the app that asked for them (pilot, prism, none, other).",
				videos[[2]string{string(mediaType), source}], "media_type", string(mediaType), "source", source)
		}
	}

	subtitles, err := countBy(ctx, db, `SELECT origin, '', COUNT(*) FROM subtitles GROUP BY 1`)
	if err != nil {
		return err
	}
	for _, origin := range []string{library.OriginDownloaded, library.OriginExisting, library.OriginEmbedded} {
		s.Gauge("morse_subtitles", "Subtitles the videos have: downloaded by Morse, existing (a file found beside the video) or embedded (a track inside it).",
			subtitles[[2]string{origin}], "origin", origin)
	}

	// Entries are never removed from the history, so these only grow.
	history, err := countBy(ctx, db, `SELECT action, '', COUNT(*) FROM history GROUP BY 1`)
	if err != nil {
		return err
	}
	for _, action := range []string{library.ActionDownloaded, library.ActionFailed, library.ActionDeleted, library.ActionBlocklisted} {
		s.Counter("morse_history_events_total", "What Morse did to subtitles of the videos it looks after since it was installed: downloaded, failed (a download that did not work), deleted, blocklisted.",
			history[[2]string{action}], "action", action)
	}

	for _, count := range []struct{ name, help, query string }{
		{"morse_language_profiles", "Language profiles set up.", `SELECT COUNT(*) FROM language_profiles`},
		{"morse_language_profile_default_set", "1 when a default language profile exists; without one, a video with no profile of its own gets no subtitles.", `SELECT COUNT(*) FROM language_profiles WHERE is_default = 1`},
		{"morse_blocklist_entries", "Subtitles marked never to be picked again.", `SELECT COUNT(*) FROM blocklist`},
	} {
		var n float64
		if err := db.QueryRowContext(ctx, count.query).Scan(&n); err != nil {
			return err
		}
		s.Gauge(count.name, count.help, n)
	}
	return nil
}

// wantedFigures measures the queue of missing subtitles.
func wantedFigures(ctx context.Context, db *sql.DB, s *metrics.Set, now time.Time) error {
	states, err := countBy(ctx, db, `SELECT state, '', COUNT(*) FROM wanted_items GROUP BY 1`)
	if err != nil {
		return err
	}
	for _, state := range []string{library.StateWanted, library.StateSearching, library.StateFailed, library.StateIgnored} {
		s.Gauge("morse_wanted_items", "Missing subtitles, one per language per video: wanted (waiting for the next search), searching, failed (the video file cannot be read), ignored.",
			states[[2]string{state}], "state", state)
	}

	var (
		due       float64
		oldestDue sql.NullString
	)
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(next_search_at) FROM wanted_items WHERE state = 'wanted' AND next_search_at <= ?`,
		now.UTC().Format(time.RFC3339)).Scan(&due, &oldestDue); err != nil {
		return err
	}
	s.Gauge("morse_wanted_due_items", "Missing subtitles whose next search should have started by now.", due)
	s.Gauge("morse_wanted_oldest_due_age_seconds", "How long the search that is most overdue has been waiting to start; 0 when none is due. A queue that keeps up stays near 0.", age(now, oldestDue))

	var oldest sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT MIN(created_at) FROM wanted_items WHERE state IN ('wanted', 'searching')`).Scan(&oldest); err != nil {
		return err
	}
	s.Gauge("morse_wanted_oldest_item_age_seconds", "How long the subtitle missing the longest has been wanted; 0 when none is.", age(now, oldest))
	return nil
}

func age(now time.Time, since sql.NullString) float64 {
	t, err := time.Parse(time.RFC3339, since.String)
	if err != nil {
		return 0
	}
	return max(now.Sub(t).Seconds(), 0)
}

// countBy runs a query that returns two labels and a count. The rows are
// closed before it returns: the database has one connection, and a
// second query would wait for it.
func countBy(ctx context.Context, db *sql.DB, query string) (map[[2]string]float64, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	counts := map[[2]string]float64{}
	for rows.Next() {
		var key [2]string
		var n float64
		if err := rows.Scan(&key[0], &key[1], &n); err != nil {
			return nil, err
		}
		counts[key] = n
	}
	return counts, rows.Err()
}
