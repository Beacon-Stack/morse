// Package opensubtitles is the subtitle provider for OpenSubtitles.com
// (its REST API, not the retired .org XML-RPC one). It covers TV episodes
// and movies and needs two things: an application API key, and a person's
// OpenSubtitles account, whose daily download quota every download counts
// against.
//
// Checked against the published OpenAPI description (version 1.0.1):
// /login, /subtitles and /download, their parameters and the documented
// example answers, which are the fixtures under testdata/ (login.json and
// download.json are the documented examples; search_*.json were written
// by hand from the documented Subtitle schema, which has no example).
// Two things are not in that description and follow what Bazarr's
// provider relies on: a spent daily quota is answered with HTTP 406
// carrying the same "remaining" and "reset_time_utc" fields, and an
// expired token with 401. NOT YET RUN AGAINST THE LIVE SERVICE.
package opensubtitles

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/version"
)

const (
	// Name is the provider's identifier in the API and database.
	Name = "opensubtitles"

	defaultHost = "api.opensubtitles.com"
	vipHost     = "vip-api.opensubtitles.com"
	apiPath     = "/api/v1"

	// BuiltinAPIKey identifies Morse (the application, not a person) to
	// OpenSubtitles, so people only enter their own account. It is public
	// by design, like the key every open-source client of this API ships.
	// Empty until Morse's API consumer is registered; until then set
	// MORSE_OPENSUBTITLES_API_KEY.
	BuiltinAPIKey = ""

	// tokenLifetime is how long a login is reused when the token does not
	// say when it expires.
	tokenLifetime = 12 * time.Hour
	// quotaFallback is how long to wait when the quota is spent and the
	// answer does not say when it resets.
	quotaFallback = 6 * time.Hour
)

// Provider talks to OpenSubtitles.com.
type Provider struct {
	c      *provider.Client
	apiKey string
	// base is the API address. fixed is true when it was given to New
	// (tests), so the host the login names is not followed.
	base  string
	fixed bool
	now   func() time.Time

	mu       sync.Mutex
	username string
	password string
	token    string
	tokenExp time.Time
	vip      bool
	// refused is set when the service rejected these credentials: its
	// documentation asks clients not to send them again.
	refused bool
}

// New returns an OpenSubtitles provider. A nil httpClient uses the
// SSRF-safe default; an empty baseURL uses the public API; an empty
// apiKey uses the built-in one.
func New(httpClient *http.Client, baseURL, apiKey string) *Provider {
	p := &Provider{apiKey: apiKey, now: time.Now}
	if p.apiKey == "" {
		p.apiKey = BuiltinAPIKey
	}
	if baseURL == "" {
		p.base = "https://" + defaultHost + apiPath
	} else {
		p.base, p.fixed = strings.TrimRight(baseURL, "/"), true
	}
	// The API allows five requests a second; stay well under it.
	p.c = provider.NewClient(Name, p.base, httpClient, 500*time.Millisecond, 2)
	return p
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return Name }

// Label implements provider.Provider.
func (p *Provider) Label() string { return "OpenSubtitles.com" }

// Supports implements provider.Provider: episodes and movies.
func (p *Provider) Supports(m provider.MediaType) bool { return m.Valid() }

// ThrottledUntil reports when the provider may be used again.
func (p *Provider) ThrottledUntil() time.Time { return p.c.ThrottledUntil() }

// SetAccount implements provider.WithAccount.
func (p *Provider) SetAccount(username, password string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.username, p.password = strings.TrimSpace(username), password
	p.token, p.tokenExp, p.vip, p.refused = "", time.Time{}, false, false
	if !p.fixed {
		p.base = "https://" + defaultHost + apiPath
	}
}

// Account implements provider.WithAccount.
func (p *Provider) Account() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.username, p.username != "" && p.password != ""
}

// Ready implements provider.WithAccount.
func (p *Provider) Ready() (bool, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.apiKey == "":
		return false, "no API key: set MORSE_OPENSUBTITLES_API_KEY"
	case p.username == "" || p.password == "":
		return false, "no OpenSubtitles account has been entered"
	case p.refused:
		return false, "OpenSubtitles refused the username or password; enter them again"
	}
	return true, ""
}

// SignIn implements provider.WithAccount: it logs in afresh.
func (p *Provider) SignIn(ctx context.Context) (provider.AccountStatus, error) {
	if ok, reason := p.Ready(); !ok {
		return provider.AccountStatus{}, fmt.Errorf("%w: %s", provider.ErrNotReady, reason)
	}
	p.mu.Lock()
	p.token = ""
	p.mu.Unlock()
	return p.login(ctx)
}

