package scoring

import (
	"reflect"
	"testing"

	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/release"
)

func episodeVideo(releaseName string) Video {
	return Video{
		Query: provider.Query{
			MediaType: provider.Episode, Title: "Breaking Bad", Year: 2008,
			Season: 1, Episode: 1, Language: "en",
		},
		Release: release.Parse(releaseName),
	}
}

func movieVideo(releaseName string) Video {
	return Video{
		Query:   provider.Query{MediaType: provider.Movie, Title: "Heat", Year: 1995, Language: "en"},
		Release: release.Parse(releaseName),
	}
}

// The weights are a contract: the default thresholds (90% episode, 70%
// movie) are chosen against these numbers. If this fails, the thresholds
// in the language profile defaults need another look.
func TestMaxAndThresholdAnchors(t *testing.T) {
	if got := Max(provider.Episode); got != 359 {
		t.Errorf("Max(episode) = %d; want 359", got)
	}
	if got := Max(provider.Movie); got != 118 {
		t.Errorf("Max(movie) = %d; want 118", got)
	}

	// Right episode, nothing known about the release: must clear 90%.
	r := Score(episodeVideo(""), provider.Subtitle{Title: "Breaking Bad", Season: 1, Episode: 1})
	if r.Percent < 90 {
		t.Errorf("right episode with unknown release = %d%%; must reach the 90%% episode threshold", r.Percent)
	}
	// Right movie and year: must clear 70%.
	r = Score(movieVideo(""), provider.Subtitle{Title: "Heat", Year: 1995})
	if r.Percent < 70 {
		t.Errorf("right movie and year = %d%%; must reach the 70%% movie threshold", r.Percent)
	}
}

// Headline rule: no amount of release detail may lift a wrong episode
// above the right one.
func TestWrongEpisodeNeverBeatsRightEpisode(t *testing.T) {
	v := episodeVideo("Breaking.Bad.S01E01.1080p.BluRay.DTS.x264-CtrlHD")
	right := Score(v, provider.Subtitle{Title: "Breaking Bad", Season: 1, Episode: 1})
	wrongEpisode := Score(v, provider.Subtitle{
		Title: "Breaking Bad", Season: 1, Episode: 2,
		Releases: []string{"Breaking.Bad.S01E02.1080p.BluRay.DTS.x264-CtrlHD"},
	})
	if wrongEpisode.Score >= right.Score {
		t.Fatalf("wrong episode with a perfect release match (%d) must score below the right episode (%d)", wrongEpisode.Score, right.Score)
	}
	if wrongEpisode.Percent >= 90 {
		t.Fatalf("wrong episode = %d%%; must stay under the 90%% threshold", wrongEpisode.Percent)
	}
	wrongShow := Score(v, provider.Subtitle{Title: "Better Call Saul", Season: 1, Episode: 1})
	if wrongShow.Percent >= 50 {
		t.Fatalf("wrong show = %d%%; must be far below the threshold", wrongShow.Percent)
	}
}

func TestScore_ReleaseDetailsRankCandidates(t *testing.T) {
	v := episodeVideo("Breaking.Bad.S01E01.1080p.BluRay.x264-CtrlHD")
	base := provider.Subtitle{Title: "Breaking Bad", Season: 1, Episode: 1}

	plain := Score(v, base)

	withGroup := base
	withGroup.Releases = []string{"Bluray-CtrlHD"}
	g := Score(v, withGroup)
	wantMatches := []string{MatchTitle, MatchYear, MatchSeason, MatchEpisode, MatchReleaseGroup, MatchSource, MatchHearingImpaired}
	if !reflect.DeepEqual(g.Matches, wantMatches) {
		t.Errorf("matches = %v; want %v", g.Matches, wantMatches)
	}
	if g.Score != plain.Score+14+7 {
		t.Errorf("group+source should add 21 points: %d vs %d", g.Score, plain.Score)
	}

	otherRelease := base
	otherRelease.Releases = []string{"DVDRip ORPHEUS"}
	if o := Score(v, otherRelease); o.Score != plain.Score {
		t.Errorf("a different release must add nothing: %d vs %d", o.Score, plain.Score)
	}
}

