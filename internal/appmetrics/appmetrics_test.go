package appmetrics_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/metrics"
	"github.com/beacon-stack/pulse/pkg/sdk"

	"github.com/beacon-stack/morse/internal/api"
	"github.com/beacon-stack/morse/internal/api/middleware"
	"github.com/beacon-stack/morse/internal/api/ws"
	"github.com/beacon-stack/morse/internal/appmetrics"
	"github.com/beacon-stack/morse/internal/config"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/core/wanted"
	"github.com/beacon-stack/morse/internal/events"
	"github.com/beacon-stack/morse/internal/pulse"
	"github.com/beacon-stack/morse/internal/testutil"
	"github.com/beacon-stack/morse/plugins/providers/opensubtitles"
)

const (
	apiKey    = "test-api-key-12345"
	secret    = "the provider password"
	pulseHost = "pulse.internal.example"
)

type env struct {
	ts     *httptest.Server
	db     *sql.DB
	root   string
	fake   *testutil.Provider
	calls  *provider.HTTPMetrics
	lib    *library.Service
	queue  *wanted.Worker
	prober *mediaprobe.Prober
}

// server is Morse wired the way main wires it, with a fake subtitle
// provider next to OpenSubtitles and the queue worker not running: tests
// call queue.Pass themselves.
func server(t *testing.T, auth middleware.AuthSettings) *env {
	t.Helper()
	e := &env{db: testutil.DB(t), root: testutil.MediaRoot(t), fake: testutil.NewProvider()}
	m := metrics.New(metrics.Options{App: "morse", Version: "test", BuildTime: "now"})
	logger := m.WrapLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.DB(e.db, "main")

	bus := events.New(logger)
	hub := ws.NewHub(logger)
	bus.Instrument(m.Registerer())
	hub.Instrument(m.Registerer())
	bus.Subscribe(hub.HandleEvent)
	e.calls = provider.NewHTTPMetrics(m.Registerer())
	openSubs := opensubtitles.New(nil, "", "app-key")
	searchSvc := search.New(logger, e.fake, openSubs)
	searchSvc.Instrument(m.Registerer())
	e.prober = mediaprobe.New(fakeFFprobe(t))
	e.prober.Instrument(m.Registerer())
	profiles := profile.New(e.db)
	e.lib = library.New(e.db, profiles, e.prober, []string{e.root}, bus, logger)
	e.queue = wanted.New(e.lib, searchSvc, bus, logger)
	e.queue.Instrument(m.Registerer())

	appmetrics.Register(m, appmetrics.Deps{
		DB:        e.db,
		Providers: searchSvc.Providers(),
		WSClients: hub.Clients,
		PulseStatus: func() pulse.Status {
			return pulse.Status{State: pulse.StateFailed, URL: "http://" + pulseHost, Error: "no route to " + pulseHost}
		},
		FFprobe:    e.prober.Available,
		MediaRoots: func() int { return 1 },
	})
	if _, err := profiles.Create(context.Background(), profile.Input{
		Name: "Default", Items: []profile.Item{{Language: "en"}}, MinScoreEpisode: 90, MinScoreMovie: 70,
	}); err != nil {
		t.Fatal(err)
	}
	e.ts = httptest.NewServer(api.NewRouter(api.RouterConfig{
		Auth: config.Secret(apiKey), AuthSettings: auth, Logger: logger,
		StartTime: time.Now(), WSHub: hub, Metrics: m,
	}))
	t.Cleanup(e.ts.Close)
	return e
}