// ── Requests ──────────────────────────────────────────────────────────────

// userAgent follows the "<app> v<version>" form the API asks for.
func userAgent() string { return version.DisplayName + " v" + version.Version }

func (p *Provider) headers(token string) http.Header {
	h := http.Header{
		"Api-Key":    {p.apiKey},
		"User-Agent": {userAgent()},
		"Accept":     {"application/json"},
	}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return h
}

// call sends one API request. 429 and 503 throttle the provider.
func (p *Provider) call(ctx context.Context, method, path string, body any, token string) (*provider.Reply, error) {
	p.mu.Lock()
	base := p.base
	p.mu.Unlock()
	c := provider.Call{Method: method, URL: base + path, Header: p.headers(token)}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		c.Body = raw
		c.Header.Set("Content-Type", "application/json")
	}
	r, err := p.c.Do(ctx, c)
	if err != nil {
		return nil, err
	}
	switch r.Status {
	case http.StatusTooManyRequests:
		return nil, p.c.ThrottleFor(r.Header, "rate limit")
	case http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
		return nil, p.c.ThrottleFor(r.Header, "unavailable")
	}
	return r, nil
}

type loginResponse struct {
	Token   string `json:"token"`
	BaseURL string `json:"base_url"`
	User    struct {
		AllowedDownloads int  `json:"allowed_downloads"`
		VIP              bool `json:"vip"`
	} `json:"user"`
}

// login gets a token for the account and remembers it.
func (p *Provider) login(ctx context.Context) (provider.AccountStatus, error) {
	p.mu.Lock()
	username, password := p.username, p.password
	p.mu.Unlock()

	r, err := p.call(ctx, http.MethodPost, "/login", map[string]string{"username": username, "password": password}, "")
	if err != nil {
		return provider.AccountStatus{}, err
	}
	if r.Status == http.StatusUnauthorized {
		p.mu.Lock()
		// Only if the account was not changed while this was in flight.
		if p.username == username && p.password == password {
			p.refused = true
		}
		p.mu.Unlock()
		return provider.AccountStatus{}, provider.ErrBadCredentials
	}
	if r.Status < 200 || r.Status > 299 {
		return provider.AccountStatus{}, &provider.StatusError{Provider: Name, Status: r.Status}
	}
	var resp loginResponse
	if err := json.Unmarshal(r.Body, &resp); err != nil || resp.Token == "" {
		return provider.AccountStatus{}, fmt.Errorf("%s: unexpected answer to the login", Name)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.username != username || p.password != password {
		return provider.AccountStatus{}, fmt.Errorf("%s: the account changed during the login", Name)
	}
	p.token, p.vip = resp.Token, resp.User.VIP
	p.tokenExp = tokenExpiry(resp.Token, p.now())
	// Later requests go to the host the login names. Only the two
	// documented hosts are accepted.
	if !p.fixed && (resp.BaseURL == defaultHost || resp.BaseURL == vipHost) {
		p.base = "https://" + resp.BaseURL + apiPath
	}
	return provider.AccountStatus{DailyDownloads: resp.User.AllowedDownloads, VIP: resp.User.VIP}, nil
}

// tokenExpiry reads the expiry out of the login token (a JWT), leaving a
// few minutes' margin. The token is not verified: this only decides when
// to log in again, and a wrong guess is corrected by the next 401.
func tokenExpiry(token string, now time.Time) time.Time {
	fallback := now.Add(tokenLifetime)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return fallback
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fallback
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp == 0 {
		return fallback
	}
	exp := time.Unix(claims.Exp, 0).Add(-5 * time.Minute)
	if exp.Before(now) || exp.After(now.Add(7*24*time.Hour)) {
		return fallback
	}
	return exp
}

// currentToken returns a usable token, logging in when there is none.
func (p *Provider) currentToken(ctx context.Context) (string, error) {
	if ok, reason := p.Ready(); !ok {
		return "", fmt.Errorf("%w: %s", provider.ErrNotReady, reason)
	}
	p.mu.Lock()
	token, exp := p.token, p.tokenExp
	p.mu.Unlock()
	if token != "" && p.now().Before(exp) {
		return token, nil
	}
	if _, err := p.login(ctx); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token, nil
}

// ── Search ────────────────────────────────────────────────────────────────

// flex reads a value the API sends as a number, a numeric string, null or
// (in its own examples) an empty object. Anything not a number is zero.
type flex int

func (f *flex) UnmarshalJSON(b []byte) error {
	n, _ := strconv.Atoi(strings.Trim(strings.TrimSpace(string(b)), `"`))
	*f = flex(n)
	return nil
}

// flexBool reads a flag the API may send as a boolean, null or an object.
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	*f = flexBool(strings.TrimSpace(string(b)) == "true")
	return nil
}

