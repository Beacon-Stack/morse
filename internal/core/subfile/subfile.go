// Package subfile turns a provider download into a subtitle file on disk,
// next to its video: unpack, convert to UTF-8, check it is a subtitle,
// name it for the media server, and write it atomically.
//
// It is also the gate for every file path that reaches Morse through the
// API. Morse only reads videos and writes subtitles inside the configured
// media roots.
package subfile

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/release"
)

// MaxSubtitleBytes caps one unpacked subtitle file. Real ones are well
// under a megabyte; the cap stops a zip bomb.
const MaxSubtitleBytes = 8 << 20

// Errors callers map to HTTP statuses.
var (
	// ErrOutsideRoots means the path is not inside any media root.
	ErrOutsideRoots = errors.New("path is outside the configured media folders")
	// ErrNotVideo means the path is not a video file Morse can use.
	ErrNotVideo = errors.New("not a video file")
	// ErrExists means a subtitle is already there and overwrite was not asked for.
	ErrExists = errors.New("a subtitle file already exists")
	// ErrNotSubtitle means the download did not contain a usable subtitle.
	ErrNotSubtitle = errors.New("download does not contain a usable subtitle")
)

// subtitleExts are the formats Morse keeps, most preferred first.
var subtitleExts = []string{".srt", ".ass", ".ssa", ".vtt", ".sub"}

// IsSubtitleExt reports whether ext (with its dot) is a subtitle format.
func IsSubtitleExt(ext string) bool {
	ext = strings.ToLower(ext)
	for _, e := range subtitleExts {
		if e == ext {
			return true
		}
	}
	return false
}

// ── Path safety ───────────────────────────────────────────────────────────

// ResolveVideo checks that path names an existing video file inside one of
// the media roots and returns its real, symlink-free path.
//
// Both the roots and the path are resolved through symlinks before they
// are compared, so neither "/data/../etc/x.mkv" nor a symlink inside the
// library that points elsewhere can lead outside the roots.
func ResolveVideo(roots []string, path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: an absolute path is required", ErrOutsideRoots)
	}
	if !release.IsVideoFile(path) {
		return "", ErrNotVideo
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Do not reveal whether a path outside the roots exists.
			if !lexicallyInside(roots, filepath.Clean(path)) {
				return "", ErrOutsideRoots
			}
			return "", fmt.Errorf("video file not found: %w", os.ErrNotExist)
		}
		return "", ErrOutsideRoots
	}
	if !inside(roots, real) {
		return "", ErrOutsideRoots
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return "", ErrNotVideo
	}
	if !release.IsVideoFile(real) {
		return "", ErrNotVideo
	}
	return real, nil
}

func lexicallyInside(roots []string, path string) bool {
	for _, r := range roots {
		if rel, err := filepath.Rel(filepath.Clean(r), path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "." {
			return true
		}
	}
	return false
}

// inside reports whether real (already symlink-free) is strictly below one
// of the roots, comparing against each root's own symlink-free path.
func inside(roots []string, real string) bool {
	for _, r := range roots {
		realRoot, err := filepath.EvalSymlinks(filepath.Clean(r))
		if err != nil {
			continue // root missing: nothing can be inside it
		}
		rel, err := filepath.Rel(realRoot, real)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return true
	}
	return false
}

// ResolveSubtitle checks that path names an existing subtitle file inside
// one of the media roots and returns its real, symlink-free path. Morse
// keeps subtitle paths in its database; they go through this before a file
// is renamed or removed, so a tampered or stale row cannot point Morse at
// a file outside the library.
func ResolveSubtitle(roots []string, path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: an absolute path is required", ErrOutsideRoots)
	}
	if !IsSubtitleExt(filepath.Ext(path)) {
		return "", ErrNotSubtitle
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && lexicallyInside(roots, filepath.Clean(path)) {
			return "", fmt.Errorf("subtitle file not found: %w", os.ErrNotExist)
		}
		return "", ErrOutsideRoots
	}
	if !inside(roots, real) {
		return "", ErrOutsideRoots
	}
	st, err := os.Lstat(real)
	if err != nil || !st.Mode().IsRegular() || !IsSubtitleExt(filepath.Ext(real)) {
		return "", ErrNotSubtitle
	}
	return real, nil
}

// FormerVideo checks a path where a video used to be (it has since been
// renamed or deleted, so ResolveVideo cannot be used) and returns the
// forms it may be recorded under: the cleaned path, and the path with the
// part of it that still exists resolved through symlinks.
//
// The result is for looking a video up in Morse's records. It names no
// file that exists and must not be opened, written or removed.
func FormerVideo(roots []string, path string) ([]string, error) {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return nil, fmt.Errorf("%w: an absolute path is required", ErrOutsideRoots)
	}
	if !release.IsVideoFile(path) {
		return nil, ErrNotVideo
	}
	clean := filepath.Clean(path)
	lexical := lexicallyInside(roots, clean)

	// Resolve the deepest folder that still exists and re-attach the rest.
	resolved := ""
	rest := filepath.Base(clean)
	for dir := filepath.Dir(clean); ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			resolved = filepath.Join(real, rest)
			break
		}
		if dir == filepath.Dir(dir) {
			break
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
	var out []string
	if lexical {
		out = append(out, clean)
	}
	if resolved != "" && inside(roots, resolved) && (len(out) == 0 || out[0] != resolved) {
		out = append(out, resolved)
	}
	if len(out) == 0 {
		return nil, ErrOutsideRoots
	}
	return out, nil
}

