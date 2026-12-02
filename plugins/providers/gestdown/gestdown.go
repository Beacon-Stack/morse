// Package gestdown is the subtitle provider for Gestdown
// (https://api.gestdown.info), a free proxy over Addic7ed's catalogue.
//
// It needs no account or API key and covers TV episodes only. The API is
// described at https://api.gestdown.info/api/v1/swagger.json; the response
// shapes here were checked against the live service in December 2026 and
// testdata/subtitles.json is a real response.
package gestdown

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/scoring"
)

const (
	// Name is the provider's identifier in the API and database.
	Name = "gestdown"
	// DefaultBaseURL is the public Gestdown API.
	DefaultBaseURL = "https://api.gestdown.info"

	showCacheTTL = 24 * time.Hour
)

// Provider talks to the Gestdown API.
type Provider struct {
	c *provider.Client

	mu    sync.Mutex
	shows map[string]cachedShow
	now   func() time.Time
}

type cachedShow struct {
	show    show
	expires time.Time
}

// New returns a Gestdown provider. A nil httpClient uses the SSRF-safe
// default; an empty baseURL uses the public API.
func New(httpClient *http.Client, baseURL string) *Provider {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Provider{
		// Gestdown asks for no particular rate; two requests a second
		// with a small burst is gentle and still quick for one search.
		c:     provider.NewClient(Name, strings.TrimRight(baseURL, "/"), httpClient, 500*time.Millisecond, 3),
		shows: make(map[string]cachedShow),
		now:   time.Now,
	}
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return Name }

// Label implements provider.Provider.
func (p *Provider) Label() string { return "Gestdown (Addic7ed)" }

// Supports implements provider.Provider: TV episodes only.
func (p *Provider) Supports(m provider.MediaType) bool { return m == provider.Episode }

// ThrottledUntil reports when the provider may be used again.
func (p *Provider) ThrottledUntil() time.Time { return p.c.ThrottledUntil() }

// ── API shapes ────────────────────────────────────────────────────────────

type show struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	TVDBID *int   `json:"tvDbId"`
}

type showSearchResponse struct {
	Shows []show `json:"shows"`
}

type subtitleDTO struct {
	SubtitleID      string   `json:"subtitleId"`
	Version         string   `json:"version"`
	Completed       bool     `json:"completed"`
	HearingImpaired bool     `json:"hearingImpaired"`
	DownloadCount   int      `json:"downloadCount"`
	Qualities       []string `json:"qualities"`
	Release         *string  `json:"release"`
}

type subtitleSearchResponse struct {
	MatchingSubtitles []subtitleDTO `json:"matchingSubtitles"`
	Episode           struct {
		Season int    `json:"season"`
		Number int    `json:"number"`
		Show   string `json:"show"`
	} `json:"episode"`
}

// ── Search ────────────────────────────────────────────────────────────────

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, q provider.Query) ([]provider.Subtitle, error) {
	if q.MediaType != provider.Episode {
		return nil, nil
	}
	if q.Season < 0 || q.Episode <= 0 {
		return nil, fmt.Errorf("%s: season and episode are required", Name)
	}

	sh, byID, err := p.findShow(ctx, q)
	if err != nil {
		return nil, err
	}
	if sh == nil {
		return nil, nil
	}

	path := fmt.Sprintf("/subtitles/get/%s/%d/%d/%s",
		url.PathEscape(sh.ID), q.Season, q.Episode, url.PathEscape(q.Language.String()))
	var resp subtitleSearchResponse
	if err := p.c.GetJSON(ctx, path, &resp); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}

	out := make([]provider.Subtitle, 0, len(resp.MatchingSubtitles))
	for _, s := range resp.MatchingSubtitles {
		// Incomplete subtitles are still being translated.
		if !s.Completed || !provider.ValidID(s.SubtitleID) {
			continue
		}
		out = append(out, provider.Subtitle{
			Provider:        Name,
			ID:              s.SubtitleID,
			Language:        q.Language,
			HearingImpaired: s.HearingImpaired,
			Title:           sh.Name,
			Season:          resp.Episode.Season,
			Episode:         resp.Episode.Number,
			MatchedByID:     byID,
			Releases:        releases(s),
			DownloadCount:   s.DownloadCount,
		})
	}
	return out, nil
}

// releases turns Gestdown's loose "version" text and its list of
// resolutions the subtitle also fits into release descriptions.
func releases(s subtitleDTO) []string {
	var out []string
	add := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	add(s.Version)
	if s.Release != nil {
		add(*s.Release)
	}
	for _, q := range s.Qualities {
		add(s.Version + " " + q)
	}
	return out
}

// findShow resolves the query to a Gestdown show: by TVDB ID when the
// caller has one, otherwise by title. byID reports which was used. A nil
// show with a nil error means Gestdown does not have it.
func (p *Provider) findShow(ctx context.Context, q provider.Query) (sh *show, byID bool, err error) {
	if id, convErr := strconv.Atoi(strings.TrimSpace(q.TVDBID)); convErr == nil && id > 0 {
		key := "tvdb:" + strconv.Itoa(id)
		if cached, ok := p.cached(key); ok {
			return &cached, true, nil
		}
		var resp showSearchResponse
		err := p.c.GetJSON(ctx, "/shows/external/tvdb/"+strconv.Itoa(id), &resp)
		switch {
		case err == nil && len(resp.Shows) > 0:
			p.store(key, resp.Shows[0])
			return &resp.Shows[0], true, nil
		case err != nil && !errors.Is(err, provider.ErrNotFound):
			return nil, false, err
		}
		// Not known by that ID: fall through to the title.
	}

	title := strings.TrimSpace(q.Title)
	if title == "" {
		return nil, false, nil
	}
	key := "title:" + scoring.NormalizeTitle(title)
	if cached, ok := p.cached(key); ok {
		return &cached, false, nil
	}
	var resp showSearchResponse
	if err := p.c.GetJSON(ctx, "/shows/search/"+url.PathEscape(title), &resp); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	match := pickShow(title, resp.Shows)
	if match == nil {
		return nil, false, nil
	}
	p.store(key, *match)
	return match, false, nil
}

// pickShow chooses the show a title refers to. "The Office" matches "The
// Office (US)", "(UK)" and "(AU)" alike; rather than guess between them
// and fetch subtitles for the wrong series, an ambiguous title matches
// nothing unless one candidate has exactly that name.
func pickShow(title string, shows []show) *show {
	var matches []*show
	for i := range shows {
		if strings.EqualFold(strings.TrimSpace(shows[i].Name), title) {
			return &shows[i]
		}
		if scoring.SameTitle(title, shows[i].Name) {
			matches = append(matches, &shows[i])
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

func (p *Provider) cached(key string) (show, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.shows[key]
	if !ok || p.now().After(c.expires) {
		delete(p.shows, key)
		return show{}, false
	}
	return c.show, true
}

func (p *Provider) store(key string, s show) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shows[key] = cachedShow{show: s, expires: p.now().Add(showCacheTTL)}
}

// ── Download ──────────────────────────────────────────────────────────────

// Download implements provider.Provider. Gestdown serves the .srt itself,
// not an archive.
func (p *Provider) Download(ctx context.Context, id string) (*provider.File, error) {
	if !provider.ValidID(id) {
		return nil, provider.ErrInvalidID
	}
	body, header, err := p.c.Get(ctx, "/subtitles/download/"+id, "*/*", provider.MaxDownloadBytes)
	if err != nil {
		return nil, err
	}
	name := ""
	if _, params, err := mime.ParseMediaType(header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	return &provider.File{Name: name, Data: body}, nil
}
