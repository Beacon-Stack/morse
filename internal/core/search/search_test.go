package search

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/release"
	"github.com/beacon-stack/morse/internal/core/scoring"
)

// stub is a provider with canned answers.
type stub struct {
	name     string
	movies   bool
	subs     map[language.Code][]provider.Subtitle
	err      error
	searched []language.Code
	until    time.Time
}

func (s *stub) Name() string  { return s.name }
func (s *stub) Label() string { return "Stub " + s.name }
func (s *stub) Supports(m provider.MediaType) bool {
	return m == provider.Episode || s.movies
}
func (s *stub) Search(_ context.Context, q provider.Query) ([]provider.Subtitle, error) {
	s.searched = append(s.searched, q.Language)
	if s.err != nil {
		return nil, s.err
	}
	out := []provider.Subtitle{}
	for _, sub := range s.subs[q.Language] {
		sub.Provider = s.name
		out = append(out, sub)
	}
	return out, nil
}
func (s *stub) Download(_ context.Context, id string) (*provider.File, error) {
	return &provider.File{Name: id + ".srt", Data: []byte(s.name + ":" + id)}, nil
}
func (s *stub) ThrottledUntil() time.Time { return s.until }

func logger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func episodeReq(langs ...language.Code) Request {
	return Request{
		Video: scoring.Video{
			Query: provider.Query{
				MediaType: provider.Episode, Title: "Show", Year: 2020, Season: 1, Episode: 2,
				Language: "zz", // must be ignored in favour of Languages
			},
			Release: release.Parse("Show.S01E02.1080p.WEB.h264-NTB"),
		},
		Languages: langs,
	}
}

func sub(id string, lang language.Code, releases ...string) provider.Subtitle {
	return provider.Subtitle{ID: id, Language: lang, Title: "Show", Season: 1, Episode: 2, Releases: releases}
}

func ids(cs []Candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Provider+"/"+c.ID)
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSearch_RanksBestFirstAcrossProviders(t *testing.T) {
	a := &stub{name: "a", subs: map[language.Code][]provider.Subtitle{"en": {
		sub("plain", "en"),
		sub("group", "en", "1080p.WEB.h264-NTB"),
	}}}
	b := &stub{name: "b", subs: map[language.Code][]provider.Subtitle{"en": {
		sub("source", "en", "WEB"),
		sub("plain", "en"),
	}}}
	resp, err := New(logger(), a, b).Search(context.Background(), episodeReq("en"))
	if err != nil {
		t.Fatal(err)
	}
	// Full release match, then source only, then the two plain ones with
	// the preferred (earlier) provider first.
	want := []string{"a/group", "b/source", "a/plain", "b/plain"}
	if got := ids(resp.Candidates); !eq(got, want) {
		t.Fatalf("order = %v; want %v", got, want)
	}
	if resp.Candidates[0].Score.Percent <= resp.Candidates[1].Score.Percent {
		t.Errorf("percentages not descending: %+v", resp.Candidates)
	}
	for _, o := range resp.Providers {
		if o.Status != StatusOK || o.Found != 2 {
			t.Errorf("outcome = %+v; want ok with 2 found", o)
		}
	}
}

func TestSearch_DownloadCountBreaksTiesWithinProvider(t *testing.T) {
	popular := sub("popular", "en")
	popular.DownloadCount = 900
	rare := sub("rare", "en")
	rare.DownloadCount = 3
	a := &stub{name: "a", subs: map[language.Code][]provider.Subtitle{"en": {rare, popular}}}
	resp, _ := New(logger(), a).Search(context.Background(), episodeReq("en"))
	if got := ids(resp.Candidates); !eq(got, []string{"a/popular", "a/rare"}) {
		t.Fatalf("order = %v; the more downloaded subtitle should come first", got)
	}
}

func TestSearch_EveryLanguageIsAsked(t *testing.T) {
	a := &stub{name: "a", subs: map[language.Code][]provider.Subtitle{
		"en": {sub("e1", "en")},
		"fr": {sub("f1", "fr")},
	}}
	resp, err := New(logger(), a).Search(context.Background(), episodeReq("en", "fr"))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.searched) != 2 || a.searched[0] != "en" || a.searched[1] != "fr" {
		t.Errorf("searched = %v; want en then fr (and never the placeholder language)", a.searched)
	}
	if len(resp.Candidates) != 2 {
		t.Errorf("candidates = %v", ids(resp.Candidates))
	}
}