// Move renames a subtitle file without ever replacing another file: when
// something is already at dst it returns ErrExists and leaves both alone.
// Both paths must already be checked against the media roots.
func Move(src, dst string) error {
	err := os.Link(src, dst)
	switch {
	case err == nil:
		return os.Remove(src)
	case errors.Is(err, os.ErrExist):
		return fmt.Errorf("%w: %s", ErrExists, filepath.Base(dst))
	}
	// Filesystems without hard links: check, then rename.
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%w: %s", ErrExists, filepath.Base(dst))
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("moving subtitle file: %w", err)
	}
	return nil
}

// ── Naming ────────────────────────────────────────────────────────────────

// Options describe the subtitle being saved.
type Options struct {
	Language        language.Code
	HearingImpaired bool
	Forced          bool
	// Overwrite replaces an existing file with the same name.
	Overwrite bool
}

// Path returns where a subtitle for the video goes:
// "<video name>.<lang>[.hi][.forced]<ext>" beside the video. Plex, Jellyfin
// and Emby all read the language and the hi/forced markers from this form.
func Path(videoPath string, o Options, ext string) string {
	base := strings.TrimSuffix(videoPath, filepath.Ext(videoPath))
	name := base + "." + o.Language.String()
	if o.HearingImpaired {
		name += ".hi"
	}
	if o.Forced {
		name += ".forced"
	}
	return name + strings.ToLower(ext)
}

// ── Unpacking ─────────────────────────────────────────────────────────────

// Extract returns the subtitle inside a provider download and its
// extension. The download is either the subtitle itself or a zip archive;
// from an archive, the most preferred subtitle format is taken.
func Extract(name string, data []byte) (content []byte, ext string, err error) {
	if len(data) == 0 {
		return nil, "", fmt.Errorf("%w: empty file", ErrNotSubtitle)
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return extractZip(data)
	}
	if bytes.HasPrefix(data, []byte("Rar!")) || bytes.HasPrefix(data, []byte("7z\xbc\xaf")) || bytes.HasPrefix(data, []byte("\x1f\x8b")) {
		return nil, "", fmt.Errorf("%w: unsupported archive format", ErrNotSubtitle)
	}
	if len(data) > MaxSubtitleBytes {
		return nil, "", fmt.Errorf("%w: file is larger than %d bytes", ErrNotSubtitle, MaxSubtitleBytes)
	}
	ext = strings.ToLower(filepath.Ext(name))
	if !IsSubtitleExt(ext) {
		ext = ".srt"
	}
	return data, ext, nil
}

func extractZip(data []byte) ([]byte, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", fmt.Errorf("%w: unreadable zip archive", ErrNotSubtitle)
	}
	var pick *zip.File
	pickRank := len(subtitleExts)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f.Name))
		for rank, e := range subtitleExts {
			if e == ext && rank < pickRank {
				pick, pickRank = f, rank
			}
		}
	}
	if pick == nil {
		return nil, "", fmt.Errorf("%w: no subtitle file in the archive", ErrNotSubtitle)
	}
	// The declared size can lie; read through a hard cap instead. Only
	// the entry's bytes are used: its name never becomes a path on disk.
	rc, err := pick.Open()
	if err != nil {
		return nil, "", fmt.Errorf("%w: unreadable archive entry", ErrNotSubtitle)
	}
	defer rc.Close()
	content, err := io.ReadAll(io.LimitReader(rc, MaxSubtitleBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("%w: unreadable archive entry", ErrNotSubtitle)
	}
	if len(content) > MaxSubtitleBytes {
		return nil, "", fmt.Errorf("%w: subtitle is larger than %d bytes", ErrNotSubtitle, MaxSubtitleBytes)
	}
	return content, subtitleExts[pickRank], nil
}

// ── Text encoding ─────────────────────────────────────────────────────────

// legacyCodepages is the single-byte encoding old subtitles in a language
// were usually saved in. Anything not listed is read as Windows-1252.
var legacyCodepages = map[language.Code]*charmap.Charmap{
	"cs": charmap.Windows1250, "pl": charmap.Windows1250, "hu": charmap.Windows1250,
	"sk": charmap.Windows1250, "sl": charmap.Windows1250, "hr": charmap.Windows1250,
	"ro": charmap.Windows1250, "bs": charmap.Windows1250, "sq": charmap.Windows1250,
	"ru": charmap.Windows1251, "bg": charmap.Windows1251, "uk": charmap.Windows1251,
	"sr": charmap.Windows1251, "mk": charmap.Windows1251, "be": charmap.Windows1251,
	"el": charmap.Windows1253, "tr": charmap.Windows1254, "he": charmap.Windows1255,
	"ar": charmap.Windows1256, "fa": charmap.Windows1256,
	"et": charmap.Windows1257, "lv": charmap.Windows1257, "lt": charmap.Windows1257,
	"vi": charmap.Windows1258, "th": charmap.Windows874,
}

