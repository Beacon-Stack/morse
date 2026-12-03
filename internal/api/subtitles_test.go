package api

// End-to-end tests for the subtitle endpoints: real router, real auth,
// real scoring and file writing, with a fake provider in place of the
// network.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beacon-stack/morse/internal/core/provider"
)

const stubSRT = "1\r\n00:00:01,000 --> 00:00:02,000\r\nHello\r\n"

type stubProvider struct {
	mu        sync.Mutex
	downloads []string
	queries   []provider.Query
	file      *provider.File
	err       error
}

func newStubProvider() *stubProvider {
	return &stubProvider{file: &provider.File{Name: "sub.srt", Data: []byte(stubSRT)}}
}

func (s *stubProvider) Name() string                       { return "stub" }
func (s *stubProvider) Label() string                      { return "Stub Provider" }
func (s *stubProvider) Supports(m provider.MediaType) bool { return m == provider.Episode }
func (s *stubProvider) ThrottledUntil() time.Time          { return time.Time{} }

func (s *stubProvider) Search(_ context.Context, q provider.Query) ([]provider.Subtitle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, q)
	if s.err != nil {
		return nil, s.err
	}
	return []provider.Subtitle{
		{Provider: "stub", ID: "plain", Language: q.Language, Title: q.Title, Season: q.Season, Episode: q.Episode, DownloadCount: 5},
		{Provider: "stub", ID: "exact", Language: q.Language, Title: q.Title, Season: q.Season, Episode: q.Episode,
			Releases: []string{"1080p.WEB.h264-NTB"}},
	}, nil
}

func (s *stubProvider) Download(_ context.Context, id string) (*provider.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloads = append(s.downloads, id)
	if s.err != nil {
		return nil, s.err
	}
	if id == "gone" {
		return nil, provider.ErrNotFound
	}
	return s.file, nil
}

func (s *stubProvider) downloadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.downloads)
}

var apiHdr = map[string]string{"X-Api-Key": routerTestKey, "Content-Type": "application/json"}