// Candidates that can never be right are dropped, not just ranked low.
func TestSearch_DropsWrongLanguageAndWrongEpisode(t *testing.T) {
	wrongEp := sub("wrong-episode", "en")
	wrongEp.Episode = 3
	unknownEp := sub("unknown-episode", "en")
	unknownEp.Season, unknownEp.Episode = 0, 0
	a := &stub{name: "a", subs: map[language.Code][]provider.Subtitle{"pt": {
		sub("right", "pt-br"),
		sub("wrong-language", "es"),
		wrongEp,
	}, "en": {unknownEp}}}

	resp, _ := New(logger(), a).Search(context.Background(), episodeReq("pt", "en"))
	// "pt" accepts "pt-br". A provider that does not say which episode a
	// subtitle is for is kept (and scores low).
	if got := ids(resp.Candidates); !eq(got, []string{"a/right", "a/unknown-episode"}) {
		t.Fatalf("candidates = %v; want only the right one and the unknown-episode one", got)
	}
}

// One provider failing must not hide what the others found.
func TestSearch_ProviderFailureIsReportedNotFatal(t *testing.T) {
	good := &stub{name: "good", subs: map[language.Code][]provider.Subtitle{"en": {sub("x", "en")}}}
	broken := &stub{name: "broken", err: errors.New("connection reset")}
	until := time.Now().Add(time.Hour)
	limited := &stub{name: "limited", err: &provider.ThrottledError{Provider: "limited", Until: until, Reason: "rate limit"}}

	resp, err := New(logger(), broken, good, limited).Search(context.Background(), episodeReq("en", "fr"))
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(resp.Candidates); !eq(got, []string{"good/x"}) {
		t.Fatalf("candidates = %v", got)
	}
	byName := map[string]ProviderOutcome{}
	for _, o := range resp.Providers {
		byName[o.Name] = o
	}
	if o := byName["broken"]; o.Status != StatusError || o.Detail != "connection reset" {
		t.Errorf("broken = %+v", o)
	}
	if o := byName["limited"]; o.Status != StatusThrottled || !o.ThrottledUntil.Equal(until) || o.Detail != "rate limit" {
		t.Errorf("limited = %+v", o)
	}
	if o := byName["good"]; o.Status != StatusOK || o.Found != 1 {
		t.Errorf("good = %+v", o)
	}
	// A failing provider is not asked again for the next language.
	if len(broken.searched) != 1 || len(limited.searched) != 1 {
		t.Errorf("failing providers were asked %d and %d times; want once each", len(broken.searched), len(limited.searched))
	}
}

func TestSearch_SkipsProvidersThatDoNotApply(t *testing.T) {
	tvOnly := &stub{name: "tv"}
	both := &stub{name: "both", movies: true}
	svc := New(logger(), tvOnly, both)

	req := Request{
		Video:     scoring.Video{Query: provider.Query{MediaType: provider.Movie, Title: "Heat", Year: 1995}},
		Languages: []language.Code{"en"},
	}
	resp, err := svc.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Providers[0].Status != StatusSkipped || len(tvOnly.searched) != 0 {
		t.Errorf("TV-only provider must be skipped for a movie: %+v", resp.Providers[0])
	}
	if resp.Providers[1].Status != StatusOK || len(both.searched) != 1 {
		t.Errorf("movie-capable provider must be asked: %+v", resp.Providers[1])
	}

	// Limiting the search to named providers.
	req = episodeReq("en")
	req.Providers = []string{"both"}
	resp, err = svc.Search(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Providers[0].Status != StatusSkipped || len(tvOnly.searched) != 0 {
		t.Errorf("unselected provider must be skipped: %+v", resp.Providers[0])
	}
}

func TestSearch_InvalidRequests(t *testing.T) {
	svc := New(logger(), &stub{name: "a"})
	bad := episodeReq("en")
	bad.Video.Query.MediaType = "song"
	if _, err := svc.Search(context.Background(), bad); err == nil {
		t.Error("unknown media type must be an error")
	}
	if _, err := svc.Search(context.Background(), episodeReq()); err == nil {
		t.Error("no languages must be an error")
	}
	named := episodeReq("en")
	named.Providers = []string{"nope"}
	if _, err := svc.Search(context.Background(), named); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("err = %v; want ErrUnknownProvider", err)
	}
}

func TestDownloadAndLookup(t *testing.T) {
	svc := New(logger(), &stub{name: "a"}, &stub{name: "b", until: time.Now().Add(time.Minute)})
	f, err := svc.Download(context.Background(), "b", "42")
	if err != nil || string(f.Data) != "b:42" {
		t.Fatalf("download = %v, %v", f, err)
	}
	if _, err := svc.Download(context.Background(), "nope", "42"); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("err = %v; want ErrUnknownProvider", err)
	}
	if !ThrottledUntil(svc.Providers()[0]).IsZero() || ThrottledUntil(svc.Providers()[1]).IsZero() {
		t.Error("ThrottledUntil should reflect each provider's state")
	}
}