// fakeFFprobe stands in for ffprobe: it finds no tracks, and fails on a
// file named broken.
func fakeFFprobe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\ncase \"$*\" in *broken*) exit 1;; esac\necho '{\"streams\":[]}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func (e *env) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := e.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// track asks Morse to look after an episode.
func (e *env) track(t *testing.T, name string, episode int, source string) {
	t.Helper()
	video := testutil.WriteFile(t, filepath.Join(e.root, "tv", name+".mkv"), "video")
	if _, _, err := e.lib.Upsert(context.Background(), library.Request{
		MediaType: provider.Episode, FilePath: video, Title: "Secret Show", Season: 1, Episode: episode, SourceService: source,
	}); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, url string, hdr ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (e *env) scrape(t *testing.T) string {
	t.Helper()
	code, body := get(t, e.ts.URL+"/metrics", "X-Api-Key", apiKey)
	if code != http.StatusOK {
		t.Fatalf("/metrics = %d %s", code, body)
	}
	return body
}

func has(t *testing.T, body string, lines ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		have[line] = true
	}
	for _, want := range lines {
		if !have[want] {
			name, _, _ := strings.Cut(want, "{")
			var near []string
			for line := range have {
				if strings.HasPrefix(line, name) {
					near = append(near, "  "+line)
				}
			}
			t.Errorf("the scrape has no line\n  %s\nlines about it:\n%s", want, strings.Join(near, "\n"))
		}
	}
}

// value reads one series, for figures that move with the clock.
func value(t *testing.T, body, series string) float64 {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
	}
	t.Fatalf("the scrape has no %s", series)
	return 0
}

func near(got, want float64) bool { return got >= want-1 && got <= want+60 }

func TestMetrics_State(t *testing.T) {
	e := server(t, middleware.AuthSettings{})
	stamp := func(ago time.Duration) string { return time.Now().Add(-ago).UTC().Format(time.RFC3339) }
	e.exec(t, `INSERT INTO media_items (id, media_type, source_service, file_path, title, created_at, updated_at) VALUES
		('m1', 'episode', 'pilot', '/data/tv/1.mkv', 'Secret Show', '', ''),
		('m2', 'episode', 'pilot', '/data/tv/2.mkv', 'Secret Show', '', ''),
		('m3', 'movie', 'prism', '/data/movies/3.mkv', 'Secret Film', '', ''),
		('m4', 'movie', 'somebody-elses-script', '/data/movies/4.mkv', 'Secret Film', '', '')`)
	e.exec(t, `INSERT INTO subtitles (id, media_item_id, language, origin, path, created_at) VALUES
		('s1', 'm1', 'en', 'downloaded', '/data/tv/1.en.srt', ''),
		('s2', 'm1', 'de', 'embedded', NULL, ''),
		('s3', 'm2', 'en', 'embedded', NULL, '')`)
	e.exec(t, `INSERT INTO wanted_items (id, media_item_id, language, state, next_search_at, created_at, updated_at) VALUES
		('w1', 'm1', 'fr', 'wanted', ?, ?, ''),
		('w2', 'm2', 'fr', 'wanted', ?, ?, ''),
		('w3', 'm3', 'fr', 'wanted', ?, ?, ''),
		('w4', 'm4', 'fr', 'failed', ?, ?, '')`,
		stamp(10*time.Minute), stamp(48*time.Hour),
		stamp(5*time.Minute), stamp(24*time.Hour),
		stamp(-time.Hour), stamp(time.Hour),
		// Failed: neither due nor waiting, however old.
		stamp(100*time.Hour), stamp(1000*time.Hour))
	e.exec(t, `INSERT INTO history (id, action, created_at) VALUES ('h1', 'downloaded', ''), ('h2', 'downloaded', ''), ('h3', 'failed', '')`)
	e.exec(t, `INSERT INTO blocklist (id, media_item_id, provider, provider_subtitle_id, created_at) VALUES ('b1', 'm1', 'fake', 'x', '')`)
	// An account's password is in the database; it must not come out.
	e.exec(t, `INSERT INTO providers (id, kind, name, settings, created_at, updated_at) VALUES ('p1', 'opensubtitles', 'opensubtitles', ?, '', '')`,
		`{"username":"somebody","password":"`+secret+`"}`)
	get(t, e.ts.URL+"/health")

	body := e.scrape(t)
	has(t, body,
		`morse_videos{app="morse",media_type="episode",source="pilot"} 2`,
		`morse_videos{app="morse",media_type="movie",source="prism"} 1`,
		`morse_videos{app="morse",media_type="movie",source="other"} 1`,
		`morse_videos{app="morse",media_type="movie",source="none"} 0`,
		`morse_subtitles{app="morse",origin="downloaded"} 1`,
		`morse_subtitles{app="morse",origin="embedded"} 2`,
		`morse_subtitles{app="morse",origin="existing"} 0`,
		`morse_wanted_items{app="morse",state="wanted"} 3`,
		`morse_wanted_items{app="morse",state="searching"} 0`,
		`morse_wanted_items{app="morse",state="failed"} 1`,
		`morse_wanted_items{app="morse",state="ignored"} 0`,
		`morse_wanted_due_items{app="morse"} 2`,
		`morse_history_events_total{action="downloaded",app="morse"} 2`,
		`morse_history_events_total{action="failed",app="morse"} 1`,
		`morse_history_events_total{action="deleted",app="morse"} 0`,
		`morse_language_profiles{app="morse"} 1`,
		`morse_language_profile_default_set{app="morse"} 1`,
		`morse_blocklist_entries{app="morse"} 1`,
		`morse_provider_ready{app="morse",provider="fake"} 1`,
		`morse_provider_ready{app="morse",provider="opensubtitles"} 0`,
		`morse_provider_throttled{app="morse",provider="opensubtitles"} 0`,
		`morse_pulse_registration{app="morse",state="failed"} 1`,
		`morse_pulse_registration{app="morse",state="connected"} 0`,
		`morse_websocket_clients{app="morse"} 0`,
		`morse_websocket_dropped_events_total{app="morse"} 0`,
		`morse_ffprobe_available{app="morse"} 1`,
		`morse_media_roots{app="morse"} 1`,
		`morse_queue_last_pass_timestamp_seconds{app="morse"} 0`,
		`beacon_metrics_collect_success{app="morse",collector="library"} 1`,
		`beacon_metrics_collect_success{app="morse",collector="wanted"} 1`,
		`beacon_metrics_collect_success{app="morse",collector="providers"} 1`,
		`beacon_metrics_collect_success{app="morse",collector="pulse"} 1`,
		`beacon_http_requests_total{app="morse",method="GET",route="/health",status="200"} 1`,
		`beacon_db_open_connections{app="morse",db_name="main"} 1`,
	)
	if got := value(t, body, `morse_wanted_oldest_due_age_seconds{app="morse"}`); !near(got, 600) {
		t.Errorf("oldest due age = %v; want about 600", got)
	}
	if got := value(t, body, `morse_wanted_oldest_item_age_seconds{app="morse"}`); !near(got, 48*3600) {
		t.Errorf("oldest item age = %v; want about 172800", got)
	}
	for _, private := range []string{apiKey, secret, "somebody", "Secret", "/data/", pulseHost} {
		if strings.Contains(body, private) {
			t.Errorf("%q is in the scrape", private)
		}
	}
}