type searchResponse struct {
	Data []struct {
		Attributes struct {
			Language          string   `json:"language"`
			DownloadCount     flex     `json:"download_count"`
			HearingImpaired   flexBool `json:"hearing_impaired"`
			ForeignPartsOnly  flexBool `json:"foreign_parts_only"`
			AITranslated      flexBool `json:"ai_translated"`
			MachineTranslated flexBool `json:"machine_translated"`
			Release           string   `json:"release"`
			URL               string   `json:"url"`
			Feature           struct {
				Year          flex   `json:"year"`
				Title         string `json:"title"`
				MovieName     string `json:"movie_name"`
				ParentTitle   string `json:"parent_title"`
				SeasonNumber  flex   `json:"season_number"`
				EpisodeNumber flex   `json:"episode_number"`
			} `json:"feature_details"`
			Files []struct {
				FileID flex `json:"file_id"`
			} `json:"files"`
		} `json:"attributes"`
	} `json:"data"`
}

// digits returns the number in an external ID ("tt0133093" → "133093"),
// or "" when there is none. The API takes IDs as plain integers.
func digits(id string) string {
	id = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(id)), "tt")
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// searchParams builds the /subtitles query. byID reports whether the
// video was named by an external ID rather than its title. For an
// episode, the IDs in a query are the series', so they go in the
// "parent" parameters.
func searchParams(q provider.Query) (params url.Values, byID bool) {
	params = url.Values{
		"languages": {strings.ToLower(q.Language.String())},
		// Machine translations are left out by default; ask the same
		// for AI ones.
		"ai_translated": {"exclude"},
	}
	imdb, tmdb := digits(q.IMDBID), digits(q.TMDBID)
	idKey := map[bool][2]string{false: {"imdb_id", "tmdb_id"}, true: {"parent_imdb_id", "parent_tmdb_id"}}[q.MediaType == provider.Episode]
	switch {
	case imdb != "":
		params.Set(idKey[0], imdb)
		byID = true
	case tmdb != "":
		params.Set(idKey[1], tmdb)
		byID = true
	default:
		params.Set("query", strings.ToLower(strings.TrimSpace(q.Title)))
		if q.MediaType == provider.Movie && q.Year > 0 {
			params.Set("year", strconv.Itoa(q.Year))
		}
	}
	if q.MediaType == provider.Episode {
		params.Set("type", "episode")
		params.Set("season_number", strconv.Itoa(q.Season))
		params.Set("episode_number", strconv.Itoa(q.Episode))
	} else {
		params.Set("type", "movie")
	}
	return params, byID
}

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, q provider.Query) ([]provider.Subtitle, error) {
	if !q.MediaType.Valid() {
		return nil, nil
	}
	if q.MediaType == provider.Episode && (q.Season < 0 || q.Episode <= 0) {
		return nil, fmt.Errorf("%s: season and episode are required", Name)
	}
	if ok, reason := p.Ready(); !ok {
		return nil, fmt.Errorf("%w: %s", provider.ErrNotReady, reason)
	}
	params, byID := searchParams(q)
	if !byID && params.Get("query") == "" {
		return nil, nil
	}

	// Searching needs only the API key, except on the VIP host, which
	// wants the token on every request.
	token := ""
	p.mu.Lock()
	if p.vip {
		token = p.token
	}
	p.mu.Unlock()

	// Encode sorts the parameters by name; with lower-case values that
	// is the form the API answers without a redirect.
	r, err := p.call(ctx, http.MethodGet, "/subtitles?"+params.Encode(), nil, token)
	if err != nil {
		return nil, err
	}
	if r.Status < 200 || r.Status > 299 {
		return nil, &provider.StatusError{Provider: Name, Status: r.Status}
	}
	var resp searchResponse
	if err := json.Unmarshal(r.Body, &resp); err != nil {
		return nil, fmt.Errorf("%s: unexpected response: %w", Name, err)
	}

	out := make([]provider.Subtitle, 0, len(resp.Data))
	for _, d := range resp.Data {
		a := d.Attributes
		// A subtitle split over several files (one per disc) cannot be
		// saved as one file beside one video.
		if a.AITranslated || a.MachineTranslated || len(a.Files) != 1 || a.Files[0].FileID <= 0 {
			continue
		}
		lang, err := language.Parse(a.Language)
		if err != nil {
			continue
		}
		s := provider.Subtitle{
			Provider:        Name,
			ID:              strconv.Itoa(int(a.Files[0].FileID)),
			Language:        lang,
			HearingImpaired: bool(a.HearingImpaired),
			// "Foreign parts only" on a hearing-impaired subtitle is a
			// mislabel, not a forced track.
			Forced:        bool(a.ForeignPartsOnly) && !bool(a.HearingImpaired),
			Title:         a.Feature.Title,
			Year:          int(a.Feature.Year),
			MatchedByID:   byID,
			DownloadCount: int(a.DownloadCount),
			PageURL:       a.URL,
		}
		if s.Title == "" {
			s.Title = a.Feature.MovieName
		}
		if q.MediaType == provider.Episode {
			if a.Feature.ParentTitle != "" {
				s.Title = a.Feature.ParentTitle
			}
			s.Season, s.Episode = int(a.Feature.SeasonNumber), int(a.Feature.EpisodeNumber)
			// The year of an episode is when it aired, not the series'.
			s.Year = 0
		}
		if rel := strings.TrimSpace(a.Release); rel != "" {
			s.Releases = []string{rel}
		}
		out = append(out, s)
	}
	return out, nil
}

