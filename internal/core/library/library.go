// Package library tracks the videos Morse has been asked to look after:
// which subtitles each one has (downloaded by Morse, found beside the
// video, or embedded in it) and which languages its profile still wants.
//
// It also keeps the history log and the blocklist, which hang off the same
// records.
//
// The database has a single connection (see internal/db). Code inside a
// transaction must therefore use only the transaction's queries: a query
// on the Service's own handle would wait for the connection the
// transaction is holding, forever. Anything a transaction needs from
// elsewhere (the profile, the state of the disk) is read before it begins.
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/subfile"
	dbgen "github.com/beacon-stack/morse/internal/db/generated"
	"github.com/beacon-stack/morse/internal/events"
)

// Subtitle origins.
const (
	OriginDownloaded = "downloaded" // Morse wrote the file
	OriginExisting   = "existing"   // a file found beside the video
	OriginEmbedded   = "embedded"   // a track inside the video
)

// Wanted states.
const (
	StateWanted    = "wanted"    // waiting for its next search
	StateSearching = "searching" // being searched right now
	StateFailed    = "failed"    // cannot be searched: the video is missing
	StateIgnored   = "ignored"   // left alone on purpose
)

// History actions.
const (
	ActionDownloaded  = "downloaded"
	ActionFailed      = "failed"
	ActionDeleted     = "deleted"
	ActionBlocklisted = "blocklisted"
)

// Errors callers map to HTTP statuses.
var (
	ErrNotFound = errors.New("not tracked by Morse")
	// ErrInvalid wraps a problem with what a caller sent.
	ErrInvalid = errors.New("invalid request")
	// ErrUnknownProfile means the request named a profile that does not exist.
	ErrUnknownProfile = errors.New("unknown language profile")
)

// Item is one tracked video file.
type Item struct {
	ID            string
	MediaType     provider.MediaType
	SourceService string
	SourceID      string
	FilePath      string
	Title         string
	Year          int
	Season        int
	Episode       int
	EpisodeTitle  string
	IMDBID        string
	TMDBID        string
	TVDBID        string
	ReleaseName   string
	ReleaseGroup  string
	// ProfileID is the profile assigned to this video; empty means it
	// follows the default profile.
	ProfileID    string
	LastProbedAt string
	CreatedAt    string
	UpdatedAt    string
}

// DisplayTitle is the title as shown in lists: "Show S01E02" or
// "Movie (1999)".
func (i Item) DisplayTitle() string {
	if i.MediaType == provider.Episode {
		return fmt.Sprintf("%s S%02dE%02d", i.Title, i.Season, i.Episode)
	}
	if i.Year > 0 {
		return fmt.Sprintf("%s (%d)", i.Title, i.Year)
	}
	return i.Title
}

// Subtitle is one subtitle a tracked video has.
type Subtitle struct {
	ID string
	// Language is empty when it is not known (an untagged track, or a
	// file named "Movie.srt").
	Language        language.Code
	Forced          bool
	HearingImpaired bool
	Origin          string
	// Path is empty for embedded tracks.
	Path               string
	Provider           string
	ProviderSubtitleID string
	ReleaseName        string
	Score              int
	Codec              string
	// TextBased is false for image tracks (PGS, VobSub), which do not
	// count towards a wanted language.
	TextBased bool
	CreatedAt string
}

// Wanted is one language a tracked video is still missing.
type Wanted struct {
	ID              string
	MediaItemID     string
	Language        language.Code
	Forced          bool
	HearingImpaired bool
	State           string
	Attempts        int
	NextSearchAt    string
	LastSearchedAt  string
	LastError       string
	CreatedAt       string
	UpdatedAt       string
}

// Detail is a tracked video with everything known about its subtitles.
type Detail struct {
	Item
	// Profile is the profile the video follows right now (its own or the
	// default); nil when no profile exists yet.
	Profile   *profile.Profile
	Subtitles []Subtitle
	Wanted    []Wanted
}

// Service is the tracking store.
type Service struct {
	sql      *sql.DB
	q        *dbgen.Queries
	profiles *profile.Service
	prober   *mediaprobe.Prober
	roots    []string
	bus      *events.Bus
	logger   *slog.Logger
	now      func() time.Time
}

// New returns a Service. roots are the media folders every file path is
// checked against; bus may be nil.
func New(sqlDB *sql.DB, profiles *profile.Service, prober *mediaprobe.Prober, roots []string, bus *events.Bus, logger *slog.Logger) *Service {
	return &Service{
		sql: sqlDB, q: dbgen.New(sqlDB), profiles: profiles, prober: prober,
		roots: roots, bus: bus, logger: logger, now: time.Now,
	}
}

// Roots returns the media folders file paths are checked against.
func (s *Service) Roots() []string { return s.roots }

func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339) }

func (s *Service) tx(ctx context.Context, fn func(q *dbgen.Queries) error) error {
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) publish(ctx context.Context, t events.Type, mediaID string, data map[string]any) {
	if s.bus != nil {
		s.bus.Publish(ctx, events.Event{Type: t, MediaID: mediaID, Data: data})
	}
}

