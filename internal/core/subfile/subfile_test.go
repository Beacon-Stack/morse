package subfile

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"

	"github.com/beacon-stack/morse/internal/core/language"
)

const srt = "1\r\n00:00:01,000 --> 00:00:02,000\r\nHello there\r\n"

func mkfile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ── ResolveVideo: the path gate ───────────────────────────────────────────

// layout builds a media root with a video, plus a folder outside the root.
func layout(t *testing.T) (root, video, outside string) {
	t.Helper()
	// EvalSymlinks: on some systems the temp dir itself is a symlink.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(base, "data")
	video = mkfile(t, filepath.Join(root, "tv", "Show", "Show.S01E01.mkv"), "video")
	outside = filepath.Join(base, "outside")
	mkfile(t, filepath.Join(outside, "secret.mkv"), "secret")
	return root, video, outside
}

func TestResolveVideo_Accepts(t *testing.T) {
	root, video, _ := layout(t)
	for _, p := range []string{
		video,
		filepath.Join(root, "tv", "Show", "..", "Show", "Show.S01E01.mkv"),
		filepath.Join(root, "tv") + "//Show/./Show.S01E01.mkv",
	} {
		got, err := ResolveVideo([]string{root}, p)
		if err != nil || got != video {
			t.Errorf("ResolveVideo(%q) = %q, %v; want %q", p, got, err, video)
		}
	}
}

// Headline: no path may lead Morse outside the media roots.
func TestResolveVideo_RejectsEscapes(t *testing.T) {
	root, video, outside := layout(t)
	secret := filepath.Join(outside, "secret.mkv")

	// A symlink inside the library pointing at a file outside it.
	linkFile := filepath.Join(root, "tv", "link.mkv")
	if err := os.Symlink(secret, linkFile); err != nil {
		t.Fatal(err)
	}
	// A symlinked folder inside the library pointing outside it.
	linkDir := filepath.Join(root, "linkdir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"outside the root":           secret,
		"dot-dot out of the root":    filepath.Join(root, "..", "outside", "secret.mkv"),
		"symlinked file":             linkFile,
		"through a symlinked folder": filepath.Join(linkDir, "secret.mkv"),
		"relative path":              "tv/Show/Show.S01E01.mkv",
		"empty":                      "",
		"the root itself":            root,
		"prefix sibling of the root": root + "-other/x.mkv",
		"NUL byte":                   video + "\x00.mkv",
		"missing file outside":       filepath.Join(outside, "nope.mkv"),
		"/etc/passwd":                "/etc/passwd",
	}
	for name, p := range cases {
		got, err := ResolveVideo([]string{root}, p)
		if err == nil {
			t.Errorf("%s: ResolveVideo(%q) = %q; want an error", name, p, got)
		}
	}
	// With no roots configured, nothing is allowed.
	if _, err := ResolveVideo(nil, video); !errors.Is(err, ErrOutsideRoots) {
		t.Errorf("no roots: err = %v; want ErrOutsideRoots", err)
	}
}

func TestResolveVideo_ErrorsAreSpecific(t *testing.T) {
	root, _, outside := layout(t)
	notVideo := mkfile(t, filepath.Join(root, "notes.txt"), "x")
	dir := filepath.Join(root, "folder.mkv")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := ResolveVideo([]string{root}, notVideo); !errors.Is(err, ErrNotVideo) {
		t.Errorf("text file: err = %v; want ErrNotVideo", err)
	}
	if _, err := ResolveVideo([]string{root}, dir); !errors.Is(err, ErrNotVideo) {
		t.Errorf("folder named like a video: err = %v; want ErrNotVideo", err)
	}
	if _, err := ResolveVideo([]string{root}, filepath.Join(root, "tv", "gone.mkv")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file inside the root: err = %v; want os.ErrNotExist", err)
	}
	// A missing file outside the roots must look the same as an existing
	// one, so the API cannot be used to probe the filesystem.
	_, errMissing := ResolveVideo([]string{root}, filepath.Join(outside, "nope.mkv"))
	_, errExisting := ResolveVideo([]string{root}, filepath.Join(outside, "secret.mkv"))
	if !errors.Is(errMissing, ErrOutsideRoots) || !errors.Is(errExisting, ErrOutsideRoots) {
		t.Errorf("outside the roots: missing=%v existing=%v; both must be ErrOutsideRoots", errMissing, errExisting)
	}
}

