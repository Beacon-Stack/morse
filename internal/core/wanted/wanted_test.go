package wanted

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/testutil"
)

type env struct {
	root     string
	profiles *profile.Service
	lib      *library.Service
	fake     *testutil.Provider
	worker   *Worker
	video    string
	id       string
}

// right is a candidate for the right episode (92%: above the 90% bar);
// wrong is one for the right show whose episode the provider did not
// state, which scores below it.
func right(id string) provider.Subtitle {
	return provider.Subtitle{ID: id, Title: "Show", Season: 1, Episode: 2}
}

func newEnv(t *testing.T, results ...provider.Subtitle) *env {
	t.Helper()
	ctx := context.Background()
	sqlDB := testutil.DB(t)
	root := testutil.MediaRoot(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &env{root: root, profiles: profile.New(sqlDB), fake: testutil.NewProvider(results...)}
	e.lib = library.New(sqlDB, e.profiles, mediaprobe.New(""), []string{root}, nil, logger)
	e.worker = New(e.lib, search.New(logger, e.fake), nil, logger)
	if _, err := e.profiles.Create(ctx, profile.Input{
		Name: "Default", Items: []profile.Item{{Language: "en"}}, MinScoreEpisode: 90, MinScoreMovie: 70,
	}); err != nil {
		t.Fatal(err)
	}
	e.video = testutil.WriteFile(t, filepath.Join(root, "tv", "Show", "Show.S01E02.mkv"), "video")
	d, _, err := e.lib.Upsert(ctx, library.Request{MediaType: provider.Episode, FilePath: e.video, Title: "Show", Season: 1, Episode: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.id = d.ID
	return e
}

func (e *env) detail(t *testing.T) *library.Detail {
	t.Helper()
	d, err := e.lib.Get(context.Background(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (e *env) subtitle() string {
	return strings.TrimSuffix(e.video, ".mkv") + ".en.srt"
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 72 * time.Hour, weekly, weekly}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %v; want %v", i+1, got, w)
		}
	}
	if Backoff(0) != time.Hour || Backoff(1000) != weekly {
		t.Errorf("Backoff out of range: %v, %v", Backoff(0), Backoff(1000))
	}
	// The wait never gets shorter.
	for i := 1; i < 20; i++ {
		if Backoff(i+1) < Backoff(i) {
			t.Fatalf("Backoff(%d) < Backoff(%d)", i+1, i)
		}
	}
}

func TestPass_DownloadsTheBestAcceptableMatch(t *testing.T) {
	ctx := context.Background()
	// "exact" also matches the release, so it outranks "plain".
	exact := right("exact")
	exact.Releases = []string{"Show.S01E02.720p.HDTV.x264-GRP"}
	e := newEnv(t, right("plain"), exact)
	if _, _, err := e.lib.Upsert(ctx, library.Request{
		MediaType: provider.Episode, FilePath: e.video, Title: "Show", Season: 1, Episode: 2,
		ReleaseName: "Show.S01E02.720p.HDTV.x264-GRP",
	}); err != nil {
		t.Fatal(err)
	}

	if n := e.worker.Pass(ctx); n != 1 {
		t.Fatalf("Pass processed %d videos; want 1", n)
	}
	if got, err := os.ReadFile(e.subtitle()); err != nil || string(got) != testutil.SRT {
		t.Fatalf("subtitle file = %q, %v", got, err)
	}
	d := e.detail(t)
	if len(d.Wanted) != 0 {
		t.Errorf("wanted = %+v; want nothing left", d.Wanted)
	}
	if len(d.Subtitles) != 1 || d.Subtitles[0].Origin != library.OriginDownloaded ||
		d.Subtitles[0].ProviderSubtitleID != "exact" || d.Subtitles[0].Score < 90 {
		t.Errorf("subtitles = %+v; want the exact match recorded as downloaded", d.Subtitles)
	}
	if got := e.fake.Downloads; len(got) != 1 || got[0] != "exact" {
		t.Errorf("downloads = %v; want only the best candidate", got)
	}
	// Nothing is due any more: another pass does nothing.
	if n := e.worker.Pass(ctx); n != 0 || e.fake.SearchCount() != 1 {
		t.Errorf("second pass processed %d, searches = %d; want 0 and 1", n, e.fake.SearchCount())
	}
}

// Headline: a candidate under the profile's threshold is never downloaded.
func TestPass_BelowThresholdIsNotDownloaded(t *testing.T) {
	ctx := context.Background()
	// Right show, but for another episode's worth of certainty: the
	// provider names no season or episode, so it cannot reach 90%.
	e := newEnv(t, provider.Subtitle{ID: "vague", Title: "Show"})

	e.worker.Pass(ctx)
	if e.fake.DownloadCount() != 0 || testutil.Exists(e.subtitle()) {
		t.Fatal("REGRESSION: a match below the threshold was downloaded")
	}
	d := e.detail(t)
	if len(d.Wanted) != 1 {
		t.Fatalf("wanted = %+v", d.Wanted)
	}
	w := d.Wanted[0]
	if w.State != library.StateWanted || w.Attempts != 1 || !strings.Contains(w.LastError, "below the 90%") {
		t.Errorf("wanted item = %+v; want one counted attempt and the reason", w)
	}
	next, err := time.Parse(time.RFC3339, w.NextSearchAt)
	if err != nil || time.Until(next) < 50*time.Minute || time.Until(next) > 70*time.Minute {
		t.Errorf("next search at %q; want about an hour from now", w.NextSearchAt)
	}
	// Backed off: the next pass leaves the provider alone.
	if n := e.worker.Pass(ctx); n != 0 || e.fake.SearchCount() != 1 {
		t.Errorf("pass during back-off processed %d, searches = %d", n, e.fake.SearchCount())
	}

	// "Search now" skips the back-off; a second miss waits longer.
	if _, err := e.lib.SearchNow(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	e.worker.Pass(ctx)
	w = e.detail(t).Wanted[0]
	next, _ = time.Parse(time.RFC3339, w.NextSearchAt)
	if w.Attempts != 2 || time.Until(next) < 2*time.Hour {
		t.Errorf("after a second miss: %+v; want attempt 2 and a longer wait", w)
	}
}

// Headline: the queue never replaces a file that is already there.
func TestPass_NeverOverwritesAnExistingSubtitle(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, right("a1"))
	// Someone puts their own subtitle beside the video after it was queued.
	testutil.WriteFile(t, e.subtitle(), "mine")

	e.worker.Pass(ctx)
	if got, _ := os.ReadFile(e.subtitle()); string(got) != "mine" {
		t.Fatalf("REGRESSION: the existing subtitle was replaced: %q", got)
	}
	if e.fake.SearchCount() != 0 || e.fake.DownloadCount() != 0 {
		t.Errorf("searches = %d downloads = %d; want none, the language is already there", e.fake.SearchCount(), e.fake.DownloadCount())
	}
	d := e.detail(t)
	if len(d.Wanted) != 0 || len(d.Subtitles) != 1 || d.Subtitles[0].Origin != library.OriginExisting {
		t.Errorf("after the pass: wanted=%+v subtitles=%+v", d.Wanted, d.Subtitles)
	}
}

func TestPass_SkipsBlocklistedAndFallsBack(t *testing.T) {
	ctx := context.Background()
	best := right("best")
	best.DownloadCount = 100
	e := newEnv(t, best, right("second"))
	if _, err := e.lib.Block(ctx, e.id, "fake", "best", "out of sync"); err != nil {
		t.Fatal(err)
	}
	e.worker.Pass(ctx)
	if got := e.fake.Downloads; len(got) != 1 || got[0] != "second" {
		t.Fatalf("downloads = %v; want only the one not on the blocklist", got)
	}
}

func TestPass_FailedDownloadTriesTheNextCandidate(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, right("a"), right("b"), right("c"), right("d"))
	// The provider serves an error page instead of a subtitle.
	e.fake.Set(func(p *testutil.Provider) {
		p.File = &provider.File{Name: "sub.srt", Data: []byte("<html>Daily limit reached</html>")}
	})
	e.worker.Pass(ctx)
	if n := e.fake.DownloadCount(); n != maxDownloadTries {
		t.Errorf("downloads = %d; want it to stop after %d tries", n, maxDownloadTries)
	}
	if testutil.Exists(e.subtitle()) {
		t.Fatal("an error page was saved as a subtitle")
	}
	entries, _ := os.ReadDir(filepath.Dir(e.video))
	if len(entries) != 1 {
		t.Errorf("failed downloads left files behind: %v", entries)
	}
	w := e.detail(t).Wanted[0]
	if w.Attempts != 1 || !strings.Contains(w.LastError, "download failed") {
		t.Errorf("wanted item = %+v", w)
	}
	hist, total, _ := e.lib.History(ctx, e.id, 10, 0)
	if total != maxDownloadTries || hist[0].Action != library.ActionFailed {
		t.Errorf("history = %d entries, first %+v; want one failure per try", total, hist)
	}
}

func TestPass_ProviderTroubleIsNotAnAttempt(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, right("a1"))
	until := time.Now().Add(2 * time.Hour)
	e.fake.Set(func(p *testutil.Provider) {
		p.SearchErr = &provider.ThrottledError{Provider: "fake", Until: until, Reason: "rate limit"}
	})
	e.worker.Pass(ctx)
	w := e.detail(t).Wanted[0]
	next, _ := time.Parse(time.RFC3339, w.NextSearchAt)
	if w.Attempts != 0 || w.State != library.StateWanted || next.Before(until.Add(-time.Minute)) {
		t.Errorf("throttled: %+v; want no attempt counted and no retry before the limit lifts", w)
	}

	e.fake.Set(func(p *testutil.Provider) { p.SearchErr = errors.New("connection refused") })
	if _, err := e.lib.SearchNow(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	e.worker.Pass(ctx)
	w = e.detail(t).Wanted[0]
	next, _ = time.Parse(time.RFC3339, w.NextSearchAt)
	if w.Attempts != 0 || time.Until(next) > 20*time.Minute || !strings.Contains(w.LastError, "could not be reached") {
		t.Errorf("unreachable: %+v; want a retry within minutes and no attempt counted", w)
	}
}

func TestPass_MissingVideoFailsUntilItIsBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, right("a1"))
	if err := os.Remove(e.video); err != nil {
		t.Fatal(err)
	}
	e.worker.Pass(ctx)
	w := e.detail(t).Wanted[0]
	if w.State != library.StateFailed || !strings.Contains(w.LastError, "not found") || e.fake.SearchCount() != 0 {
		t.Fatalf("missing video: %+v searches=%d; want failed, without asking a provider", w, e.fake.SearchCount())
	}
	// Failed rows are not picked up again on their own.
	if n := e.worker.Pass(ctx); n != 0 {
		t.Errorf("a failed item was processed again")
	}

	// The file comes back and the app asks again: it is searched at once.
	testutil.WriteFile(t, e.video, "video")
	if _, _, err := e.lib.Upsert(ctx, library.Request{MediaType: provider.Episode, FilePath: e.video, Title: "Show", Season: 1, Episode: 2}); err != nil {
		t.Fatal(err)
	}
	e.worker.Pass(ctx)
	if !testutil.Exists(e.subtitle()) {
		t.Error("the subtitle was not downloaded after the video came back")
	}
}

