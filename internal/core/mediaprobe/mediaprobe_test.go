package mediaprobe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Trimmed from real `ffprobe -show_streams -select_streams s` output.
const ffprobeJSON = `{"streams": [
  {"index": 2, "codec_name": "subrip", "codec_type": "subtitle",
   "disposition": {"default": 1, "forced": 0, "hearing_impaired": 0},
   "tags": {"language": "eng", "title": "English"}},
  {"index": 3, "codec_name": "subrip",
   "disposition": {"forced": 0, "hearing_impaired": 0},
   "tags": {"language": "eng", "title": "English (SDH)"}},
  {"index": 4, "codec_name": "ass",
   "disposition": {"forced": 1, "hearing_impaired": 0},
   "tags": {"language": "fre"}},
  {"index": 5, "codec_name": "hdmv_pgs_subtitle",
   "disposition": {"forced": 0, "hearing_impaired": 1},
   "tags": {"language": "por", "title": "Brazilian"}},
  {"index": 6, "codec_name": "subrip", "disposition": {}, "tags": {"language": "und", "title": "Signs (Forced)"}},
  {"index": 7, "codec_name": "subrip"}
]}`

func TestParse(t *testing.T) {
	got, err := parse([]byte(ffprobeJSON))
	if err != nil {
		t.Fatal(err)
	}
	want := []Track{
		{Index: 2, Language: "en", Codec: "subrip", Title: "English", Text: true},
		{Index: 3, Language: "en", Codec: "subrip", Title: "English (SDH)", HearingImpaired: true, Text: true},
		{Index: 4, Language: "fr", Codec: "ass", Forced: true, Text: true},
		{Index: 5, Language: "pt", Codec: "hdmv_pgs_subtitle", Title: "Brazilian", HearingImpaired: true, Text: false},
		{Index: 6, Language: "", Codec: "subrip", Title: "Signs (Forced)", Forced: true, Text: true},
		{Index: 7, Language: "", Codec: "subrip", Text: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d tracks; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("track %d\n  got  %+v\n  want %+v", i, got[i], want[i])
		}
	}
}

func TestParse_NoStreamsAndGarbage(t *testing.T) {
	if got, err := parse([]byte(`{"streams": []}`)); err != nil || len(got) != 0 {
		t.Errorf("no subtitle streams: %v, %v", got, err)
	}
	if got, err := parse([]byte(`{}`)); err != nil || len(got) != 0 {
		t.Errorf("empty object: %v, %v", got, err)
	}
	if _, err := parse([]byte(`not json`)); err == nil {
		t.Error("garbage output must be an error")
	}
}

func TestProber_Unavailable(t *testing.T) {
	for _, p := range []*Prober{nil, New(""), {}} {
		if p.Available() {
			t.Error("a prober without a path must be unavailable")
		}
		if _, err := p.Embedded(context.Background(), "/data/a.mkv"); !errors.Is(err, ErrUnavailable) {
			t.Errorf("err = %v; want ErrUnavailable", err)
		}
	}
	if _, err := New("/usr/bin/ffprobe").Embedded(context.Background(), "-version"); err == nil {
		t.Error("a relative path (which could be read as an option) must be refused")
	}
}

// End to end against the real ffprobe: build a small MKV with two tagged
// subtitle tracks using ffmpeg and read them back.
func TestEmbedded_RealFile(t *testing.T) {
	ffmpeg, err1 := exec.LookPath("ffmpeg")
	ffprobe, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		t.Skip("ffmpeg/ffprobe not installed")
	}
	dir := t.TempDir()
	srt := filepath.Join(dir, "in.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,100 --> 00:00:00,900\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "out.mkv")
	cmd := exec.Command(ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=64x64:d=1",
		"-i", srt, "-i", srt,
		"-map", "0:v", "-map", "1:s", "-map", "2:s",
		"-c:v", "mpeg4", "-c:s", "srt",
		"-metadata:s:s:0", "language=eng",
		"-metadata:s:s:1", "language=spa", "-metadata:s:s:1", "title=Español (SDH)",
		"-disposition:s:1", "forced",
		video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg could not build the test file: %v: %s", err, out)
	}

	tracks, err := New(ffprobe).Embedded(context.Background(), video)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks; want 2: %+v", len(tracks), tracks)
	}
	if tracks[0].Language != "en" || tracks[0].Codec != "subrip" || !tracks[0].Text || tracks[0].Forced {
		t.Errorf("track 0 = %+v", tracks[0])
	}
	if tracks[1].Language != "es" || !tracks[1].Forced || !tracks[1].HearingImpaired {
		t.Errorf("track 1 = %+v; want Spanish, forced, hearing impaired (from the title)", tracks[1])
	}

	// A file that is not a video is an error, not "no subtitles".
	if _, err := New(ffprobe).Embedded(context.Background(), srt+".missing"); err == nil {
		t.Error("a missing file must be an error")
	}
}

func TestSidecars(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "Show.S01E01.1080p.mkv")
	for _, name := range []string{
		"Show.S01E01.1080p.mkv",
		"Show.S01E01.1080p.en.srt",
		"Show.S01E01.1080p.en.hi.srt",
		"Show.S01E01.1080p.pt-BR.forced.ass",
		"Show.S01E01.1080p.eng.sdh.srt",
		"Show.S01E01.1080p.srt",        // no language
		"Show.S01E01.1080p.nfo",        // not a subtitle
		"Show.S01E010.1080p.en.srt",    // another episode
		"Show.S01E01.1080p-sample.srt", // another file sharing the prefix
		"Show.S01E02.1080p.en.srt",     // another episode
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "Show.S01E01.1080p.fr.srt"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := Sidecars(video)
	if err != nil {
		t.Fatal(err)
	}
	want := []Sidecar{
		{Path: filepath.Join(dir, "Show.S01E01.1080p.en.hi.srt"), Language: "en", HearingImpaired: true},
		{Path: filepath.Join(dir, "Show.S01E01.1080p.en.srt"), Language: "en"},
		{Path: filepath.Join(dir, "Show.S01E01.1080p.eng.sdh.srt"), Language: "en", HearingImpaired: true},
		{Path: filepath.Join(dir, "Show.S01E01.1080p.pt-BR.forced.ass"), Language: "pt-br", Forced: true},
		{Path: filepath.Join(dir, "Show.S01E01.1080p.srt")},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d sidecars; want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sidecar %d\n  got  %+v\n  want %+v", i, got[i], want[i])
		}
	}

	if _, err := Sidecars(filepath.Join(dir, "missing-folder", "a.mkv")); err == nil {
		t.Error("a missing folder must be an error")
	}
}