func TestMetrics_QueueWork(t *testing.T) {
	e := server(t, middleware.AuthSettings{})
	ctx := context.Background()

	e.fake.Results = []provider.Subtitle{{ID: "right", Title: "Secret Show", Season: 1, Episode: 1}}
	e.track(t, "one", 1, "pilot")
	e.queue.Pass(ctx) // downloads

	e.fake.Set(func(p *testutil.Provider) { p.Results = []provider.Subtitle{{ID: "vague", Title: "Secret Show"}} })
	e.track(t, "two", 2, "pilot")
	e.queue.Pass(ctx) // finds only a poor match

	e.fake.Set(func(p *testutil.Provider) { p.SearchErr = errors.New("answered nonsense") })
	e.track(t, "broken", 3, "pilot") // ffprobe fails on this one
	e.queue.ProfilesChanged()
	e.queue.Pass(ctx)

	body := e.scrape(t)
	has(t, body,
		`morse_queue_passes_total{app="morse",outcome="ok"} 3`,
		`morse_queue_passes_total{app="morse",outcome="failed"} 0`,
		`morse_queue_pass_duration_seconds_count{app="morse"} 3`,
		`morse_queue_running{app="morse"} 0`,
		`morse_queue_rebuilds_total{app="morse",outcome="ok"} 1`,
		`morse_queue_videos_processed_total{app="morse"} 3`,
		`morse_queue_searches_total{app="morse",outcome="downloaded"} 1`,
		`morse_queue_searches_total{app="morse",outcome="below_threshold"} 1`,
		`morse_queue_searches_total{app="morse",outcome="providers_unavailable"} 1`,
		`morse_queue_searches_total{app="morse",outcome="none_found"} 0`,
		`morse_provider_searches_total{app="morse",outcome="ok",provider="fake"} 2`,
		`morse_provider_searches_total{app="morse",outcome="error",provider="fake"} 1`,
		`morse_provider_search_duration_seconds_count{app="morse",provider="fake"} 3`,
		`morse_provider_search_results_total{app="morse",provider="fake"} 2`,
		`morse_provider_downloads_total{app="morse",outcome="ok",provider="fake"} 1`,
		`morse_provider_download_duration_seconds_count{app="morse",provider="fake"} 1`,
		// OpenSubtitles has no account, so it was never asked.
		`morse_provider_searches_total{app="morse",outcome="ok",provider="opensubtitles"} 0`,
		`morse_ffprobe_runs_total{app="morse",outcome="ok"} 2`,
		`morse_ffprobe_runs_total{app="morse",outcome="failed"} 1`,
		`morse_ffprobe_duration_seconds_count{app="morse"} 3`,
		// Three requests and the recorded download.
		`morse_events_total{app="morse",type="media_updated"} 4`,
		`morse_events_total{app="morse",type="subtitle_downloaded"} 1`,
		`morse_events_total{app="morse",type="subtitle_search_failed"} 2`,
	)
	if got := value(t, body, `morse_queue_last_pass_timestamp_seconds{app="morse"}`); !near(got, float64(time.Now().Unix())) {
		t.Errorf("last pass = %v; want now", got)
	}
}

