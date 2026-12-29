// Package mediaprobe finds the subtitles a video already has: tracks
// embedded in the file (read with ffprobe) and subtitle files sitting
// beside it. Morse uses this to avoid downloading a language twice.
package mediaprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/subfile"
)

// ErrUnavailable means ffprobe was not found, so embedded tracks cannot
// be read.
var ErrUnavailable = errors.New("ffprobe is not available")

// Track is a subtitle stream inside a video file.
type Track struct {
	// Index is the stream's index within the file.
	Index int
	// Language is empty when the track is untagged or tagged "und".
	Language language.Code
	// Codec is ffprobe's codec name, e.g. "subrip", "ass", "hdmv_pgs_subtitle".
	Codec           string
	Title           string
	Forced          bool
	HearingImpaired bool
	// Text is false for image-based tracks (PGS, VobSub), which many
	// players cannot restyle and some cannot show at all.
	Text bool
}

// Sidecar is a subtitle file beside a video.
type Sidecar struct {
	Path string
	// Language is empty when the file name carries no language, as in
	// "Movie.srt".
	Language        language.Code
	Forced          bool
	HearingImpaired bool
}

// Prober runs ffprobe. The zero value and a Prober built with an empty
// path are valid and report ErrUnavailable.
type Prober struct {
	path    string
	timeout time.Duration
	metrics *proberMetrics
}

// New returns a Prober using the ffprobe binary at path; an empty path
// makes embedded-track detection unavailable.
func New(path string) *Prober {
	return &Prober{path: path, timeout: 30 * time.Second}
}

// Available reports whether ffprobe can be run.
func (p *Prober) Available() bool { return p != nil && p.path != "" }

// Embedded lists the subtitle tracks inside a video. videoPath must be an
// absolute path that has already been checked against the media roots.
func (p *Prober) Embedded(ctx context.Context, videoPath string) ([]Track, error) {
	if !p.Available() {
		return nil, ErrUnavailable
	}
	if !filepath.IsAbs(videoPath) {
		// An absolute path cannot be mistaken for an ffprobe option.
		return nil, fmt.Errorf("mediaprobe: an absolute path is required")
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	//nolint:gosec // fixed binary and arguments; the path is absolute and root-checked by the caller
	cmd := exec.CommandContext(ctx, p.path,
		"-v", "error",
		"-print_format", "json",
		"-show_streams",
		"-select_streams", "s",
		"-i", videoPath,
	)
	start := time.Now()
	out, err := cmd.Output()
	p.metrics.ran(ctx, start, err)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			msg := strings.TrimSpace(string(exitErr.Stderr))
			if len(msg) > 200 {
				msg = msg[:200]
			}
			return nil, fmt.Errorf("ffprobe could not read the file: %s", msg)
		}
		return nil, fmt.Errorf("running ffprobe: %w", err)
	}
	return parse(out)
}

type ffprobeOutput struct {
	Streams []struct {
		Index     int    `json:"index"`
		CodecName string `json:"codec_name"`
		Tags      struct {
			Language string `json:"language"`
			Title    string `json:"title"`
		} `json:"tags"`
		Disposition struct {
			Forced          int `json:"forced"`
			HearingImpaired int `json:"hearing_impaired"`
		} `json:"disposition"`
	} `json:"streams"`
}

// imageCodecs are bitmap subtitle formats.
var imageCodecs = map[string]bool{
	"hdmv_pgs_subtitle": true, "dvd_subtitle": true, "dvb_subtitle": true, "xsub": true,
}

func parse(out []byte) ([]Track, error) {
	var raw ffprobeOutput
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("unexpected ffprobe output: %w", err)
	}
	tracks := make([]Track, 0, len(raw.Streams))
	for _, s := range raw.Streams {
		t := Track{
			Index:           s.Index,
			Codec:           s.CodecName,
			Title:           s.Tags.Title,
			Forced:          s.Disposition.Forced == 1,
			HearingImpaired: s.Disposition.HearingImpaired == 1,
			Text:            !imageCodecs[s.CodecName],
		}
		// An untagged or "und" track has no known language.
		if code, err := language.Parse(s.Tags.Language); err == nil {
			t.Language = code
		}
		// Many files mark these only in the track title.
		title := strings.ToLower(s.Tags.Title)
		if strings.Contains(title, "forced") {
			t.Forced = true
		}
		if strings.Contains(title, "sdh") || strings.Contains(title, "hearing impaired") {
			t.HearingImpaired = true
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

// Sidecars lists the subtitle files that belong to a video: files in the
// same folder named "<video name>[.<lang>][.hi][.forced].<subtitle ext>".
func Sidecars(videoPath string) ([]Sidecar, error) {
	dir := filepath.Dir(videoPath)
	stem := strings.TrimSuffix(filepath.Base(videoPath), filepath.Ext(videoPath))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading the video's folder: %w", err)
	}
	var out []Sidecar
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !subfile.IsSubtitleExt(filepath.Ext(name)) {
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimSuffix(name, filepath.Ext(name)), stem)
		if !ok || (rest != "" && !strings.HasPrefix(rest, ".")) {
			// "Show.S01E01.mkv" does not own "Show.S01E010.en.srt".
			continue
		}
		sc := Sidecar{Path: filepath.Join(dir, name)}
		for _, tok := range strings.Split(strings.TrimPrefix(rest, "."), ".") {
			switch strings.ToLower(tok) {
			case "":
			case "forced":
				sc.Forced = true
			case "hi", "sdh", "cc":
				sc.HearingImpaired = true
			default:
				if code, err := language.Parse(tok); err == nil && sc.Language == "" {
					sc.Language = code
				}
			}
		}
		out = append(out, sc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
