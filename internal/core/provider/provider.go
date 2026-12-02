// Package provider defines what a subtitle source has to implement and the
// shared HTTP plumbing the sources are built on.
package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
)

// MediaType says whether a video is a TV episode or a movie.
type MediaType string

// The media types Morse handles.
const (
	Episode MediaType = "episode"
	Movie   MediaType = "movie"
)

// Valid reports whether m is a known media type.
func (m MediaType) Valid() bool { return m == Episode || m == Movie }

// Query describes the video a subtitle is wanted for, in one language.
type Query struct {
	MediaType MediaType
	// Title is the series title for an episode, the movie title for a movie.
	Title   string
	Year    int // 0 when unknown
	Season  int // episodes only
	Episode int // episodes only
	IMDBID  string
	TMDBID  string
	TVDBID  string
	// Language is the one language to search for.
	Language language.Code
}

// Subtitle is one candidate a provider found.
type Subtitle struct {
	// Provider is the name of the provider that found it.
	Provider string
	// ID identifies the subtitle at the provider; Download takes it back.
	ID       string
	Language language.Code
	// HearingImpaired subtitles describe sounds as well as speech.
	HearingImpaired bool
	Forced          bool
	// Title, Year, Season and Episode are what the provider says the
	// subtitle is for. Zero values mean the provider did not say.
	Title   string
	Year    int
	Season  int
	Episode int
	// MatchedByID is true when the provider looked the video up by an
	// external ID (TVDB, IMDb) rather than by title, so the title and
	// year are known to be right.
	MatchedByID bool
	// Releases are the release names or loose descriptions the subtitle
	// was made for, e.g. "Show.S01E01.720p.HDTV.x264-GROUP" or "DVDRip
	// ORPHEUS".
	Releases []string
	// DownloadCount is how often it was downloaded; used to break ties.
	DownloadCount int
	// PageURL is the subtitle's page at the provider, for people.
	PageURL string
}

// File is a downloaded subtitle, exactly as the provider served it: either
// a subtitle file or a zip archive holding one.
type File struct {
	// Name is the file name the provider suggested; may be empty.
	Name string
	Data []byte
}

// Provider is a source of subtitles.
type Provider interface {
	// Name is the provider's stable identifier, e.g. "gestdown". It is
	// stored in the database and used in the API.
	Name() string
	// Label is the name shown to people.
	Label() string
	// Supports reports whether the provider carries this kind of video.
	Supports(MediaType) bool
	// Search returns candidates for the query. No results is an empty
	// slice and a nil error.
	Search(ctx context.Context, q Query) ([]Subtitle, error)
	// Download fetches the subtitle with the given provider ID.
	Download(ctx context.Context, id string) (*File, error)
}

// Errors providers return so callers can react without parsing messages.
var (
	// ErrNotFound means the provider does not have the subtitle (any more).
	ErrNotFound = errors.New("subtitle not found at provider")
	// ErrInvalidID means the subtitle ID is not one this provider issues.
	ErrInvalidID = errors.New("invalid subtitle id")
)

// ThrottledError means the provider asked Morse to back off: a rate limit,
// an exhausted quota or a temporary lock. Until says when to try again.
type ThrottledError struct {
	Provider string
	Until    time.Time
	Reason   string
}

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("%s asked to slow down (%s); retry after %s", e.Provider, e.Reason, e.Until.UTC().Format(time.RFC3339))
}

// safeID is the shape of every ID Morse will put into a provider URL. IDs
// arrive through Morse's own API, so anything else (slashes, dots, query
// characters) is rejected before it can change which URL is requested.
var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidID reports whether id is safe to place in a URL path segment.
func ValidID(id string) bool { return safeID.MatchString(id) }
