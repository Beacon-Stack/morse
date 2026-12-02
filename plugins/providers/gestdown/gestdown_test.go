package gestdown

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/beacon-stack/morse/internal/core/provider"
)

const breakingBadID = "1WLU6zJky4nlJQa5oojv5R"

// fake is a stand-in for api.gestdown.info. subtitles.json is a real
// response for Breaking Bad S01E01 in English.
type fake struct {
	mu    sync.Mutex
	paths []string
	// overrides maps a path to a status code to return instead.
	overrides map[string]int
}

func (f *fake) handler(t *testing.T) http.Handler {
	t.Helper()
	subs, err := os.ReadFile("testdata/subtitles.json")
	if err != nil {
		t.Fatal(err)
	}
	const shows = `{"shows":[
	  {"id":"` + breakingBadID + `","name":"Breaking Bad","nbSeasons":5,"seasons":[1,2,3,4,5],"tvDbId":81189,"tmdbId":1396,"slug":"breaking-bad"},
	  {"id":"0QAbtB5xsbRLq53fZWUtWf","name":"Breaking Bad Minisodes","nbSeasons":1,"seasons":[1],"tvDbId":null,"tmdbId":337563,"slug":"breaking-bad-minisodes"}]}`
	const offices = `{"shows":[
	  {"id":"uk","name":"The Office (UK)","tvDbId":78107},
	  {"id":"us","name":"The Office (US)","tvDbId":73244},
	  {"id":"au","name":"The Office (AU)","tvDbId":453455}]}`

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		status := f.overrides[r.URL.Path]
		f.mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "Morse/") {
			t.Errorf("User-Agent = %q; want it to identify Morse", r.Header.Get("User-Agent"))
		}
		if status != 0 {
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "120")
			}
			w.WriteHeader(status)
			return
		}
		switch r.URL.Path {
		case "/shows/external/tvdb/81189":
			_, _ = w.Write([]byte(`{"shows":[{"id":"` + breakingBadID + `","name":"Breaking Bad","tvDbId":81189}]}`))
		case "/shows/search/Breaking Bad":
			_, _ = w.Write([]byte(shows))
		case "/shows/search/The Office", "/shows/search/The Office (US)":
			_, _ = w.Write([]byte(offices))
		case "/subtitles/get/" + breakingBadID + "/1/1/en":
			_, _ = w.Write(subs)
		case "/subtitles/get/us/2/3/en":
			_, _ = w.Write([]byte(`{"matchingSubtitles":[],"episode":{"season":2,"number":3,"show":"The Office (US)"}}`))
		case "/subtitles/download/3Df15bUM1njyzL2GHv0PaX":
			w.Header().Set("Content-Type", "text/srt")
			w.Header().Set("Content-Disposition", `attachment; filename=Breaking.Bad.S01E01.0tv.en.srt`)
			_, _ = w.Write([]byte("1\r\n00:00:01,000 --> 00:00:02,000\r\nHello\r\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`"Couldn't find show"`))
		}
	})
}

func (f *fake) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func newTest(t *testing.T) (*Provider, *fake) {
	t.Helper()
	f := &fake{overrides: map[string]int{}}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	// A plain client: the SSRF-safe default refuses 127.0.0.1.
	return New(srv.Client(), srv.URL), f
}

func episode(title, tvdb string, season, ep int) provider.Query {
	return provider.Query{MediaType: provider.Episode, Title: title, TVDBID: tvdb, Season: season, Episode: ep, Language: "en"}
}