func TestMetrics_QueueThatCannotBeReadFails(t *testing.T) {
	e := server(t, middleware.AuthSettings{})
	e.exec(t, `DROP TABLE wanted_items`)
	e.queue.Pass(context.Background())
	// Whether the first scrape already says so is up to the order in
	// which its parts are read; the second always does.
	e.scrape(t)
	body := e.scrape(t)
	has(t, body,
		`morse_queue_passes_total{app="morse",outcome="failed"} 1`,
		`beacon_metrics_collect_success{app="morse",collector="wanted"} 0`,
		// The rest is still there.
		`beacon_metrics_collect_success{app="morse",collector="library"} 1`,
	)
}

func TestMetrics_ProviderRequests(t *testing.T) {
	e := server(t, middleware.AuthSettings{})
	status := http.StatusOK
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer site.Close()
	client := &http.Client{Transport: e.calls.Wrap("alpha", http.DefaultTransport)}
	send := func(ctx context.Context, c *http.Client) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, site.URL+"/search?q=Secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := c.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	send(context.Background(), client)
	status = http.StatusTooManyRequests
	send(context.Background(), client)
	// Morse giving up says nothing about the provider: still reachable.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	send(cancelled, client)
	// The counted client is still the one that refuses local addresses.
	send(context.Background(), e.calls.Client("beta"))

	body := e.scrape(t)
	has(t, body,
		`morse_provider_http_requests_total{app="morse",provider="alpha",status="200"} 1`,
		`morse_provider_http_requests_total{app="morse",provider="alpha",status="429"} 1`,
		`morse_provider_http_requests_total{app="morse",provider="alpha",status="cancelled"} 1`,
		`morse_provider_http_request_duration_seconds_count{app="morse",provider="alpha"} 2`,
		`morse_provider_reachable{app="morse",provider="alpha"} 1`,
		`morse_provider_http_requests_total{app="morse",provider="beta",status="error"} 1`,
		`morse_provider_reachable{app="morse",provider="beta"} 0`,
	)
	if got := value(t, body, `morse_provider_last_request_timestamp_seconds{app="morse",provider="alpha"}`); !near(got, float64(time.Now().Unix())) {
		t.Errorf("last request = %v; want now", got)
	}
	if strings.Contains(body, "Secret") {
		t.Error("a search term is in the scrape")
	}
}