func (e *testEnv) video(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(e.root, "tv", "Show", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProviders_List(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	r, body := e.do(t, "GET", "/api/v1/providers", apiHdr, "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", r.StatusCode, body)
	}
	var got []struct {
		Name        string   `json:"name"`
		Label       string   `json:"label"`
		MediaTypes  []string `json:"media_types"`
		RequiresKey bool     `json:"requires_key"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	// The stub, then OpenSubtitles (the one provider that needs an account).
	if len(got) != 2 || got[0].Name != "stub" || got[0].Label != "Stub Provider" ||
		len(got[0].MediaTypes) != 1 || got[0].MediaTypes[0] != "episode" || got[0].RequiresKey ||
		got[1].Name != "opensubtitles" || !got[1].RequiresKey {
		t.Fatalf("providers = %+v", got)
	}
	if strings.Contains(body, "throttled_until") {
		t.Errorf("an available provider must not report throttled_until: %s", body)
	}
}

type searchResp struct {
	Results []struct {
		Provider     string   `json:"provider"`
		ID           string   `json:"id"`
		Language     string   `json:"language"`
		ScorePercent int      `json:"score_percent"`
		Matches      []string `json:"matches"`
		Releases     []string `json:"releases"`
	} `json:"results"`
	Providers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Found  int    `json:"found"`
		Detail string `json:"detail"`
	} `json:"providers"`
}

func TestSearch_ScoresAndSorts(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	video := e.video(t, "Show.S01E02.1080p.WEB.h264-NTB.mkv")
	r, body := e.do(t, "POST", "/api/v1/search", apiHdr, mustJSON(t, map[string]any{
		"media_type": "episode", "title": "Show", "season": 1, "episode": 2,
		"file_path": video, "languages": []string{"English", "pt_BR"},
	}))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", r.StatusCode, body)
	}
	var got searchResp
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Results) != 4 {
		t.Fatalf("got %d results; want 2 per language: %s", len(got.Results), body)
	}
	// The release name came from the file name, so "exact" outranks "plain".
	if got.Results[0].ID != "exact" || got.Results[0].ScorePercent != 99 {
		t.Errorf("best = %+v; want the exact release match at 99%%", got.Results[0])
	}
	if got.Results[len(got.Results)-1].ID != "plain" || got.Results[len(got.Results)-1].Releases == nil {
		t.Errorf("worst = %+v; want a plain one with releases as [] not null", got.Results[len(got.Results)-1])
	}
	// Languages were normalised before reaching the provider.
	langs := map[string]bool{}
	for _, q := range e.stub.queries {
		langs[q.Language.String()] = true
	}
	if !langs["en"] || !langs["pt-br"] || len(langs) != 2 {
		t.Errorf("provider was asked for %v; want en and pt-br", langs)
	}
	if got.Providers[0].Status != "ok" || got.Providers[0].Found != 4 {
		t.Errorf("provider outcome = %+v", got.Providers[0])
	}
}

func TestSearch_Validation(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	outside := filepath.Join(filepath.Dir(e.root), "elsewhere.mkv")
	cases := map[string]struct {
		body map[string]any
		want int
	}{
		"no languages":      {map[string]any{"media_type": "episode", "title": "S", "season": 1, "episode": 1, "languages": []string{}}, 422},
		"unknown language":  {map[string]any{"media_type": "episode", "title": "S", "season": 1, "episode": 1, "languages": []string{"klingonese"}}, 422},
		"unknown type":      {map[string]any{"media_type": "song", "title": "S", "languages": []string{"en"}}, 422},
		"episode without n": {map[string]any{"media_type": "episode", "title": "S", "season": 1, "languages": []string{"en"}}, 422},
		"empty title":       {map[string]any{"media_type": "episode", "title": "", "season": 1, "episode": 1, "languages": []string{"en"}}, 422},
		"unknown provider":  {map[string]any{"media_type": "episode", "title": "S", "season": 1, "episode": 1, "languages": []string{"en"}, "providers": []string{"nope"}}, 422},
		"path outside":      {map[string]any{"media_type": "episode", "title": "S", "season": 1, "episode": 1, "languages": []string{"en"}, "file_path": outside}, 403},
	}
	for name, c := range cases {
		r, body := e.do(t, "POST", "/api/v1/search", apiHdr, mustJSON(t, c.body))
		if r.StatusCode != c.want {
			t.Errorf("%s: status = %d; want %d: %s", name, r.StatusCode, c.want, body)
		}
	}
	if len(e.stub.queries) != 0 {
		t.Errorf("invalid requests reached the provider %d times", len(e.stub.queries))
	}
}

// A movie search with only a TV provider is a 200 that says why nothing
// was found, not an error.
func TestSearch_NoProviderForMediaType(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	r, body := e.do(t, "POST", "/api/v1/search", apiHdr, mustJSON(t, map[string]any{
		"media_type": "movie", "title": "Heat", "year": 1995, "languages": []string{"en"},
	}))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", r.StatusCode, body)
	}
	var got searchResp
	_ = json.Unmarshal([]byte(body), &got)
	if got.Results == nil || len(got.Results) != 0 {
		t.Errorf("results = %v; want an empty list (not null)", got.Results)
	}
	if got.Providers[0].Status != "skipped" || !strings.Contains(got.Providers[0].Detail, "movie") {
		t.Errorf("outcome = %+v; want skipped with a reason", got.Providers[0])
	}
}

func TestDownload_SavesBesideVideo(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	video := e.video(t, "Show.S01E02.mkv")
	req := map[string]any{"file_path": video, "provider": "stub", "subtitle_id": "exact", "language": "eng", "hearing_impaired": true}

	r, body := e.do(t, "POST", "/api/v1/download", apiHdr, mustJSON(t, req))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", r.StatusCode, body)
	}
	var got struct {
		Path     string `json:"path"`
		Language string `json:"language"`
		Bytes    int    `json:"bytes"`
		Encoding string `json:"encoding"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	want := filepath.Join(filepath.Dir(video), "Show.S01E02.en.hi.srt")
	if got.Path != want || got.Language != "en" || got.Bytes != len(stubSRT) || got.Encoding != "utf-8" {
		t.Fatalf("response = %+v; want path %q", got, want)
	}
	if content, err := os.ReadFile(want); err != nil || string(content) != stubSRT {
		t.Fatalf("file = %q, %v", content, err)
	}

	// Again without overwrite: refused, file untouched.
	if err := os.WriteFile(want, []byte("edited by hand"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, body = e.do(t, "POST", "/api/v1/download", apiHdr, mustJSON(t, req))
	if r.StatusCode != http.StatusConflict || !strings.Contains(body, "overwrite") {
		t.Fatalf("second download: status = %d: %s; want 409 naming the overwrite option", r.StatusCode, body)
	}
	if content, _ := os.ReadFile(want); string(content) != "edited by hand" {
		t.Fatal("the existing subtitle was replaced without overwrite")
	}
	req["overwrite"] = true
	if r, body := e.do(t, "POST", "/api/v1/download", apiHdr, mustJSON(t, req)); r.StatusCode != http.StatusOK {
		t.Fatalf("overwrite: status = %d: %s", r.StatusCode, body)
	}
	if content, _ := os.ReadFile(want); string(content) != stubSRT {
		t.Fatal("overwrite did not replace the file")
	}
}

// Headline: the API key must not let a caller write outside the media
// folders, and a refused request must not spend a provider download.
func TestDownload_RefusesPathsOutsideMediaFolders(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	base := filepath.Dir(e.root)
	outsideVideo := filepath.Join(base, "outside.mkv")
	if err := os.WriteFile(outsideVideo, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.root, "link.mkv")
	if err := os.Symlink(outsideVideo, link); err != nil {
		t.Fatal(err)
	}

	for name, p := range map[string]string{
		"outside":      outsideVideo,
		"dot-dot":      filepath.Join(e.root, "..", "outside.mkv"),
		"symlink":      link,
		"relative":     "media/x.mkv",
		"system file":  "/etc/passwd",
		"config":       e.configPath,
		"missing+away": filepath.Join(base, "nope.mkv"),
	} {
		r, body := e.do(t, "POST", "/api/v1/download", apiHdr,
			mustJSON(t, map[string]any{"file_path": p, "provider": "stub", "subtitle_id": "exact", "language": "en"}))
		if r.StatusCode != http.StatusForbidden && r.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d; want 403 or 422: %s", name, r.StatusCode, body)
		}
		if strings.Contains(body, base) {
			t.Errorf("%s: the error echoes a filesystem path: %s", name, body)
		}
	}
	if n := e.stub.downloadCount(); n != 0 {
		t.Errorf("%d downloads were made for refused paths", n)
	}
	entries, _ := os.ReadDir(base)
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".srt") {
			t.Errorf("a subtitle was written outside the media folder: %s", en.Name())
		}
	}
}

func TestDownload_Errors(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	video := e.video(t, "Show.S01E02.mkv")
	post := func(over map[string]any) (int, string) {
		req := map[string]any{"file_path": video, "provider": "stub", "subtitle_id": "exact", "language": "en"}
		for k, v := range over {
			req[k] = v
		}
		r, body := e.do(t, "POST", "/api/v1/download", apiHdr, mustJSON(t, req))
		return r.StatusCode, body
	}

	if code, body := post(map[string]any{"provider": "nope"}); code != 422 {
		t.Errorf("unknown provider: %d %s", code, body)
	}
	if code, body := post(map[string]any{"language": "klingonese"}); code != 422 {
		t.Errorf("unknown language: %d %s", code, body)
	}
	if code, body := post(map[string]any{"subtitle_id": "gone"}); code != 404 {
		t.Errorf("subtitle gone at provider: %d %s", code, body)
	}
	if code, body := post(map[string]any{"file_path": filepath.Join(e.root, "tv", "missing.mkv")}); code != 404 {
		t.Errorf("missing video inside the root: %d %s", code, body)
	}
	if code, body := post(map[string]any{"file_path": filepath.Join(e.root, "tv", "Show", "notes.txt")}); code != 422 {
		t.Errorf("not a video: %d %s", code, body)
	}

	// The provider serves an error page instead of a subtitle.
	e.stub.file = &provider.File{Name: "sub.srt", Data: []byte("<html>Daily limit reached</html>")}
	if code, body := post(nil); code != 502 {
		t.Errorf("non-subtitle download: %d %s; want 502", code, body)
	}
	e.stub.err = &provider.ThrottledError{Provider: "stub", Until: time.Now().Add(time.Hour), Reason: "rate limit"}
	if code, body := post(nil); code != 503 {
		t.Errorf("throttled provider: %d %s; want 503", code, body)
	}
	entries, _ := os.ReadDir(filepath.Dir(video))
	if len(entries) != 1 {
		t.Errorf("failed downloads left files behind: %v", entries)
	}
}

func TestExistingSubtitles(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	video := e.video(t, "Show.S01E02.mkv")
	e.video(t, "Show.S01E02.en.srt")
	e.video(t, "Show.S01E02.fr.forced.srt")

	r, body := e.do(t, "GET", "/api/v1/media/subtitles?path="+video, apiHdr, "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", r.StatusCode, body)
	}
	var got struct {
		Embedded        []any  `json:"embedded"`
		EmbeddedScanned bool   `json:"embedded_scanned"`
		EmbeddedError   string `json:"embedded_error"`
		Files           []struct {
			Language string `json:"language"`
			Forced   bool   `json:"forced"`
		} `json:"files"`
		LanguagesPresent []string `json:"languages_present"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	// The test environment has no ffprobe: that must be stated, not
	// reported as "no embedded subtitles".
	if got.EmbeddedScanned || got.EmbeddedError == "" || got.Embedded == nil {
		t.Errorf("without ffprobe: scanned=%v error=%q embedded=%v", got.EmbeddedScanned, got.EmbeddedError, got.Embedded)
	}
	if len(got.Files) != 2 || got.Files[0].Language != "en" || got.Files[1].Language != "fr" || !got.Files[1].Forced {
		t.Errorf("files = %+v", got.Files)
	}
	if strings.Join(got.LanguagesPresent, ",") != "en,fr" {
		t.Errorf("languages_present = %v", got.LanguagesPresent)
	}

	if r, _ := e.do(t, "GET", "/api/v1/media/subtitles?path=/etc/passwd", apiHdr, ""); r.StatusCode != 422 && r.StatusCode != 403 {
		t.Errorf("/etc/passwd: status = %d; want it refused", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/v1/media/subtitles", apiHdr, ""); r.StatusCode != 422 {
		t.Errorf("missing path: status = %d; want 422", r.StatusCode)
	}
}