// A media root that is itself a symlink (common with NAS mounts) works.
func TestResolveVideo_SymlinkedRoot(t *testing.T) {
	root, video, _ := layout(t)
	alias := filepath.Join(filepath.Dir(root), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveVideo([]string{alias}, filepath.Join(alias, "tv", "Show", "Show.S01E01.mkv"))
	if err != nil || got != video {
		t.Fatalf("symlinked root: %q, %v; want %q", got, err, video)
	}
}

// ── Naming ────────────────────────────────────────────────────────────────

func TestPath(t *testing.T) {
	v := "/data/tv/Show/Show.S01E01.1080p.mkv"
	cases := []struct {
		o    Options
		ext  string
		want string
	}{
		{Options{Language: "en"}, ".srt", "/data/tv/Show/Show.S01E01.1080p.en.srt"},
		{Options{Language: "pt-br"}, ".SRT", "/data/tv/Show/Show.S01E01.1080p.pt-br.srt"},
		{Options{Language: "en", HearingImpaired: true}, ".srt", "/data/tv/Show/Show.S01E01.1080p.en.hi.srt"},
		{Options{Language: "en", Forced: true}, ".ass", "/data/tv/Show/Show.S01E01.1080p.en.forced.ass"},
		{Options{Language: "en", HearingImpaired: true, Forced: true}, ".srt", "/data/tv/Show/Show.S01E01.1080p.en.hi.forced.srt"},
	}
	for _, c := range cases {
		if got := Path(v, c.o, c.ext); got != c.want {
			t.Errorf("Path(%+v, %q) = %q; want %q", c.o, c.ext, got, c.want)
		}
	}
}

// ── Extract ───────────────────────────────────────────────────────────────

func TestExtract_PlainFile(t *testing.T) {
	content, ext, err := Extract("Show.S01E01.en.srt", []byte(srt))
	if err != nil || ext != ".srt" || string(content) != srt {
		t.Fatalf("got %q, %q, %v", content, ext, err)
	}
	// No usable name: assume SubRip, the format nearly every site serves.
	if _, ext, _ := Extract("", []byte(srt)); ext != ".srt" {
		t.Errorf("ext = %q; want .srt", ext)
	}
	if _, ext, _ := Extract("x.ASS", []byte("[Script Info]")); ext != ".ass" {
		t.Errorf("ext = %q; want .ass", ext)
	}
}

func TestExtract_Zip(t *testing.T) {
	z := zipOf(t, map[string]string{
		"readme.nfo":            "ads",
		"subs/Show.S01E01.ass":  "[Script Info]\nDialogue: x",
		"subs/Show.S01E01.srt":  srt,
		"../../etc/cron.d/evil": "* * * * * root rm -rf /",
	})
	content, ext, err := Extract("download.zip", z)
	if err != nil {
		t.Fatal(err)
	}
	if ext != ".srt" || string(content) != srt {
		t.Errorf("picked %q %q; want the .srt (most preferred format)", ext, content)
	}
}

func TestExtract_Rejects(t *testing.T) {
	cases := map[string][]byte{
		"empty":             nil,
		"zip without subs":  zipOf(t, map[string]string{"readme.txt": "hi", "a.exe": "MZ"}),
		"broken zip":        []byte("PK\x03\x04 not really a zip"),
		"rar":               []byte("Rar!\x1a\x07\x00..."),
		"gzip":              []byte("\x1f\x8b\x08..."),
		"oversized plain":   bytes.Repeat([]byte("a"), MaxSubtitleBytes+1),
		"zip bomb (1 file)": zipOf(t, map[string]string{"big.srt": strings.Repeat("0", MaxSubtitleBytes+1)}),
	}
	for name, data := range cases {
		if _, _, err := Extract("x.srt", data); !errors.Is(err, ErrNotSubtitle) {
			t.Errorf("%s: err = %v; want ErrNotSubtitle", name, err)
		}
	}
}

// ── ToUTF8 ────────────────────────────────────────────────────────────────

func TestToUTF8(t *testing.T) {
	utf16le, _ := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("Café"))
	utf16be, _ := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("Café"))
	cp1252, _ := charmap.Windows1252.NewEncoder().Bytes([]byte("Café déjà"))
	cp1250, _ := charmap.Windows1250.NewEncoder().Bytes([]byte("Žluťoučký kůň"))
	cp1251, _ := charmap.Windows1251.NewEncoder().Bytes([]byte("Привет"))
	cp1253, _ := charmap.Windows1253.NewEncoder().Bytes([]byte("Γειά σου"))

	cases := []struct {
		name     string
		in       []byte
		lang     language.Code
		want     string
		wantFrom string
	}{
		{"plain utf-8", []byte("Café"), "fr", "Café", "utf-8"},
		{"utf-8 with BOM", append([]byte{0xEF, 0xBB, 0xBF}, "Café"...), "fr", "Café", "utf-8"},
		{"utf-16 LE", utf16le, "fr", "Café", "utf-16le"},
		{"utf-16 BE", utf16be, "fr", "Café", "utf-16be"},
		{"western legacy", cp1252, "fr", "Café déjà", "windows 1252"},
		{"unknown language falls back to western", cp1252, "xx", "Café déjà", "windows 1252"},
		{"czech legacy", cp1250, "cs", "Žluťoučký kůň", "windows 1250"},
		{"russian legacy", cp1251, "ru", "Привет", "windows 1251"},
		{"greek legacy", cp1253, "el", "Γειά σου", "windows 1253"},
		{"regional code uses its base language", cp1251, "ru-ru", "Привет", "windows 1251"},
	}
	for _, c := range cases {
		got, from, err := ToUTF8(c.in, c.lang)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if string(got) != c.want || from != c.wantFrom {
			t.Errorf("%s: got %q from %q; want %q from %q", c.name, got, from, c.want, c.wantFrom)
		}
	}
}