// Properties must come from one release, not be mixed across the list.
func TestScore_ReleasePropertiesNotMixedAcrossReleases(t *testing.T) {
	v := episodeVideo("Show.S01E01.1080p.HDTV.x264-NTB")
	v.Query.Title = "Show"
	s := provider.Subtitle{
		Title: "Show", Season: 1, Episode: 1,
		Releases: []string{"720p.HDTV.x264-LOL", "1080p.WEB.h265-NTB"},
	}
	r := Score(v, s)
	// Best single release is the second: group (14) + resolution (2) = 16.
	// Mixing would also count source (7) and video codec (2) from the first.
	for _, m := range r.Matches {
		if m == MatchSource || m == MatchVideoCodec {
			t.Fatalf("matches %v mix properties from two different releases", r.Matches)
		}
	}
	plain := Score(v, provider.Subtitle{Title: "Show", Season: 1, Episode: 1})
	if r.Score != plain.Score+16 {
		t.Errorf("score = %d; want %d (group + resolution of the best release)", r.Score, plain.Score+16)
	}
}

func TestScore_Year(t *testing.T) {
	v := movieVideo("")
	same := Score(v, provider.Subtitle{Title: "Heat", Year: 1995})
	unknown := Score(v, provider.Subtitle{Title: "Heat"})
	different := Score(v, provider.Subtitle{Title: "Heat", Year: 1986})
	if same.Score != unknown.Score {
		t.Errorf("unknown year must not be penalised once the title matches: %d vs %d", unknown.Score, same.Score)
	}
	if different.Score != same.Score-30 {
		t.Errorf("a different year must lose the year weight: %d vs %d", different.Score, same.Score)
	}
	if different.Percent >= 70 {
		t.Errorf("same title, different year = %d%%; a remake must stay under the 70%% movie threshold", different.Percent)
	}
	// Year alone, with the wrong title, earns nothing.
	if r := Score(v, provider.Subtitle{Title: "Cold", Year: 1995}); r.Score != 1 {
		t.Errorf("wrong title = %d points; want only the hearing-impaired point", r.Score)
	}
}

func TestScore_MatchedByIDCountsAsTitle(t *testing.T) {
	v := episodeVideo("")
	r := Score(v, provider.Subtitle{Title: "Breaking Bad (2008) Extended Name", MatchedByID: true, Season: 1, Episode: 1})
	if r.Percent < 90 {
		t.Errorf("ID match = %d%%; a show found by its TVDB ID is the right show whatever the provider calls it", r.Percent)
	}
}

func TestScore_HearingImpaired(t *testing.T) {
	v := movieVideo("")
	hi := provider.Subtitle{Title: "Heat", Year: 1995, HearingImpaired: true}
	normal := provider.Subtitle{Title: "Heat", Year: 1995}
	if Score(v, normal).Score != Score(v, hi).Score+1 {
		t.Error("when HI is not wanted, a normal subtitle should score one point higher")
	}
	v.HearingImpaired = true
	if Score(v, hi).Score != Score(v, normal).Score+1 {
		t.Error("when HI is wanted, the HI subtitle should score one point higher")
	}
}

func TestScore_MovieIgnoresSeasonEpisode(t *testing.T) {
	r := Score(movieVideo(""), provider.Subtitle{Title: "Heat", Year: 1995})
	for _, m := range r.Matches {
		if m == MatchSeason || m == MatchEpisode {
			t.Fatalf("movie matches %v include season/episode", r.Matches)
		}
	}
}

func TestSameTitle(t *testing.T) {
	same := [][2]string{
		{"Breaking Bad", "breaking bad"},
		{"Breaking Bad", "Breaking.Bad"},
		{"Grey's Anatomy", "Greys Anatomy"},
		{"Law & Order", "Law and Order"},
		{"The Office", "Office"},
		{"The Office (US)", "The Office"},
		{"Amélie", "Amelie"},
		{"Doctor Who (2005)", "Doctor Who"},
		{"Marvel's Agents of S.H.I.E.L.D.", "Marvels Agents of S H I E L D"},
		{"Spider-Man: No Way Home", "Spider Man No Way Home"},
	}
	for _, p := range same {
		if !SameTitle(p[0], p[1]) {
			t.Errorf("SameTitle(%q, %q) = false", p[0], p[1])
		}
	}
	different := [][2]string{
		{"Breaking Bad", "Breaking Bad Minisodes"},
		{"The Office (US)", "The Office (UK)"},
		{"Heat", "Heated"},
		{"", ""},
		{"!!!", "???"},
	}
	for _, p := range different {
		if SameTitle(p[0], p[1]) {
			t.Errorf("SameTitle(%q, %q) = true", p[0], p[1])
		}
	}
}
