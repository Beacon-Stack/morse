// Package scoring rates how well a subtitle candidate fits a video.
//
// The model follows subliminal/Bazarr: each property that matches adds a
// fixed weight, and the result is reported as a percentage of the maximum.
// The weights are arranged so that identifying the right video (title,
// year, season, episode) is worth far more than any release detail, and so
// release details are only counted for a candidate that is already known
// to be for the right video, so they can never rescue a wrong episode.
//
//	Episode: series 180, year 90, season 30, episode 30,
//	         release group 14, source 7, audio codec 3, resolution 2,
//	         video codec 2, hearing impaired 1               (max 359)
//	Movie:   title 60, year 30,
//	         release group 13, source 7, audio codec 3, resolution 2,
//	         video codec 2, hearing impaired 1               (max 118)
//
// Right series, season and episode with nothing else known scores 92%,
// above the default 90% episode threshold. Right movie title and year
// scores 76%, above the default 70% movie threshold.
package scoring

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/release"
)

// Match names, as reported to API clients.
const (
	MatchTitle           = "title"
	MatchYear            = "year"
	MatchSeason          = "season"
	MatchEpisode         = "episode"
	MatchReleaseGroup    = "release_group"
	MatchSource          = "source"
	MatchAudioCodec      = "audio_codec"
	MatchResolution      = "resolution"
	MatchVideoCodec      = "video_codec"
	MatchHearingImpaired = "hearing_impaired"
)

var episodeWeights = map[string]int{
	MatchTitle: 180, MatchYear: 90, MatchSeason: 30, MatchEpisode: 30,
	MatchReleaseGroup: 14, MatchSource: 7, MatchAudioCodec: 3,
	MatchResolution: 2, MatchVideoCodec: 2, MatchHearingImpaired: 1,
}

var movieWeights = map[string]int{
	MatchTitle: 60, MatchYear: 30,
	MatchReleaseGroup: 13, MatchSource: 7, MatchAudioCodec: 3,
	MatchResolution: 2, MatchVideoCodec: 2, MatchHearingImpaired: 1,
}

// order is the fixed order matches are reported in.
var order = []string{
	MatchTitle, MatchYear, MatchSeason, MatchEpisode, MatchReleaseGroup,
	MatchSource, MatchAudioCodec, MatchResolution, MatchVideoCodec, MatchHearingImpaired,
}

func weights(m provider.MediaType) map[string]int {
	if m == provider.Movie {
		return movieWeights
	}
	return episodeWeights
}

// Max is the highest score a subtitle for this media type can reach.
func Max(m provider.MediaType) int {
	total := 0
	for _, w := range weights(m) {
		total += w
	}
	return total
}

// Video is the file a subtitle is wanted for.
type Video struct {
	Query provider.Query
	// Release is parsed from the video's release name or file name.
	Release release.Info
	// HearingImpaired is whether hearing-impaired subtitles are wanted.
	HearingImpaired bool
}

// Result is a candidate's rating.
type Result struct {
	Score   int      // sum of matched weights
	Percent int      // Score as a percentage of Max, rounded down
	Matches []string // which properties matched, in a fixed order
}

// Score rates one candidate against the video.
func Score(v Video, s provider.Subtitle) Result {
	q := v.Query
	matched := map[string]bool{}

	titleOK := s.MatchedByID || (s.Title != "" && SameTitle(q.Title, s.Title))
	if titleOK {
		matched[MatchTitle] = true
		// A provider that does not report a year cannot contradict it.
		// With the title confirmed, an unknown year is not held against
		// the candidate; a different year always is.
		if s.Year == q.Year || s.Year == 0 || q.Year == 0 {
			matched[MatchYear] = true
		}
	}

	if q.MediaType == provider.Episode {
		if s.Season == q.Season {
			matched[MatchSeason] = true
		}
		if s.Episode == q.Episode {
			matched[MatchEpisode] = true
		}
	}

	// Release details only count once the candidate is for the right
	// video. Otherwise a subtitle for the wrong episode of the right
	// release (same group, source and codecs all season) would collect
	// enough points to pass the threshold.
	identified := matched[MatchTitle]
	if q.MediaType == provider.Episode {
		identified = identified && matched[MatchSeason] && matched[MatchEpisode]
	}
	if identified {
		matchRelease(v.Release, s.Releases, matched)
	}

	if s.HearingImpaired == v.HearingImpaired {
		matched[MatchHearingImpaired] = true
	}

	w := weights(q.MediaType)
	res := Result{}
	for _, name := range order {
		if weight, ok := w[name]; ok && matched[name] {
			res.Score += weight
			res.Matches = append(res.Matches, name)
		}
	}
	if maxScore := Max(q.MediaType); maxScore > 0 {
		res.Percent = res.Score * 100 / maxScore
	}
	return res
}