func TestPass_PicksTheLanguageVariantAndForcedOnly(t *testing.T) {
	ctx := context.Background()
	forced := right("forced")
	forced.Forced = true
	full := right("full")
	full.Language = language.Code("pt-br")
	forced.Language = language.Code("pt-br")
	e := newEnv(t, full, forced)
	def, _ := e.profiles.Default(ctx)
	if _, err := e.profiles.Update(ctx, def.ID, profile.Input{
		Name: "Default", IsDefault: true, MinScoreEpisode: 90, MinScoreMovie: 70,
		Items: []profile.Item{{Language: "pt", Forced: true}},
	}); err != nil {
		t.Fatal(err)
	}
	e.worker.ProfilesChanged()
	e.worker.Pass(ctx)

	if got := e.fake.Downloads; len(got) != 1 || got[0] != "forced" {
		t.Fatalf("downloads = %v; want only the forced subtitle", got)
	}
	// The file is named for the variant the provider served.
	want := strings.TrimSuffix(e.video, ".mkv") + ".pt-br.forced.srt"
	if !testutil.Exists(want) {
		entries, _ := os.ReadDir(filepath.Dir(e.video))
		t.Fatalf("%s not written; folder has %v", filepath.Base(want), entries)
	}
	if d := e.detail(t); len(d.Wanted) != 0 {
		t.Errorf("wanted = %+v; want pt covered by pt-br", d.Wanted)
	}
}

func TestRun_StopsOnCancelAndWakes(t *testing.T) {
	e := newEnv(t, right("a1"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.worker.Run(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !testutil.Exists(e.subtitle()) {
		if time.Now().After(deadline) {
			t.Fatal("the worker did not process the queue on start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
