// Package podnapisi is the subtitle provider for Podnapisi.NET. It needs
// no account or API key and covers both TV episodes and movies.
//
// UNVERIFIED AGAINST THE LIVE SITE. Podnapisi publishes no API reference.
// The requests and response fields here follow what the subliminal
// project's Podnapisi provider uses (its JSON "advanced search" and the
// zip download), and testdata/search.json was written by hand from those
// field names, not recorded. The site could not be reached from the
// machine this was developed on. Treat a parsing failure here as "the
// real response differs from what was assumed" and record a real response
// as the fixture when fixing it.
package podnapisi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
)

const (
	// Name is the provider's identifier in the API and database.
	Name = "podnapisi"
	// DefaultBaseURL is the public site's subtitle section.
	DefaultBaseURL = "https://www.podnapisi.net/subtitles"

	// maxPages bounds how many result pages one search reads.
	maxPages = 3
)

// Provider talks to Podnapisi.NET.
type Provider struct {
	c       *provider.Client
	baseURL string
}

// New returns a Podnapisi provider. A nil httpClient uses the SSRF-safe
// default; an empty baseURL uses the public site.
func New(httpClient *http.Client, baseURL string) *Provider {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Provider{
		c:       provider.NewClient(Name, baseURL, httpClient, time.Second, 2),
		baseURL: baseURL,
	}
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return Name }

// Label implements provider.Provider.
func (p *Provider) Label() string { return "Podnapisi.NET" }

// Supports implements provider.Provider: episodes and movies.
func (p *Provider) Supports(m provider.MediaType) bool { return m.Valid() }

// ThrottledUntil reports when the provider may be used again.
func (p *Provider) ThrottledUntil() time.Time { return p.c.ThrottledUntil() }

// ── API shapes ────────────────────────────────────────────────────────────

// flexInt reads a number that the API may send as 2008, "2008", "" or null.
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	// A non-numeric value means "unknown" (0), not a broken response.
	n, _ := strconv.Atoi(s)
	*f = flexInt(n)
	return nil
}

type searchResponse struct {
	Data     []result `json:"data"`
	Page     flexInt  `json:"page"`
	AllPages flexInt  `json:"all_pages"`
}

type result struct {
	ID             string   `json:"id"`
	Language       string   `json:"language"`
	Flags          []string `json:"flags"`
	URL            string   `json:"url"`
	Releases       []string `json:"releases"`
	CustomReleases []string `json:"custom_releases"`
	Movie          struct {
		Title       string  `json:"title"`
		Type        string  `json:"type"`
		Year        flexInt `json:"year"`
		EpisodeInfo struct {
			Season  flexInt `json:"season"`
			Episode flexInt `json:"episode"`
		} `json:"episode_info"`
	} `json:"movie"`
}

// ── Search ────────────────────────────────────────────────────────────────

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, q provider.Query) ([]provider.Subtitle, error) {
	if !q.MediaType.Valid() || strings.TrimSpace(q.Title) == "" {
		return nil, nil
	}
	params := url.Values{}
	params.Set("keywords", q.Title)
	params.Set("language", q.Language.IETF())
	isEpisode := q.MediaType == provider.Episode
	if isEpisode {
		params.Set("seasons", strconv.Itoa(q.Season))
		params.Set("episodes", strconv.Itoa(q.Episode))
		params.Add("movie_type", "tv-series")
		params.Add("movie_type", "mini-series")
	} else {
		params.Set("movie_type", "movie")
	}
	if q.Year > 0 {
		params.Set("year", strconv.Itoa(q.Year))
	}

	var out []provider.Subtitle
	seen := map[string]bool{}
	for page := 1; page <= maxPages; page++ {
		if page > 1 {
			params.Set("page", strconv.Itoa(page))
		}
		var resp searchResponse
		if err := p.c.GetJSON(ctx, "/search/advanced?"+params.Encode(), &resp); err != nil {
			if errors.Is(err, provider.ErrNotFound) {
				break
			}
			return nil, err
		}
		for _, r := range resp.Data {
			// The site is known to repeat results across pages.
			if seen[r.ID] || !provider.ValidID(r.ID) {
				continue
			}
			if isEpisode && r.Movie.Type == "movie" {
				continue
			}
			seen[r.ID] = true
			lang, err := language.Parse(r.Language)
			if err != nil {
				lang = q.Language
			}
			sub := provider.Subtitle{
				Provider:        Name,
				ID:              r.ID,
				Language:        lang,
				HearingImpaired: slices.Contains(r.Flags, "hearing_impaired"),
				Title:           r.Movie.Title,
				Year:            int(r.Movie.Year),
				Releases:        append(append([]string{}, r.Releases...), r.CustomReleases...),
				PageURL:         p.pageURL(r.URL),
			}
			if isEpisode {
				sub.Season = int(r.Movie.EpisodeInfo.Season)
				sub.Episode = int(r.Movie.EpisodeInfo.Episode)
			}
			out = append(out, sub)
		}
		if int(resp.Page) >= int(resp.AllPages) || len(resp.Data) == 0 {
			break
		}
	}
	return out, nil
}

// pageURL makes the subtitle's page link absolute, and drops anything
// that is not an http(s) link on the provider's own host.
func (p *Provider) pageURL(raw string) string {
	base, err := url.Parse(p.baseURL)
	if err != nil || raw == "" {
		return ""
	}
	u, err := base.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != base.Host {
		return ""
	}
	return u.String()
}

// ── Download ──────────────────────────────────────────────────────────────

// Download implements provider.Provider. Podnapisi serves a zip archive
// holding the subtitle file.
func (p *Provider) Download(ctx context.Context, id string) (*provider.File, error) {
	if !provider.ValidID(id) {
		return nil, provider.ErrInvalidID
	}
	body, _, err := p.c.Get(ctx, "/"+id+"/download?container=zip", "*/*", provider.MaxDownloadBytes)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("%s: empty download", Name)
	}
	return &provider.File{Name: id + ".zip", Data: body}, nil
}
