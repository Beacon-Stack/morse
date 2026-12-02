package podnapisi

// These tests check Morse's handling of the response shape it ASSUMES
// Podnapisi returns (see the package comment). They do not prove the live
// site behaves this way.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/beacon-stack/morse/internal/core/provider"
)

type fake struct {
	mu      sync.Mutex
	queries []url.Values
	paths   []string
	status  int
}

func newTest(t *testing.T) (*Provider, *fake) {
	t.Helper()
	page1, err := os.ReadFile("testdata/search.json")
	if err != nil {
		t.Fatal(err)
	}
	const page2 = `{"page": 2, "all_pages": 2, "data": [
	  {"id": "AbC1", "language": "en", "flags": [], "url": "", "releases": [], "custom_releases": [],
	   "movie": {"title": "Breaking Bad", "type": "tv-series", "year": 2008, "episode_info": {"season": 1, "episode": 1}}},
	  {"id": "GhI3", "language": "en", "flags": [], "url": "", "releases": ["WEB-DL"], "custom_releases": [],
	   "movie": {"title": "Breaking Bad", "type": "tv-series", "year": null, "episode_info": {"season": 1, "episode": 1}}}]}`

	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.queries = append(f.queries, r.URL.Query())
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		switch {
		case r.URL.Path == "/subtitles/search/advanced":
			if r.Header.Get("Accept") != "application/json" {
				t.Errorf("Accept = %q; the site only returns JSON when asked", r.Header.Get("Accept"))
			}
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(page2))
				return
			}
			_, _ = w.Write(page1)
		case r.URL.Path == "/subtitles/AbC1/download":
			if r.URL.Query().Get("container") != "zip" {
				t.Errorf("download query = %q; want container=zip", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte("PK\x03\x04 fake zip bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return New(srv.Client(), srv.URL+"/subtitles"), f
}

func TestSearch_Episode(t *testing.T) {
	p, f := newTest(t)
	got, err := p.Search(context.Background(), provider.Query{
		MediaType: provider.Episode, Title: "Breaking Bad", Year: 2008, Season: 1, Episode: 1, Language: "en",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Sent parameters.
	q := f.queries[0]
	if q.Get("keywords") != "Breaking Bad" || q.Get("language") != "en" || q.Get("seasons") != "1" ||
		q.Get("episodes") != "1" || q.Get("year") != "2008" {
		t.Errorf("query = %v", q)
	}
	if mt := q["movie_type"]; len(mt) != 2 || mt[0] != "tv-series" || mt[1] != "mini-series" {
		t.Errorf("movie_type = %v; want tv-series and mini-series", mt)
	}

	// Kept: AbC1, DeF2 (page 1), GhI3 (page 2). Dropped: the movie entry,
	// the unsafe ID, and AbC1 repeated on page 2.
	ids := []string{}
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	if strings.Join(ids, ",") != "AbC1,DeF2,GhI3" {
		t.Fatalf("ids = %v; want AbC1, DeF2, GhI3", ids)
	}

	a := got[0]
	if !a.HearingImpaired || a.Title != "Breaking Bad" || a.Year != 2008 || a.Season != 1 || a.Episode != 1 {
		t.Errorf("AbC1 = %+v", a)
	}
	if len(a.Releases) != 2 || !strings.Contains(a.Releases[1], "CtrlHD") {
		t.Errorf("releases must include custom_releases: %v", a.Releases)
	}
	if !strings.HasSuffix(a.PageURL, "/subtitles/en-breaking-bad-2008-S01E01/AbC1") || !strings.HasPrefix(a.PageURL, "http://127.0.0.1") {
		t.Errorf("PageURL = %q; want the relative link made absolute", a.PageURL)
	}

	b := got[1]
	if b.Language != "pt-br" || b.Year != 2008 {
		t.Errorf("DeF2 = %+v; language should normalise and a quoted year should parse", b)
	}
	if b.PageURL != "" {
		t.Errorf("PageURL = %q; a link to another host must be dropped", b.PageURL)
	}

	if got[2].Year != 0 {
		t.Errorf("a null year should read as unknown (0), got %d", got[2].Year)
	}
}

func TestSearch_Movie(t *testing.T) {
	p, f := newTest(t)
	_, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "Heat", Language: "pt-br"})
	if err != nil {
		t.Fatal(err)
	}
	q := f.queries[0]
	if mt := q["movie_type"]; len(mt) != 1 || mt[0] != "movie" {
		t.Errorf("movie_type = %v; want movie", mt)
	}
	if q.Has("seasons") || q.Has("episodes") || q.Has("year") {
		t.Errorf("movie query with no year must not send seasons/episodes/year: %v", q)
	}
	if q.Get("language") != "pt-BR" {
		t.Errorf("language = %q; want pt-BR", q.Get("language"))
	}
}

func TestSearch_StopsAtPageLimit(t *testing.T) {
	// A server that always claims more pages must not be followed forever.
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"page": 1, "all_pages": 999, "data": [{"id": "x` + string(rune('0'+calls)) + `", "language": "en", "movie": {"title": "T", "type": "movie"}}]}`))
	}))
	defer srv.Close()
	p := New(srv.Client(), srv.URL)
	if _, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "T", Language: "en"}); err != nil {
		t.Fatal(err)
	}
	if calls != maxPages {
		t.Errorf("%d pages requested; want the limit of %d", calls, maxPages)
	}
}

func TestSearch_Errors(t *testing.T) {
	p, f := newTest(t)
	f.status = http.StatusTooManyRequests
	_, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "Heat", Language: "en"})
	var throttled *provider.ThrottledError
	if !errors.As(err, &throttled) {
		t.Fatalf("err = %v; want a ThrottledError", err)
	}

	// An empty title sends nothing.
	p2, f2 := newTest(t)
	if got, err := p2.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "  ", Language: "en"}); err != nil || got != nil || len(f2.paths) != 0 {
		t.Fatalf("empty title: %v, %v, %d requests", got, err, len(f2.paths))
	}
}

func TestSearch_UnexpectedShapeIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html>Please enable JavaScript</html>`))
	}))
	defer srv.Close()
	p := New(srv.Client(), srv.URL)
	if _, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "T", Language: "en"}); err == nil {
		t.Fatal("an HTML page instead of JSON must be reported, not read as zero results")
	}
}

func TestDownload(t *testing.T) {
	p, f := newTest(t)
	file, err := p.Download(context.Background(), "AbC1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(file.Data), "PK") {
		t.Errorf("data = %q", file.Data)
	}
	if _, err := p.Download(context.Background(), "nope"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound", err)
	}
	before := len(f.paths)
	for _, id := range []string{"", "../x", "a/b", "a?container=tar"} {
		if _, err := p.Download(context.Background(), id); !errors.Is(err, provider.ErrInvalidID) {
			t.Errorf("Download(%q) err = %v; want ErrInvalidID", id, err)
		}
	}
	if len(f.paths) != before {
		t.Error("a request was sent for an unsafe ID")
	}
}
