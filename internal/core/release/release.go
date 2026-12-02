// Package release pulls the properties that matter for subtitle matching
// (source, resolution, codecs, release group) out of a release or file name
// such as "Show.S01E02.1080p.BluRay.x264-GROUP.mkv".
//
// A subtitle is timed against one particular release of a video. One made
// for the BluRay cut drifts out of sync on a WEB-DL, so matching these
// properties is how Morse picks a subtitle that lines up.
package release

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Info is what could be read from a release name. Empty fields are unknown.
type Info struct {
	Resolution string // "2160p", "1080p", "720p", "480p"
	Source     string // "bluray", "web", "hdtv", "dvd"
	VideoCodec string // "h264", "h265", "av1", "xvid"
	AudioCodec string // "aac", "ac3", "eac3", "dts", "truehd", "flac", "opus"
	Group      string // lower-cased release group
}

// IsZero reports whether nothing was recognised.
func (i Info) IsZero() bool { return i == Info{} }

var videoExts = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".m4v": true, ".mov": true,
	".wmv": true, ".ts": true, ".m2ts": true, ".webm": true, ".mpg": true,
	".mpeg": true, ".flv": true, ".ogm": true, ".divx": true,
}

// IsVideoFile reports whether the path has a video file extension.
func IsVideoFile(path string) bool {
	return videoExts[strings.ToLower(filepath.Ext(path))]
}

var (
	tokenSplit = regexp.MustCompile(`[\s._\-\[\]()+,]+`)

	// Trailing "-GROUP", optionally followed by a bracketed tag.
	groupSuffix = regexp.MustCompile(`-([A-Za-z0-9]+)(?:\[[^\]]*\])?$`)

	resolutions = map[string]string{
		"2160p": "2160p", "4k": "2160p", "uhd": "2160p",
		"1080p": "1080p", "1080i": "1080p",
		"720p": "720p", "576p": "576p", "480p": "480p",
	}
	sources = map[string]string{
		"bluray": "bluray", "blu": "bluray", "bdrip": "bluray", "brrip": "bluray",
		"bdremux": "bluray", "remux": "bluray", "bd": "bluray",
		"web": "web", "webdl": "web", "webrip": "web", "amzn": "web", "nf": "web",
		"hdtv": "hdtv", "pdtv": "hdtv", "sdtv": "hdtv", "tvrip": "hdtv",
		"dvdrip": "dvd", "dvd": "dvd", "dvdr": "dvd", "dvdscr": "dvd",
	}
	videoCodecs = map[string]string{
		"x264": "h264", "h264": "h264", "avc": "h264",
		"x265": "h265", "h265": "h265", "hevc": "h265",
		"av1": "av1", "xvid": "xvid", "divx": "xvid",
	}
	audioCodecs = map[string]string{
		"aac": "aac", "aac2": "aac", "ac3": "ac3", "dd": "ac3", "dd5": "ac3", "dd2": "ac3",
		"eac3": "eac3", "ddp": "eac3", "ddp5": "eac3", "ddp2": "eac3", "dd+": "eac3",
		"dts": "dts", "truehd": "truehd", "atmos": "truehd", "flac": "flac", "opus": "opus",
		"mp3": "mp3",
	}
	// Tokens that can sit last in a name without being the release group.
	notGroups = map[string]bool{
		"proper": true, "repack": true, "internal": true, "extended": true,
		"unrated": true, "remastered": true, "multi": true, "subs": true,
	}
)

// Parse reads release properties from a release name or file path. A file
// extension and any directory are ignored.
func Parse(name string) Info {
	name = filepath.Base(strings.TrimSpace(name))
	if IsVideoFile(name) || isSubtitleExt(filepath.Ext(name)) {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	var info Info
	if name == "" || name == "." {
		return info
	}

	if m := groupSuffix.FindStringSubmatch(name); m != nil {
		g := strings.ToLower(m[1])
		if !isKnownToken(g) && !notGroups[g] {
			info.Group = g
		}
	}

	for _, tok := range tokenSplit.Split(strings.ToLower(name), -1) {
		if tok == "" {
			continue
		}
		if v, ok := resolutions[tok]; ok && info.Resolution == "" {
			info.Resolution = v
		}
		if v, ok := sources[tok]; ok && info.Source == "" {
			info.Source = v
		}
		if v, ok := videoCodecs[tok]; ok && info.VideoCodec == "" {
			info.VideoCodec = v
		}
		if v, ok := audioCodecs[tok]; ok && info.AudioCodec == "" {
			info.AudioCodec = v
		}
	}
	// "WEB-DL" and "Blu-Ray" split into two tokens above; "web" and "blu"
	// alone already map to the right source.
	return info
}

func isSubtitleExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".srt", ".ass", ".ssa", ".sub", ".vtt":
		return true
	}
	return false
}

func isKnownToken(tok string) bool {
	_, r := resolutions[tok]
	_, s := sources[tok]
	_, v := videoCodecs[tok]
	_, a := audioCodecs[tok]
	return r || s || v || a
}

// Groups returns every token of a name that could be a release group.
// Subtitle sites often describe the release loosely ("DVDRip ORPHEUS",
// "Bluray-CtrlHD", "LOL, DIMENSION"), with the group anywhere in the text,
// so a group match checks each token rather than only a "-GROUP" suffix.
func Groups(name string) []string {
	var out []string
	for _, tok := range tokenSplit.Split(strings.ToLower(strings.TrimSpace(name)), -1) {
		if len(tok) < 2 || isKnownToken(tok) || notGroups[tok] {
			continue
		}
		out = append(out, tok)
	}
	return out
}