// matchRelease compares the video's release properties with each release
// the subtitle lists and keeps the best single release: properties are not
// mixed across releases, because a subtitle synced to "720p HDTV LOL" and
// to "1080p WEB NTb" is not synced to "1080p HDTV NTb".
func matchRelease(video release.Info, subtitleReleases []string, matched map[string]bool) {
	if video.IsZero() {
		return
	}
	bestScore := 0
	var best []string
	for _, name := range subtitleReleases {
		info := release.Parse(name)
		var hits []string
		score := 0
		if video.Group != "" && slices.Contains(release.Groups(name), video.Group) {
			hits, score = append(hits, MatchReleaseGroup), score+14
		}
		if video.Source != "" && video.Source == info.Source {
			hits, score = append(hits, MatchSource), score+7
		}
		if video.AudioCodec != "" && video.AudioCodec == info.AudioCodec {
			hits, score = append(hits, MatchAudioCodec), score+3
		}
		if video.Resolution != "" && video.Resolution == info.Resolution {
			hits, score = append(hits, MatchResolution), score+2
		}
		if video.VideoCodec != "" && video.VideoCodec == info.VideoCodec {
			hits, score = append(hits, MatchVideoCodec), score+2
		}
		if score > bestScore {
			bestScore, best = score, hits
		}
	}
	for _, h := range best {
		matched[h] = true
	}
}

var (
	trailingYear    = regexp.MustCompile(`\s*\(?\b(19|20)\d{2}\)?\s*$`)
	trailingCountry = regexp.MustCompile(`\s*\((us|uk|au|ca|nz)\)\s*$`)
)

// NormalizeTitle reduces a title to lower-case letters and digits so that
// punctuation, accents on common letters, "&" versus "and", a leading
// article and a trailing year do not prevent a match.
func NormalizeTitle(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	t = trailingYear.ReplaceAllString(t, "")
	t = strings.ReplaceAll(t, "&", " and ")
	var b strings.Builder
	space := false
	for _, r := range t {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(foldAccent(r))
		case r == '\'' || r == '’':
			// "Grey's" and "Greys" are the same title.
		default:
			space = true
		}
	}
	out := b.String()
	out = strings.TrimPrefix(out, "the ")
	return out
}

// SameTitle reports whether two titles name the same show or movie. A
// country tag in brackets ("The Office (US)") is significant when both
// titles carry one and ignored when only one does.
func SameTitle(a, b string) bool {
	la, lb := strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	ca, cb := trailingCountry.FindString(la), trailingCountry.FindString(lb)
	if ca != "" && cb != "" {
		return NormalizeTitle(la) == NormalizeTitle(lb)
	}
	na := NormalizeTitle(strings.TrimSuffix(la, ca))
	nb := NormalizeTitle(strings.TrimSuffix(lb, cb))
	return na != "" && na == nb
}

func foldAccent(r rune) rune {
	switch r {
	case 'á', 'à', 'â', 'ä', 'ã', 'å':
		return 'a'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'í', 'ì', 'î', 'ï':
		return 'i'
	case 'ó', 'ò', 'ô', 'ö', 'õ', 'ø':
		return 'o'
	case 'ú', 'ù', 'û', 'ü':
		return 'u'
	case 'ç':
		return 'c'
	case 'ñ':
		return 'n'
	}
	return r
}