// ToUTF8 converts subtitle text to UTF-8 without a byte-order mark and
// reports which encoding it was read as. Media players handle UTF-8
// reliably and guess wrongly at everything else.
func ToUTF8(data []byte, lang language.Code) (out []byte, from string, err error) {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return data[3:], "utf-8", nil
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		return decode(data, unicode.UTF16(unicode.LittleEndian, unicode.UseBOM), "utf-16le")
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		return decode(data, unicode.UTF16(unicode.BigEndian, unicode.UseBOM), "utf-16be")
	case utf8.Valid(data):
		return data, "utf-8", nil
	}
	cp, ok := legacyCodepages[lang.Base()]
	if !ok {
		cp = charmap.Windows1252
	}
	return decode(data, cp, strings.ToLower(cp.String()))
}

func decode(data []byte, enc encoding.Encoding, name string) ([]byte, string, error) {
	out, err := enc.NewDecoder().Bytes(data)
	if err != nil {
		return nil, "", fmt.Errorf("%w: text is not valid %s", ErrNotSubtitle, name)
	}
	return out, name, nil
}

// looksLikeSubtitle is a sanity check that catches an HTML error page or a
// "download limit reached" text saved as a .srt.
func looksLikeSubtitle(text []byte, ext string) bool {
	if len(bytes.TrimSpace(text)) == 0 {
		return false
	}
	head := bytes.ToLower(bytes.TrimSpace(text[:min(len(text), 512)]))
	if bytes.HasPrefix(head, []byte("<!doctype")) || bytes.HasPrefix(head, []byte("<html")) {
		return false
	}
	switch ext {
	case ".srt", ".vtt":
		return bytes.Contains(text, []byte("-->"))
	case ".ass", ".ssa":
		return bytes.Contains(bytes.ToLower(text), []byte("[script info]")) || bytes.Contains(text, []byte("Dialogue:"))
	}
	return true
}

// ── Writing ───────────────────────────────────────────────────────────────

// Saved describes a subtitle file that was written.
type Saved struct {
	Path     string // where it was written
	Bytes    int    // size on disk
	Encoding string // what the download was read as before conversion
}

// Save unpacks a provider download, converts it to UTF-8 and writes it
// beside the video. videoPath must come from ResolveVideo.
//
// The file is written to a temporary name in the same folder and renamed
// into place, so a media server scanning the folder never sees half a
// subtitle and a failure leaves no partial file behind.
func Save(videoPath string, downloadName string, data []byte, o Options) (*Saved, error) {
	if o.Language == "" {
		return nil, fmt.Errorf("a language is required")
	}
	content, ext, err := Extract(downloadName, data)
	if err != nil {
		return nil, err
	}
	text, from, err := ToUTF8(content, o.Language)
	if err != nil {
		return nil, err
	}
	if !looksLikeSubtitle(text, ext) {
		return nil, fmt.Errorf("%w: the content is not %s subtitle text", ErrNotSubtitle, strings.TrimPrefix(ext, "."))
	}

	dest := Path(videoPath, o, ext)
	if !o.Overwrite {
		if _, err := os.Lstat(dest); err == nil {
			return nil, fmt.Errorf("%w: %s", ErrExists, filepath.Base(dest))
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), ".morse-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("creating subtitle file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(text); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("writing subtitle file: %w", err)
	}
	// World-readable like the video beside it, so the media server's
	// user can read it whatever user Morse runs as.
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, fmt.Errorf("setting subtitle file permissions: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("writing subtitle file: %w", err)
	}
	defer cleanup() // a no-op once the temp file has been renamed away

	if o.Overwrite {
		if err := os.Rename(tmpName, dest); err != nil {
			return nil, fmt.Errorf("saving subtitle file: %w", err)
		}
		return &Saved{Path: dest, Bytes: len(text), Encoding: from}, nil
	}

	// Without overwrite, Rename is wrong: it would silently replace a
	// file that appeared after the check above. Link fails instead.
	err = os.Link(tmpName, dest)
	switch {
	case err == nil:
		return &Saved{Path: dest, Bytes: len(text), Encoding: from}, nil
	case errors.Is(err, os.ErrExist):
		return nil, fmt.Errorf("%w: %s", ErrExists, filepath.Base(dest))
	}
	// Filesystems without hard links (some network shares): create the
	// file exclusively and write it directly.
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // subtitle files are meant to be world-readable
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("%w: %s", ErrExists, filepath.Base(dest))
		}
		return nil, fmt.Errorf("saving subtitle file: %w", err)
	}
	if _, err := f.Write(text); err != nil {
		_ = f.Close()
		_ = os.Remove(dest)
		return nil, fmt.Errorf("writing subtitle file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dest)
		return nil, fmt.Errorf("writing subtitle file: %w", err)
	}
	return &Saved{Path: dest, Bytes: len(text), Encoding: from}, nil
}
