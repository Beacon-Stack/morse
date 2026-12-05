package opensubtitles

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
)

type seen struct {
	Method, Path, Query, APIKey, Auth, UA string
	Body                                  map[string]any
}

// fakeAPI stands in for OpenSubtitles. Handlers can be swapped per test.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	calls    []seen
	login    func(w http.ResponseWriter)
	download func(w http.ResponseWriter, n int)
	search   string // fixture file
	nDown    int
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newFake(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, search: "search_movie.json"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			APIKey: r.Header.Get("Api-Key"), Auth: r.Header.Get("Authorization"), UA: r.Header.Get("User-Agent")}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &s.Body)
		f.mu.Lock()
		f.calls = append(f.calls, s)
		login, download, search := f.login, f.download, f.search
		if r.URL.Path == "/download" {
			f.nDown++
		}
		n := f.nDown
		f.mu.Unlock()
		switch r.URL.Path {
		case "/login":
			if login != nil {
				login(w)
				return
			}
			_, _ = w.Write(fixture(t, "login.json"))
		case "/subtitles":
			_, _ = w.Write(fixture(t, search))
		case "/download":
			if download != nil {
				download(w, n)
				return
			}
			var d map[string]any
			_ = json.Unmarshal(fixture(t, "download.json"), &d)
			d["link"] = f.srv.URL + "/file/sub.srt"
			_ = json.NewEncoder(w).Encode(d)
		case "/file/sub.srt":
			_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nHello.\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) seen(path string) []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []seen
	for _, c := range f.calls {
		if c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAPI) provider() *Provider {
	p := New(f.srv.Client(), f.srv.URL, "app-key")
	p.SetAccount("someone", "hunter2")
	return p
}

func TestReady(t *testing.T) {
	p := New(nil, "", "")
	if BuiltinAPIKey == "" {
		if ok, reason := p.Ready(); ok || !strings.Contains(reason, "API key") {
			t.Fatalf("no key: Ready = %v %q, want not ready for lack of an API key", ok, reason)
		}
	}
	p = New(nil, "", "k")
	if ok, reason := p.Ready(); ok || !strings.Contains(reason, "account") {
		t.Fatalf("no account: Ready = %v %q", ok, reason)
	}
	if _, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, Title: "x", Language: "en"}); !errors.Is(err, provider.ErrNotReady) {
		t.Fatalf("search without an account: %v, want ErrNotReady", err)
	}
	p.SetAccount("u", "p")
	if ok, _ := p.Ready(); !ok {
		t.Fatal("key and account set: want ready")
	}
	if u, ok := p.Account(); u != "u" || !ok {
		t.Fatalf("Account = %q %v", u, ok)
	}
}