// ── Save ──────────────────────────────────────────────────────────────────

func TestSave_WritesBesideVideo(t *testing.T) {
	_, video, _ := layout(t)
	saved, err := Save(video, "whatever.srt", []byte(srt), Options{Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSuffix(video, ".mkv") + ".en.srt"
	if saved.Path != want || saved.Encoding != "utf-8" || saved.Bytes != len(srt) {
		t.Errorf("saved = %+v; want path %q", saved, want)
	}
	got, err := os.ReadFile(want)
	if err != nil || string(got) != srt {
		t.Fatalf("file content = %q, %v", got, err)
	}
	st, _ := os.Stat(want)
	if st.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v; want 0644 so the media server can read it", st.Mode().Perm())
	}
	assertNoTempFiles(t, filepath.Dir(video))
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".morse-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestSave_ConvertsLegacyEncodingFromZip(t *testing.T) {
	_, video, _ := layout(t)
	legacy, _ := charmap.Windows1251.NewEncoder().Bytes([]byte("1\n00:00:01,000 --> 00:00:02,000\nПривет\n"))
	z := zipOf(t, map[string]string{"sub.srt": string(legacy)})
	saved, err := Save(video, "x.zip", z, Options{Language: "ru", HearingImpaired: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(saved.Path, ".ru.hi.srt") || saved.Encoding != "windows 1251" {
		t.Errorf("saved = %+v", saved)
	}
	got, _ := os.ReadFile(saved.Path)
	if !strings.Contains(string(got), "Привет") {
		t.Errorf("content was not converted to UTF-8: %q", got)
	}
}

// An existing subtitle is the person's file until Morse is told otherwise.
func TestSave_DoesNotOverwriteUnlessAsked(t *testing.T) {
	_, video, _ := layout(t)
	dest := strings.TrimSuffix(video, ".mkv") + ".en.srt"
	mkfile(t, dest, "my hand-fixed subtitle")

	_, err := Save(video, "a.srt", []byte(srt), Options{Language: "en"})
	if !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v; want ErrExists", err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "my hand-fixed subtitle" {
		t.Fatalf("existing subtitle was changed: %q", got)
	}
	assertNoTempFiles(t, filepath.Dir(video))

	// A different language or marker is a different file.
	if _, err := Save(video, "a.srt", []byte(srt), Options{Language: "fr"}); err != nil {
		t.Errorf("another language should be written: %v", err)
	}

	if _, err := Save(video, "a.srt", []byte(srt), Options{Language: "en", Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != srt {
		t.Errorf("overwrite did not replace the file: %q", got)
	}
	assertNoTempFiles(t, filepath.Dir(video))
}

// A provider's error page or quota notice must not be saved as a subtitle.
func TestSave_RejectsNonSubtitleContent(t *testing.T) {
	_, video, _ := layout(t)
	for name, body := range map[string]string{
		"html error page": "<!DOCTYPE html><html><body>Too many requests</body></html>",
		"quota notice":    "You have reached your daily download limit.",
		"whitespace":      "  \r\n\r\n ",
	} {
		_, err := Save(video, "a.srt", []byte(body), Options{Language: "en"})
		if !errors.Is(err, ErrNotSubtitle) {
			t.Errorf("%s: err = %v; want ErrNotSubtitle", name, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(video))
	if len(entries) != 1 {
		t.Errorf("rejected downloads left files behind: %v", entries)
	}
	if _, err := Save(video, "a.srt", []byte(srt), Options{}); err == nil {
		t.Error("a missing language must be an error")
	}
}

func TestSave_UnwritableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	_, video, _ := layout(t)
	dir := filepath.Dir(video)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := Save(video, "a.srt", []byte(srt), Options{Language: "en"}); err == nil {
		t.Fatal("expected an error writing into a read-only folder")
	}
}

// ── Paths Morse keeps in its database ─────────────────────────────────────

func TestResolveSubtitle_RejectsEscapes(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "media")
	write := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write(filepath.Join(root, "tv", "Show.en.srt"))
	outside := write(filepath.Join(base, "outside.srt"))
	video := write(filepath.Join(root, "tv", "Show.mkv"))
	link := filepath.Join(root, "link.srt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	sibling := write(filepath.Join(base, "media-other", "x.srt"))

	if got, err := ResolveSubtitle([]string{root}, good); err != nil || got != good {
		t.Fatalf("a subtitle in the library: %q, %v", got, err)
	}
	for name, p := range map[string]string{
		"outside":         outside,
		"dot-dot":         filepath.Join(root, "..", "outside.srt"),
		"symlink":         link,
		"relative":        "media/tv/Show.en.srt",
		"sibling":         sibling,
		"not a subtitle":  video,
		"system file":     "/etc/passwd",
		"folder":          filepath.Join(root, "tv"),
		"missing outside": filepath.Join(base, "nope.srt"),
		"empty":           "",
	} {
		if got, err := ResolveSubtitle([]string{root}, p); err == nil {
			t.Errorf("%s: resolved to %q; want it refused", name, got)
		}
	}
	if _, err := ResolveSubtitle([]string{root}, filepath.Join(root, "tv", "gone.srt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing inside the library: %v; want os.ErrNotExist", err)
	}
}

func TestFormerVideo(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(base, "disk", "media")
	if err := os.MkdirAll(filepath.Join(real, "tv"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The media root is itself a symlink, as with /data -> /mnt/pool/media.
	root := filepath.Join(base, "data")
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}

	// The folder the video was in is gone too; the record holds the
	// symlink-free path, so that form must be offered.
	got, err := FormerVideo([]string{root}, filepath.Join(root, "tv", "Old Folder", "Show.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(real, "tv", "Old Folder", "Show.mkv")
	found := false
	for _, p := range got {
		found = found || p == want
	}
	if !found {
		t.Errorf("FormerVideo = %v; want it to include %s", got, want)
	}

	for name, p := range map[string]string{
		"outside":     filepath.Join(base, "elsewhere", "Show.mkv"),
		"dot-dot":     filepath.Join(root, "..", "Show.mkv"),
		"relative":    "data/tv/Show.mkv",
		"not a video": filepath.Join(root, "tv", "notes.txt"),
		"sibling":     filepath.Join(base, "data-other", "Show.mkv"),
		"empty":       "",
	} {
		if got, err := FormerVideo([]string{root}, p); err == nil {
			t.Errorf("%s: %v; want it refused", name, got)
		}
	}
}

func TestMove_NeverReplaces(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.en.srt")
	dst := filepath.Join(dir, "b.en.srt")
	if err := os.WriteFile(src, []byte("moved"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Move(src, dst); !errors.Is(err, ErrExists) {
		t.Fatalf("Move onto an existing file: %v; want ErrExists", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "already here" {
		t.Fatalf("REGRESSION: Move replaced a file: %q", got)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("the source was lost when the move was refused")
	}

	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := Move(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "moved" {
		t.Errorf("after Move: %q", got)
	}
	if _, err := os.Stat(src); err == nil {
		t.Error("the source is still there after a move")
	}
}