// ── Download ──────────────────────────────────────────────────────────────

type downloadResponse struct {
	Link         string `json:"link"`
	FileName     string `json:"file_name"`
	Remaining    *int   `json:"remaining"`
	ResetTimeUTC string `json:"reset_time_utc"`
}

// resetTime is when the quota in a download answer resets.
func (p *Provider) resetTime(d downloadResponse) time.Time {
	now := p.now()
	t, err := time.Parse(time.RFC3339, d.ResetTimeUTC)
	if err != nil || !t.After(now) || t.After(now.Add(48*time.Hour)) {
		return now.Add(quotaFallback)
	}
	return t
}

// Download implements provider.Provider. The ID is the file ID from a
// search. Asking for the link is what counts against the daily quota.
func (p *Provider) Download(ctx context.Context, id string) (*provider.File, error) {
	fileID, err := strconv.Atoi(id)
	if !provider.ValidID(id) || err != nil || fileID <= 0 {
		return nil, provider.ErrInvalidID
	}

	var r *provider.Reply
	for attempt := 0; ; attempt++ {
		token, err := p.currentToken(ctx)
		if err != nil {
			return nil, err
		}
		r, err = p.call(ctx, http.MethodPost, "/download", map[string]any{"file_id": fileID, "sub_format": "srt"}, token)
		if err != nil {
			return nil, err
		}
		if r.Status != http.StatusUnauthorized || attempt > 0 {
			break
		}
		// The token ran out early: log in once more and try again.
		p.mu.Lock()
		if p.token == token {
			p.token = ""
		}
		p.mu.Unlock()
	}

	var d downloadResponse
	_ = json.Unmarshal(r.Body, &d)
	switch {
	case r.Status == http.StatusNotAcceptable:
		return nil, p.c.ThrottleUntil(p.resetTime(d), "daily download limit reached")
	case r.Status == http.StatusNotFound || r.Status == http.StatusGone:
		return nil, provider.ErrNotFound
	case r.Status < 200 || r.Status > 299:
		return nil, &provider.StatusError{Provider: Name, Status: r.Status}
	case d.Link == "":
		return nil, fmt.Errorf("%s: the download answer has no link", Name)
	}
	link, err := url.Parse(d.Link)
	if err != nil || link.Host == "" || (link.Scheme != "https" && !p.fixed) {
		return nil, fmt.Errorf("%s: the download link is not an https address", Name)
	}

	file, err := p.c.Do(ctx, provider.Call{
		URL: d.Link, MaxBytes: provider.MaxDownloadBytes,
		Header: http.Header{"User-Agent": {userAgent()}},
	})
	// That was the last download of the day: stop asking until the reset.
	// Set after the file is fetched, which the throttle would refuse.
	if d.Remaining != nil && *d.Remaining <= 0 {
		_ = p.c.ThrottleUntil(p.resetTime(d), "daily download limit reached")
	}
	if err != nil {
		return nil, err
	}
	switch {
	case file.Status == http.StatusNotFound || file.Status == http.StatusGone:
		return nil, provider.ErrNotFound
	case file.Status < 200 || file.Status > 299:
		return nil, &provider.StatusError{Provider: Name, Status: file.Status}
	case len(file.Body) == 0:
		return nil, errors.New(Name + ": the subtitle file is empty")
	}
	return &provider.File{Name: d.FileName, Data: file.Body}, nil
}