func TestSearchMovie(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	subs, err := p.Search(context.Background(), provider.Query{
		MediaType: provider.Movie, Title: "The Matrix", Year: 1999, IMDBID: "tt0133093", TMDBID: "603", Language: "en",
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.seen("/subtitles")
	if len(calls) != 1 {
		t.Fatalf("search calls = %d", len(calls))
	}
	// Sorted by name, IMDb ID as a plain number, no title when an ID is known.
	if want := "ai_translated=exclude&imdb_id=133093&languages=en&type=movie"; calls[0].Query != want {
		t.Errorf("query = %s\n want %s", calls[0].Query, want)
	}
	if calls[0].APIKey != "app-key" || calls[0].Auth != "" || !strings.HasPrefix(calls[0].UA, "Morse v") {
		t.Errorf("headers = %+v, want the API key, no token and a 'Morse v…' user agent", calls[0])
	}
	if len(f.seen("/login")) != 0 {
		t.Error("a search must not log in: only downloads need the account")
	}

	// The AI and machine translations and the two-file subtitle are
	// dropped; the pt-BR one is returned for the caller to filter.
	if len(subs) != 4 {
		t.Fatalf("got %d subtitles, want 4: %+v", len(subs), subs)
	}
	first := subs[0]
	if first.ID != "1001" || first.Provider != Name || first.Language != "en" || !first.MatchedByID ||
		first.Title != "The Matrix" || first.Year != 1999 || first.DownloadCount != 1200 ||
		len(first.Releases) != 1 || first.Releases[0] != "The.Matrix.1999.1080p.BluRay.x264-GROUP" || first.PageURL == "" {
		t.Errorf("first = %+v", first)
	}
	if !subs[1].HearingImpaired || subs[1].DownloadCount != 87 {
		t.Errorf("second = %+v, want hearing impaired with the count read from a string", subs[1])
	}
	if !subs[2].Forced {
		t.Errorf("third = %+v, want forced", subs[2])
	}
	if subs[3].Language != language.Code("pt-br") {
		t.Errorf("fourth language = %q, want pt-br", subs[3].Language)
	}
	for _, s := range subs {
		if !provider.ValidID(s.ID) {
			t.Errorf("ID %q is not a valid provider ID", s.ID)
		}
	}
}

func TestSearchParams(t *testing.T) {
	cases := []struct {
		name string
		q    provider.Query
		want string
		byID bool
	}{
		{"episode by series IMDb", provider.Query{MediaType: provider.Episode, Title: "Castle Rock", IMDBID: "tt6548228", TMDBID: "71116", Season: 1, Episode: 3, Language: "en"},
			"ai_translated=exclude&episode_number=3&languages=en&parent_imdb_id=6548228&season_number=1&type=episode", true},
		{"episode by series TMDB", provider.Query{MediaType: provider.Episode, Title: "Castle Rock", TMDBID: "71116", Season: 1, Episode: 3, Language: "pt-br"},
			"ai_translated=exclude&episode_number=3&languages=pt-br&parent_tmdb_id=71116&season_number=1&type=episode", true},
		{"movie by TMDB", provider.Query{MediaType: provider.Movie, Title: "The Matrix", TMDBID: "603", Language: "en"},
			"ai_translated=exclude&languages=en&tmdb_id=603&type=movie", true},
		{"movie by title", provider.Query{MediaType: provider.Movie, Title: " The Matrix ", Year: 1999, IMDBID: "junk", Language: "en"},
			"ai_translated=exclude&languages=en&query=the+matrix&type=movie&year=1999", false},
		{"episode by title", provider.Query{MediaType: provider.Episode, Title: "Castle Rock", Year: 2018, Season: 1, Episode: 3, Language: "en"},
			"ai_translated=exclude&episode_number=3&languages=en&query=castle+rock&season_number=1&type=episode", false},
	}
	for _, c := range cases {
		params, byID := searchParams(c.q)
		if got := params.Encode(); got != c.want || byID != c.byID {
			t.Errorf("%s:\n got %s (byID %v)\nwant %s (byID %v)", c.name, got, byID, c.want, c.byID)
		}
	}
}

func TestSearchEpisode(t *testing.T) {
	f := newFake(t)
	f.search = "search_episode.json"
	subs, err := f.provider().Search(context.Background(), provider.Query{
		MediaType: provider.Episode, Title: "Castle Rock", TMDBID: "71116", Season: 1, Episode: 3, Language: "en",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0].Title != "Castle Rock" || subs[0].Season != 1 || subs[0].Episode != 3 || subs[0].Year != 0 || subs[0].ID != "2001" {
		t.Fatalf("subs = %+v, want the series title, S01E03 and no year", subs)
	}
}

func TestDownload(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()

	file, err := p.Download(ctx, "1001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(file.Data), "Hello.") || file.Name != "castle.rock.s01e03.webrip.x264-tbs.ettv.-eng.ro.srt" {
		t.Fatalf("file = %q %q", file.Name, file.Data)
	}
	logins, downloads := f.seen("/login"), f.seen("/download")
	if len(logins) != 1 || logins[0].Body["username"] != "someone" || logins[0].Body["password"] != "hunter2" || logins[0].APIKey != "app-key" {
		t.Fatalf("logins = %+v", logins)
	}
	if len(downloads) != 1 || downloads[0].Body["file_id"] != float64(1001) || !strings.HasPrefix(downloads[0].Auth, "Bearer eyJ") {
		t.Fatalf("downloads = %+v, want file_id 1001 with the login token", downloads)
	}
	// The account's password and token go to the API only, never with
	// the request for the file itself.
	for _, c := range f.seen("/file/sub.srt") {
		if c.Auth != "" || c.APIKey != "" {
			t.Fatalf("the file request carried credentials: %+v", c)
		}
	}

	// A second download reuses the token.
	if _, err := p.Download(ctx, "1002"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.seen("/login")); n != 1 {
		t.Fatalf("logins after two downloads = %d, want 1", n)
	}

	for _, bad := range []string{"", "abc", "12/3", "-4", "0", "../1"} {
		if _, err := p.Download(ctx, bad); !errors.Is(err, provider.ErrInvalidID) {
			t.Errorf("Download(%q) = %v, want ErrInvalidID", bad, err)
		}
	}
}

func TestDownload_ExpiredTokenLogsInAgainOnce(t *testing.T) {
	f := newFake(t)
	f.download = func(w http.ResponseWriter, n int) {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"link":"` + f.srv.URL + `/file/sub.srt","file_name":"a.srt","remaining":5}`))
	}
	if _, err := f.provider().Download(context.Background(), "1001"); err != nil {
		t.Fatal(err)
	}
	if l, d := len(f.seen("/login")), len(f.seen("/download")); l != 2 || d != 2 {
		t.Fatalf("logins %d, downloads %d; want 2 and 2", l, d)
	}

	// A token refused twice is an error, not a loop.
	f2 := newFake(t)
	f2.download = func(w http.ResponseWriter, _ int) { w.WriteHeader(http.StatusUnauthorized) }
	var se *provider.StatusError
	if _, err := f2.provider().Download(context.Background(), "1001"); !errors.As(err, &se) || se.Status != 401 {
		t.Fatalf("err = %v, want HTTP 401", err)
	}
	if d := len(f2.seen("/download")); d != 2 {
		t.Fatalf("downloads = %d, want 2", d)
	}
}

func TestDownload_QuotaSpentThrottlesUntilReset(t *testing.T) {
	// The throttle is kept against the real clock, so the reset time has
	// to be in the real future.
	now := time.Now().UTC()
	reset := now.Add(7 * time.Hour)

	// 406: the quota was already gone.
	f := newFake(t)
	f.download = func(w http.ResponseWriter, _ int) {
		w.WriteHeader(http.StatusNotAcceptable)
		_, _ = w.Write([]byte(`{"requests":21,"remaining":-1,"message":"You have downloaded your allowed 20 subtitles for 24h.","reset_time_utc":"` + reset.Format("2006-01-02T15:04:05.000Z") + `"}`))
	}
	p := f.provider()
	p.now = func() time.Time { return now }
	var th *provider.ThrottledError
	_, err := p.Download(context.Background(), "1001")
	if !errors.As(err, &th) || !strings.Contains(th.Reason, "daily download limit") {
		t.Fatalf("err = %v, want a daily-limit throttle", err)
	}
	if until := p.ThrottledUntil(); until.IsZero() {
		t.Fatal("the provider is not throttled after a 406")
	}
	if _, err := p.Search(context.Background(), provider.Query{MediaType: provider.Movie, TMDBID: "603", Language: "en"}); !errors.As(err, &th) {
		t.Fatalf("search while throttled = %v, want throttled", err)
	}
	if n := len(f.seen("/subtitles")); n != 0 {
		t.Fatalf("%d searches were sent while throttled", n)
	}

	// The last allowed download succeeds, and then the provider waits.
	f2 := newFake(t)
	f2.download = func(w http.ResponseWriter, _ int) {
		_, _ = w.Write([]byte(`{"link":"` + f2.srv.URL + `/file/sub.srt","file_name":"a.srt","remaining":0,"reset_time_utc":"` + time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339) + `"}`))
	}
	p2 := f2.provider()
	if _, err := p2.Download(context.Background(), "1001"); err != nil {
		t.Fatalf("the last download of the day failed: %v", err)
	}
	until := p2.ThrottledUntil()
	if d := time.Until(until); d < 2*time.Hour || d > 4*time.Hour {
		t.Fatalf("throttled until %v, want about three hours from now", until)
	}
}

func TestLogin_BadCredentialsAreNotSentAgain(t *testing.T) {
	f := newFake(t)
	f.login = func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) }
	p := f.provider()
	if _, err := p.SignIn(context.Background()); !errors.Is(err, provider.ErrBadCredentials) {
		t.Fatalf("SignIn = %v, want ErrBadCredentials", err)
	}
	if ok, reason := p.Ready(); ok || !strings.Contains(reason, "refused") {
		t.Fatalf("Ready = %v %q, want not ready after a refusal", ok, reason)
	}
	if _, err := p.Download(context.Background(), "1001"); !errors.Is(err, provider.ErrNotReady) {
		t.Fatalf("Download = %v, want ErrNotReady", err)
	}
	if n := len(f.seen("/login")); n != 1 {
		t.Fatalf("logins = %d, want 1: refused credentials must not be retried", n)
	}

	// Entering the account again clears the refusal.
	f.mu.Lock()
	f.login = nil
	f.mu.Unlock()
	p.SetAccount("someone", "correct")
	st, err := p.SignIn(context.Background())
	if err != nil || st.DailyDownloads != 100 || st.VIP {
		t.Fatalf("SignIn = %+v %v, want 100 downloads a day from the documented example", st, err)
	}
}

func TestErrorsDoNotCarryThePassword(t *testing.T) {
	f := newFake(t)
	f.login = func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }
	p := f.provider()
	_, err := p.SignIn(context.Background())
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "app-key") {
		t.Fatalf("err = %v, want an error without the password or key", err)
	}
	f.srv.Close()
	_, err = p.SignIn(context.Background())
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v, want a network error without the password", err)
	}
}

func TestTokenExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if got := tokenExpiry("not-a-jwt", now); !got.Equal(now.Add(tokenLifetime)) {
		t.Errorf("unreadable token: %v", got)
	}
	// {"exp":1700003600}: an hour ahead, minus the margin.
	tok := "x.eyJleHAiOjE3MDAwMDM2MDB9.y"
	if got := tokenExpiry(tok, now); !got.Equal(now.Add(55 * time.Minute)) {
		t.Errorf("exp in an hour: %v, want 55 minutes ahead", got)
	}
	// The documented example token expired in 2020: fall back.
	var login struct{ Token string }
	_ = json.Unmarshal(fixture(t, "login.json"), &login)
	if got := tokenExpiry(login.Token, now); !got.Equal(now.Add(tokenLifetime)) {
		t.Errorf("expired token: %v, want the fallback", got)
	}
}