// The shared beacon_pulse_* figures appear once Morse is registered,
// whether that happens before or after Instrument.
func TestMetrics_PulseConnection(t *testing.T) {
	registering := make(chan struct{})
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-registering
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sdk.Service{ID: "svc-1", Name: "morse"})
	}))
	defer hub.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, when := range []string{"before", "after"} {
		m := metrics.New(metrics.Options{App: "morse"})
		mgr := pulse.Start(config.PulseConfig{URL: hub.URL, APIKey: "k"}, "127.0.0.1", 8585, "k", logger)
		if when == "before" {
			mgr.Instrument(m.Registerer())
			close(registering)
			<-mgr.Done()
		} else {
			<-mgr.Done()
			mgr.Instrument(m.Registerer())
		}
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		has(t, rec.Body.String(), `beacon_pulse_connected{app="morse"} 1`)
		mgr.Close()
	}
}

// /metrics describes the library and what Morse is doing, so it is behind
// the same middleware as the API; each way in and out is checked.
func TestMetrics_NeedsTheSameAccessAsTheAPI(t *testing.T) {
	old := middleware.PasswordIterations
	middleware.PasswordIterations = 1000
	t.Cleanup(func() { middleware.PasswordIterations = old })
	hash, err := middleware.HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	login := middleware.AuthSettings{Required: middleware.AuthDisabledForLocal, Username: "admin", PasswordHash: hash}
	e := server(t, login)
	login.Required = middleware.AuthEnabled
	strict := server(t, login)

	// A session cookie, as the browser UI gets one.
	resp, err := http.Post(e.ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"admin","password":"correct horse battery"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(resp.Cookies()) != 1 {
		t.Fatalf("login = %d with cookies %v", resp.StatusCode, resp.Cookies())
	}
	cookie := resp.Cookies()[0].Name + "=" + resp.Cookies()[0].Value

	const outside = "203.0.113.9"
	for _, c := range []struct {
		name string
		e    *env
		path string
		hdr  []string
		want int
	}{
		{"a stranger", e, "/metrics", []string{"X-Forwarded-For", outside}, http.StatusUnauthorized},
		{"a stranger with a wrong key", e, "/metrics", []string{"X-Forwarded-For", outside, "X-Api-Key", "wrong"}, http.StatusUnauthorized},
		{"a stranger with the key", e, "/metrics", []string{"X-Forwarded-For", outside, "X-Api-Key", apiKey}, http.StatusOK},
		// Morse takes the key as a header only, here as everywhere.
		{"a stranger with the key in the address", e, "/metrics?apikey=" + apiKey, []string{"X-Forwarded-For", outside}, http.StatusUnauthorized},
		{"a stranger who logged in", e, "/metrics", []string{"X-Forwarded-For", outside, "Cookie", cookie}, http.StatusOK},
		{"another site using that login", e, "/metrics", []string{"X-Forwarded-For", outside, "Cookie", cookie, "Sec-Fetch-Site", "cross-site"}, http.StatusForbidden},
		{"a local scraper", e, "/metrics", nil, http.StatusOK},
		{"a local scraper with a wrong key", e, "/metrics", []string{"X-Api-Key", "wrong"}, http.StatusUnauthorized},
		{"another site in a local browser", e, "/metrics", []string{"Sec-Fetch-Site", "cross-site"}, http.StatusForbidden},
		{"a local scraper when a login is required", strict, "/metrics", nil, http.StatusUnauthorized},
		{"the same with the key", strict, "/metrics", []string{"X-Api-Key", apiKey}, http.StatusOK},
	} {
		code, body := get(t, c.e.ts.URL+c.path, c.hdr...)
		if code != c.want {
			t.Errorf("%s got %d from /metrics; want %d", c.name, code, c.want)
		}
		if shown := strings.Contains(body, "morse_"); shown != (c.want == http.StatusOK) {
			t.Errorf("%s: figures shown = %v", c.name, shown)
		}
		if strings.Contains(body, apiKey) {
			t.Errorf("%s: the API key is in the answer", c.name)
		}
	}
}