// ── Row conversion ────────────────────────────────────────────────────────

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// nullInt stores 0 ("unknown") as NULL.
func nullInt(n int) *int64 {
	if n == 0 {
		return nil
	}
	v := int64(n)
	return &v
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func itemFromRow(r dbgen.MediaItem) Item {
	return Item{
		ID: r.ID, MediaType: provider.MediaType(r.MediaType),
		SourceService: r.SourceService, SourceID: r.SourceID, FilePath: r.FilePath,
		Title: r.Title, Year: int(deref(r.Year)), Season: int(deref(r.Season)), Episode: int(deref(r.Episode)),
		EpisodeTitle: r.EpisodeTitle, IMDBID: r.ImdbID, TMDBID: r.TmdbID, TVDBID: r.TvdbID,
		ReleaseName: r.ReleaseName, ReleaseGroup: r.ReleaseGroup,
		ProfileID: deref(r.ProfileID), LastProbedAt: deref(r.LastProbedAt),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func subtitleFromRow(r dbgen.Subtitle) Subtitle {
	return Subtitle{
		ID: r.ID, Language: language.Code(r.Language), Forced: r.Forced == 1, HearingImpaired: r.HearingImpaired == 1,
		Origin: r.Origin, Path: deref(r.Path), Provider: r.Provider, ProviderSubtitleID: r.ProviderSubtitleID,
		ReleaseName: r.ReleaseName, Score: int(r.Score), Codec: r.Codec, TextBased: r.TextBased == 1,
		CreatedAt: r.CreatedAt,
	}
}

func wantedFromRow(r dbgen.WantedItem) Wanted {
	return Wanted{
		ID: r.ID, MediaItemID: r.MediaItemID, Language: language.Code(r.Language),
		Forced: r.Forced == 1, HearingImpaired: r.HearingImpaired == 1,
		State: r.State, Attempts: int(r.Attempts),
		NextSearchAt: deref(r.NextSearchAt), LastSearchedAt: deref(r.LastSearchedAt), LastError: deref(r.LastError),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// ── Reading ───────────────────────────────────────────────────────────────

// Get returns a tracked video by ID.
func (s *Service) Get(ctx context.Context, id string) (*Detail, error) {
	row, err := s.q.GetMediaItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading media item: %w", err)
	}
	return s.detail(ctx, row)
}

// GetByPath returns the tracked video at a path that has already been
// resolved (subfile.ResolveVideo).
func (s *Service) GetByPath(ctx context.Context, videoPath string) (*Detail, error) {
	row, err := s.q.GetMediaItemByPath(ctx, videoPath)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading media item: %w", err)
	}
	return s.detail(ctx, row)
}

func (s *Service) detail(ctx context.Context, row dbgen.MediaItem) (*Detail, error) {
	d := &Detail{Item: itemFromRow(row), Subtitles: []Subtitle{}, Wanted: []Wanted{}}
	subs, err := s.q.ListSubtitlesForMedia(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("reading subtitles: %w", err)
	}
	for _, r := range subs {
		d.Subtitles = append(d.Subtitles, subtitleFromRow(r))
	}
	wanted, err := s.q.ListWantedForMedia(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("reading wanted items: %w", err)
	}
	for _, r := range wanted {
		d.Wanted = append(d.Wanted, wantedFromRow(r))
	}
	prof, err := s.profiles.Effective(ctx, d.ProfileID)
	if err != nil && !errors.Is(err, profile.ErrNotFound) {
		return nil, err
	}
	d.Profile = prof
	return d, nil
}

// Filter narrows List.
type Filter struct {
	// Source limits the list to videos one app asked for ("pilot").
	Source string
	// SourceIDs, with Source, picks videos by their ID in that app.
	SourceIDs []string
	Limit     int
	Offset    int
}

// MaxList caps one page of List.
const MaxList = 500

// List returns tracked videos with their subtitle state.
func (s *Service) List(ctx context.Context, f Filter) ([]*Detail, error) {
	if f.Limit <= 0 || f.Limit > MaxList {
		f.Limit = MaxList
	}
	var (
		rows []dbgen.MediaItem
		err  error
	)
	switch {
	case len(f.SourceIDs) > 0:
		if f.Source == "" {
			return nil, fmt.Errorf("%w: ids need a source", ErrInvalid)
		}
		if len(f.SourceIDs) > MaxList {
			return nil, fmt.Errorf("%w: at most %d ids per request", ErrInvalid, MaxList)
		}
		rows, err = s.q.ListMediaItemsBySourceIDs(ctx, dbgen.ListMediaItemsBySourceIDsParams{SourceService: f.Source, SourceIds: f.SourceIDs})
	case f.Source != "":
		rows, err = s.q.ListMediaItemsBySource(ctx, dbgen.ListMediaItemsBySourceParams{SourceService: f.Source, Limit: int64(f.Limit), Offset: int64(f.Offset)})
	default:
		rows, err = s.q.ListMediaItems(ctx, dbgen.ListMediaItemsParams{Limit: int64(f.Limit), Offset: int64(f.Offset)})
	}
	if err != nil {
		return nil, fmt.Errorf("listing media items: %w", err)
	}
	out := make([]*Detail, 0, len(rows))
	for _, r := range rows {
		d, err := s.detail(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// ── Requests ──────────────────────────────────────────────────────────────

// Request is "make sure this file has subtitles".
type Request struct {
	MediaType     provider.MediaType
	FilePath      string
	SourceService string
	SourceID      string
	Title         string
	Year          int
	Season        int
	Episode       int
	EpisodeTitle  string
	IMDBID        string
	TMDBID        string
	TVDBID        string
	ReleaseName   string
	ReleaseGroup  string
	// ProfileID assigns a profile. Empty keeps the video's current
	// assignment, which for a new video is "follow the default".
	ProfileID string
}

// Upsert starts tracking a video, or updates what is known about one that
// is already tracked; the file path is the key. It reads the subtitles the
// video already has and queues the languages its profile still wants.
// created reports whether the video was new.
func (s *Service) Upsert(ctx context.Context, req Request) (d *Detail, created bool, err error) {
	// The path gate comes first, before anything else looks at the request.
	videoPath, err := subfile.ResolveVideo(s.roots, req.FilePath)
	if err != nil {
		return nil, false, err
	}
	if !req.MediaType.Valid() {
		return nil, false, fmt.Errorf("%w: media_type must be %q or %q", ErrInvalid, provider.Episode, provider.Movie)
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		return nil, false, fmt.Errorf("%w: a title is required", ErrInvalid)
	}
	if req.MediaType == provider.Episode && req.Episode <= 0 {
		return nil, false, fmt.Errorf("%w: an episode needs season and episode numbers", ErrInvalid)
	}
	if req.MediaType == provider.Movie {
		req.Season, req.Episode, req.EpisodeTitle = 0, 0, ""
	}
	if req.ProfileID != "" {
		if _, err := s.profiles.Get(ctx, req.ProfileID); err != nil {
			if errors.Is(err, profile.ErrNotFound) {
				return nil, false, ErrUnknownProfile
			}
			return nil, false, err
		}
	}

	now := s.stamp()
	var id string
	err = s.tx(ctx, func(q *dbgen.Queries) error {
		cur, err := q.GetMediaItemByPath(ctx, videoPath)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			created = true
			row, err := q.CreateMediaItem(ctx, dbgen.CreateMediaItemParams{
				ID: newID(), MediaType: string(req.MediaType),
				SourceService: req.SourceService, SourceID: req.SourceID, FilePath: videoPath,
				Title: req.Title, Year: nullInt(req.Year),
				Season: episodeNumber(req, req.Season), Episode: episodeNumber(req, req.Episode),
				EpisodeTitle: req.EpisodeTitle, ImdbID: req.IMDBID, TmdbID: req.TMDBID, TvdbID: req.TVDBID,
				ReleaseName: req.ReleaseName, ReleaseGroup: req.ReleaseGroup,
				ProfileID: nullString(req.ProfileID), CreatedAt: now, UpdatedAt: now,
			})
			if err != nil {
				return err
			}
			id = row.ID
			return nil
		case err != nil:
			return err
		}
		id = cur.ID
		profileID := cur.ProfileID
		if req.ProfileID != "" {
			profileID = &req.ProfileID
		}
		_, err = q.UpdateMediaItem(ctx, dbgen.UpdateMediaItemParams{
			ID: cur.ID, MediaType: string(req.MediaType),
			SourceService: req.SourceService, SourceID: req.SourceID,
			Title: req.Title, Year: nullInt(req.Year),
			Season: episodeNumber(req, req.Season), Episode: episodeNumber(req, req.Episode),
			EpisodeTitle: req.EpisodeTitle, ImdbID: req.IMDBID, TmdbID: req.TMDBID, TvdbID: req.TVDBID,
			ReleaseName: req.ReleaseName, ReleaseGroup: req.ReleaseGroup,
			ProfileID: profileID, UpdatedAt: now,
		})
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("saving media item: %w", err)
	}

	if err := s.Sync(ctx, id, true); err != nil {
		return nil, false, err
	}
	// The file is plainly there now: rows that had failed for a missing
	// file are searched again.
	if err := s.q.RetryFailedWantedForMedia(ctx, dbgen.RetryFailedWantedForMediaParams{
		MediaItemID: id, NextSearchAt: &now, UpdatedAt: now,
	}); err != nil {
		return nil, false, fmt.Errorf("re-queueing wanted items: %w", err)
	}
	d, err = s.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	s.publish(ctx, events.TypeMediaUpdated, id, map[string]any{"file_path": videoPath})
	return d, created, nil
}

// episodeNumber stores season and episode for episodes (season 0 is the
// specials season, so it is a real value) and NULL for movies.
func episodeNumber(req Request, n int) *int64 {
	if req.MediaType != provider.Episode {
		return nil
	}
	v := int64(n)
	return &v
}