func TestSearch_ByTVDBID(t *testing.T) {
	p, f := newTest(t)
	got, err := p.Search(context.Background(), episode("Whatever The Caller Calls It", "81189", 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("got %d subtitles; the real response has 6 completed ones", len(got))
	}
	first := got[0]
	if first.Provider != Name || first.ID != "3Df15bUM1njyzL2GHv0PaX" || first.Language != "en" {
		t.Errorf("first = %+v", first)
	}
	if !first.MatchedByID || first.Title != "Breaking Bad" || first.Season != 1 || first.Episode != 1 {
		t.Errorf("identity fields wrong: %+v", first)
	}
	if first.DownloadCount != 441 || first.HearingImpaired {
		t.Errorf("count/HI wrong: %+v", first)
	}
	// "Bluray-CtrlHD" with qualities 720p and 1080p becomes three release
	// descriptions, so a 1080p BluRay CtrlHD video matches on resolution too.
	var ctrl *provider.Subtitle
	for i := range got {
		if got[i].ID == "7pITDyCIW4ERbIkDKRxVKe" || strings.Contains(strings.Join(got[i].Releases, "|"), "CtrlHD") {
			ctrl = &got[i]
		}
	}
	if ctrl == nil {
		t.Fatal("the Bluray-CtrlHD subtitle is missing")
	}
	want := []string{"Bluray-CtrlHD", "Bluray-CtrlHD 720p", "Bluray-CtrlHD 1080p"}
	if strings.Join(ctrl.Releases, "|") != strings.Join(want, "|") {
		t.Errorf("releases = %q; want %q", ctrl.Releases, want)
	}
	// The show was found by ID, so no title search was needed.
	for _, path := range f.requested() {
		if strings.HasPrefix(path, "/shows/search/") {
			t.Errorf("unexpected title search %q when a TVDB ID was given", path)
		}
	}
}

func TestSearch_ByTitle(t *testing.T) {
	p, _ := newTest(t)
	got, err := p.Search(context.Background(), episode("Breaking Bad", "", 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[0].MatchedByID {
		t.Fatalf("got %d subtitles, MatchedByID=%v; want 6 found by title", len(got), len(got) > 0 && got[0].MatchedByID)
	}
}

// "Breaking Bad" must pick the series, not "Breaking Bad Minisodes"; and
// the show lookup is cached, so a second episode costs one request.
func TestSearch_ShowIsCached(t *testing.T) {
	p, f := newTest(t)
	for range 2 {
		if _, err := p.Search(context.Background(), episode("Breaking Bad", "", 1, 1)); err != nil {
			t.Fatal(err)
		}
	}
	searches := 0
	for _, path := range f.requested() {
		if strings.HasPrefix(path, "/shows/search/") {
			searches++
		}
	}
	if searches != 1 {
		t.Errorf("show searched %d times; want 1 (cached)", searches)
	}
}

// Fetching subtitles for the wrong series is worse than fetching none.
func TestSearch_AmbiguousTitleMatchesNothing(t *testing.T) {
	p, f := newTest(t)
	got, err := p.Search(context.Background(), episode("The Office", "", 2, 3))
	if err != nil || len(got) != 0 {
		t.Fatalf("ambiguous title: got %d subtitles, err %v; want none", len(got), err)
	}
	for _, path := range f.requested() {
		if strings.HasPrefix(path, "/subtitles/") {
			t.Errorf("requested %q for an ambiguous show", path)
		}
	}
	// The exact name disambiguates.
	if _, err := p.Search(context.Background(), episode("The Office (US)", "", 2, 3)); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, path := range f.requested() {
		if path == "/subtitles/get/us/2/3/en" {
			found = true
		}
	}
	if !found {
		t.Errorf("exact name did not resolve to the US show; requests: %v", f.requested())
	}
}

func TestSearch_UnknownShowAndUnknownID(t *testing.T) {
	p, _ := newTest(t)
	got, err := p.Search(context.Background(), episode("No Such Show", "", 1, 1))
	if err != nil || got != nil {
		t.Fatalf("unknown show: %v, %v; want nil, nil", got, err)
	}
	// Unknown TVDB ID falls back to the title.
	got, err = p.Search(context.Background(), episode("Breaking Bad", "999999", 1, 1))
	if err != nil || len(got) != 6 {
		t.Fatalf("unknown ID with a good title: %d subtitles, err %v; want 6", len(got), err)
	}
	if got[0].MatchedByID {
		t.Error("a title fallback must not be reported as an ID match")
	}
}

func TestSearch_MoviesUnsupported(t *testing.T) {
	p, f := newTest(t)
	if p.Supports(provider.Movie) || !p.Supports(provider.Episode) {
		t.Fatal("Gestdown covers episodes only")
	}
	got, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "Heat", Language: "en"})
	if err != nil || got != nil || len(f.requested()) != 0 {
		t.Fatalf("movie search: %v, %v, %d requests; want nothing sent", got, err, len(f.requested()))
	}
}

func TestSearch_RateLimitThrottlesProvider(t *testing.T) {
	p, f := newTest(t)
	f.overrides["/shows/external/tvdb/81189"] = http.StatusTooManyRequests

	_, err := p.Search(context.Background(), episode("Breaking Bad", "81189", 1, 1))
	var throttled *provider.ThrottledError
	if !errors.As(err, &throttled) {
		t.Fatalf("err = %v; want a ThrottledError", err)
	}
	if p.ThrottledUntil().IsZero() {
		t.Fatal("provider should report itself throttled")
	}
	// While throttled, nothing more is sent.
	before := len(f.requested())
	if _, err := p.Search(context.Background(), episode("Breaking Bad", "", 1, 1)); !errors.As(err, &throttled) {
		t.Fatalf("second search err = %v; want a ThrottledError", err)
	}
	if len(f.requested()) != before {
		t.Error("a request was sent while the provider was throttled")
	}
}

func TestSearch_ServerError(t *testing.T) {
	p, f := newTest(t)
	f.overrides["/shows/external/tvdb/81189"] = http.StatusInternalServerError
	_, err := p.Search(context.Background(), episode("Breaking Bad", "81189", 1, 1))
	var se *provider.StatusError
	if !errors.As(err, &se) || se.Status != 500 {
		t.Fatalf("err = %v; want a StatusError 500", err)
	}
}

func TestDownload(t *testing.T) {
	p, _ := newTest(t)
	f, err := p.Download(context.Background(), "3Df15bUM1njyzL2GHv0PaX")
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "Breaking.Bad.S01E01.0tv.en.srt" || !strings.Contains(string(f.Data), "-->") {
		t.Errorf("file = %q, %d bytes", f.Name, len(f.Data))
	}
	if _, err := p.Download(context.Background(), "doesNotExist"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("missing subtitle err = %v; want ErrNotFound", err)
	}
}

// IDs come in through Morse's API; one that could change the request URL
// must never be sent.
func TestDownload_RejectsUnsafeIDs(t *testing.T) {
	p, f := newTest(t)
	for _, id := range []string{"", "../shows/search/x", "a/b", "a?b=c", "a%2Fb", "a b", strings.Repeat("a", 65)} {
		if _, err := p.Download(context.Background(), id); !errors.Is(err, provider.ErrInvalidID) {
			t.Errorf("Download(%q) err = %v; want ErrInvalidID", id, err)
		}
	}
	if n := len(f.requested()); n != 0 {
		t.Errorf("%d requests were sent for unsafe IDs: %v", n, f.requested())
	}
}
