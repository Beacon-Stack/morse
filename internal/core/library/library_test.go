package library_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/beacon-stack/morse/internal/core/language"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/provider"
	"github.com/beacon-stack/morse/internal/core/subfile"
	"github.com/beacon-stack/morse/internal/testutil"
)

type env struct {
	root     string
	profiles *profile.Service
	lib      *library.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	sqlDB := testutil.DB(t)
	root := testutil.MediaRoot(t)
	profiles := profile.New(sqlDB)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// No ffprobe: embedded tracks are unknown, as on a host without ffmpeg.
	lib := library.New(sqlDB, profiles, mediaprobe.New(""), []string{root}, nil, logger)
	return &env{root: root, profiles: profiles, lib: lib}
}

func (e *env) profile(t *testing.T, name string, items ...profile.Item) *profile.Profile {
	t.Helper()
	p, err := e.profiles.Create(context.Background(), profile.Input{Name: name, Items: items, MinScoreEpisode: 90, MinScoreMovie: 70})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *env) episode(t *testing.T, name string) (string, library.Request) {
	t.Helper()
	path := testutil.WriteFile(t, filepath.Join(e.root, "tv", "Show", name), "video")
	return path, library.Request{
		MediaType: provider.Episode, FilePath: path, SourceService: "pilot", SourceID: "42",
		Title: "Show", Season: 1, Episode: 2,
	}
}

func wantedLangs(d *library.Detail) []string {
	out := []string{}
	for _, w := range d.Wanted {
		s := w.Language.String()
		if w.Forced {
			s += "+forced"
		}
		out = append(out, s)
	}
	return out
}

func equal(a, b []string) bool {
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

func lang(s string) profile.Item { return profile.Item{Language: language.Code(s)} }

func TestUpsert_TracksWhatIsThereAndWantsTheRest(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.profile(t, "Default", lang("en"), lang("fr"), lang("pt"), profile.Item{Language: "en", Forced: true})
	video, req := e.episode(t, "Show.S01E02.mkv")
	dir := filepath.Dir(video)
	testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.en.srt"), testutil.SRT)
	// A regional variant covers the bare language.
	testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.pt-BR.srt"), testutil.SRT)
	// No language in the name: it is recorded but covers nothing.
	testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.srt"), testutil.SRT)
	// Another episode's subtitle is not this video's.
	testutil.WriteFile(t, filepath.Join(dir, "Show.S01E03.fr.srt"), testutil.SRT)

	d, created, err := e.lib.Upsert(ctx, req)
	if err != nil || !created {
		t.Fatalf("Upsert: created=%v err=%v", created, err)
	}
	if len(d.Subtitles) != 3 {
		t.Fatalf("subtitles = %+v; want the three files beside the video", d.Subtitles)
	}
	for _, s := range d.Subtitles {
		if s.Origin != library.OriginExisting {
			t.Errorf("%s origin = %s; want existing", s.Path, s.Origin)
		}
	}
	// A full English subtitle does not cover the forced one.
	if got := wantedLangs(d); !equal(got, []string{"en+forced", "fr"}) {
		t.Fatalf("wanted = %v; want en+forced and fr", got)
	}
	if d.Wanted[0].State != library.StateWanted || d.Wanted[0].NextSearchAt == "" {
		t.Errorf("new wanted item = %+v; want it due for a search", d.Wanted[0])
	}

	// The same request again changes nothing and creates nothing.
	firstWanted := d.Wanted[1].ID
	req.Title = "Show (2020)"
	d2, created, err := e.lib.Upsert(ctx, req)
	if err != nil || created {
		t.Fatalf("second Upsert: created=%v err=%v", created, err)
	}
	if d2.ID != d.ID || d2.Title != "Show (2020)" || len(d2.Subtitles) != 3 || d2.Wanted[1].ID != firstWanted {
		t.Errorf("second Upsert = %+v; want the same item updated in place, wanted rows kept", d2)
	}

	// A subtitle that appears on disk is picked up; one that disappears is dropped.
	testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.fr.srt"), testutil.SRT)
	if err := os.Remove(filepath.Join(dir, "Show.S01E02.en.srt")); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.Sync(ctx, d.ID, false); err != nil {
		t.Fatal(err)
	}
	d3, _ := e.lib.Get(ctx, d.ID)
	if got := wantedLangs(d3); !equal(got, []string{"en", "en+forced"}) {
		t.Fatalf("wanted after the folder changed = %v; want en and en+forced", got)
	}
}

func TestUpsert_Validation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	_, req := e.episode(t, "Show.S01E02.mkv")

	bad := req
	bad.FilePath = "/etc/passwd"
	if _, _, err := e.lib.Upsert(ctx, bad); !errors.Is(err, subfile.ErrNotVideo) && !errors.Is(err, subfile.ErrOutsideRoots) {
		t.Errorf("/etc/passwd: %v; want a path refusal", err)
	}
	outside := testutil.WriteFile(t, filepath.Join(filepath.Dir(e.root), "outside.mkv"), "v")
	bad = req
	bad.FilePath = outside
	if _, _, err := e.lib.Upsert(ctx, bad); !errors.Is(err, subfile.ErrOutsideRoots) {
		t.Errorf("video outside the media folder: %v; want ErrOutsideRoots", err)
	}
	bad = req
	bad.Episode = 0
	if _, _, err := e.lib.Upsert(ctx, bad); !errors.Is(err, library.ErrInvalid) {
		t.Errorf("episode without a number: %v; want ErrInvalid", err)
	}
	bad = req
	bad.ProfileID = "nope"
	if _, _, err := e.lib.Upsert(ctx, bad); !errors.Is(err, library.ErrUnknownProfile) {
		t.Errorf("unknown profile: %v; want ErrUnknownProfile", err)
	}
	if list, _ := e.lib.List(ctx, library.Filter{}); len(list) != 0 {
		t.Errorf("refused requests left %d items behind", len(list))
	}

	// With no language profile at all a video is tracked and wants nothing.
	d, _, err := e.lib.Upsert(ctx, req)
	if err != nil || d.Profile != nil || len(d.Wanted) != 0 {
		t.Fatalf("no profiles: %+v, %v; want it tracked with nothing wanted", d, err)
	}
}

func TestProfiles_DriveTheWantedList(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	def := e.profile(t, "Default", lang("en"))
	other := e.profile(t, "Other", lang("de"), lang("es"))
	_, req := e.episode(t, "Show.S01E02.mkv")
	d, _, err := e.lib.Upsert(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := wantedLangs(d); !equal(got, []string{"en"}) {
		t.Fatalf("wanted = %v; want the default profile's en", got)
	}

	// Assigning a profile; a later request without one keeps it.
	req.ProfileID = other.ID
	if _, _, err = e.lib.Upsert(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.ProfileID = ""
	if d, _, err = e.lib.Upsert(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := wantedLangs(d); d.Profile.ID != other.ID || !equal(got, []string{"de", "es"}) {
		t.Fatalf("profile = %s wanted = %v; want Other with de and es", d.Profile.Name, got)
	}

	// Editing the profile takes effect on RecomputeAll.
	if _, err := e.profiles.Update(ctx, other.ID, profile.Input{Name: "Other", Items: []profile.Item{lang("es"), lang("it")}, MinScoreEpisode: 90, MinScoreMovie: 70}); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	d, _ = e.lib.Get(ctx, d.ID)
	if got := wantedLangs(d); !equal(got, []string{"es", "it"}) {
		t.Fatalf("wanted after the profile changed = %v; want es and it", got)
	}

	// Deleting it sends the video back to the default.
	if err := e.profiles.Delete(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.RecomputeAll(ctx); err != nil {
		t.Fatal(err)
	}
	d, _ = e.lib.Get(ctx, d.ID)
	if got := wantedLangs(d); d.Profile.ID != def.ID || !equal(got, []string{"en"}) {
		t.Fatalf("after deleting its profile: profile = %s wanted = %v; want Default with en", d.Profile.Name, got)
	}
}

func TestRecordDownload(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.profile(t, "Default", lang("en"))
	video, req := e.episode(t, "Show.S01E02.mkv")
	d, _, _ := e.lib.Upsert(ctx, req)
	sub := testutil.WriteFile(t, filepath.Join(filepath.Dir(video), "Show.S01E02.en.srt"), testutil.SRT)

	if err := e.lib.RecordDownload(ctx, d.ID, library.Download{Path: sub, Language: "en", Provider: "fake", ProviderSubtitleID: "a1", Score: 95}); err != nil {
		t.Fatal(err)
	}
	d, _ = e.lib.Get(ctx, d.ID)
	if len(d.Wanted) != 0 || len(d.Subtitles) != 1 || d.Subtitles[0].Origin != library.OriginDownloaded || d.Subtitles[0].Score != 95 {
		t.Fatalf("after a download: %+v", d)
	}
	// A sync must not turn Morse's own file into an "existing" one.
	if err := e.lib.Sync(ctx, d.ID, false); err != nil {
		t.Fatal(err)
	}
	d, _ = e.lib.Get(ctx, d.ID)
	if len(d.Subtitles) != 1 || d.Subtitles[0].Origin != library.OriginDownloaded {
		t.Fatalf("after a sync: %+v; want the downloaded record kept", d.Subtitles)
	}
	hist, total, err := e.lib.History(ctx, d.ID, 10, 0)
	if err != nil || total != 1 || hist[0].Action != library.ActionDownloaded || hist[0].Title != "Show S01E02" {
		t.Fatalf("history = %+v total=%d err=%v", hist, total, err)
	}

	// A manual download for a video Morse does not track records nothing.
	if err := e.lib.RecordManualDownload(ctx, filepath.Join(e.root, "untracked.mkv"), library.Download{Path: "/x.en.srt", Language: "en"}); err != nil {
		t.Fatalf("manual download for an untracked video: %v", err)
	}
}

func TestMoved_RenamesSubtitlesAndNeverReplaces(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.profile(t, "Default", lang("en"), lang("fr"))
	oldVideo, req := e.episode(t, "Show.S01E02.mkv")
	oldDir := filepath.Dir(oldVideo)
	testutil.WriteFile(t, filepath.Join(oldDir, "Show.S01E02.en.srt"), "old english")
	testutil.WriteFile(t, filepath.Join(oldDir, "Show.S01E02.fr.forced.srt"), "old french")
	d, _, err := e.lib.Upsert(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Pilot renames the video into a new folder; a French subtitle is
	// already waiting there under the new name.
	newDir := filepath.Join(e.root, "tv", "Show (2020)", "Season 01")
	newVideo := filepath.Join(newDir, "Show - S01E02 - Pilot.mkv")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldVideo, newVideo); err != nil {
		t.Fatal(err)
	}
	clash := testutil.WriteFile(t, filepath.Join(newDir, "Show - S01E02 - Pilot.fr.forced.srt"), "already here")

	moved, err := e.lib.Moved(ctx, oldVideo, newVideo)
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != d.ID || moved.FilePath != newVideo {
		t.Fatalf("moved = %s at %s; want the same item at the new path", moved.ID, moved.FilePath)
	}
	if got, _ := os.ReadFile(filepath.Join(newDir, "Show - S01E02 - Pilot.en.srt")); string(got) != "old english" {
		t.Errorf("the English subtitle did not follow the video: %q", got)
	}
	if testutil.Exists(filepath.Join(oldDir, "Show.S01E02.en.srt")) {
		t.Error("the English subtitle was copied, not moved")
	}
	if got, _ := os.ReadFile(clash); string(got) != "already here" {
		t.Errorf("REGRESSION: a subtitle at the new name was replaced: %q", got)
	}
	if !testutil.Exists(filepath.Join(oldDir, "Show.S01E02.fr.forced.srt")) {
		t.Error("the subtitle that could not be moved was lost")
	}
	if len(moved.Subtitles) != 2 {
		t.Errorf("subtitles after the move = %+v; want the two files now beside the video", moved.Subtitles)
	}

	// Repeating the call is harmless.
	if again, err := e.lib.Moved(ctx, oldVideo, newVideo); err != nil || again.ID != d.ID {
		t.Errorf("repeated move: %+v, %v", again, err)
	}
	// An untracked video is a clear "not found".
	other := testutil.WriteFile(t, filepath.Join(e.root, "other.mkv"), "v")
	if _, err := e.lib.Moved(ctx, filepath.Join(e.root, "gone.mkv"), other); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("moving an untracked video: %v; want ErrNotFound", err)
	}
	// Neither end of a move may be outside the media folders.
	outside := testutil.WriteFile(t, filepath.Join(filepath.Dir(e.root), "outside.mkv"), "v")
	if _, err := e.lib.Moved(ctx, newVideo, outside); !errors.Is(err, subfile.ErrOutsideRoots) {
		t.Errorf("move to outside: %v; want ErrOutsideRoots", err)
	}
	if _, err := e.lib.Moved(ctx, outside, newVideo); !errors.Is(err, subfile.ErrOutsideRoots) {
		t.Errorf("move from outside: %v; want ErrOutsideRoots", err)
	}
}

func TestDelete_OnlyRemovesFilesMorseWrote(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.profile(t, "Default", lang("en"))
	video, req := e.episode(t, "Show.S01E02.mkv")
	dir := filepath.Dir(video)
	theirs := testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.fr.srt"), "theirs")
	d, _, _ := e.lib.Upsert(ctx, req)
	ours := testutil.WriteFile(t, filepath.Join(dir, "Show.S01E02.en.srt"), testutil.SRT)
	if err := e.lib.RecordDownload(ctx, d.ID, library.Download{Path: ours, Language: "en", Provider: "fake", ProviderSubtitleID: "a1"}); err != nil {
		t.Fatal(err)
	}

	if err := e.lib.Delete(ctx, d.ID, true); err != nil {
		t.Fatal(err)
	}
	if testutil.Exists(ours) {
		t.Error("the subtitle Morse downloaded was not removed")
	}
	if !testutil.Exists(theirs) {
		t.Error("REGRESSION: a subtitle Morse did not write was removed")
	}
	if !testutil.Exists(video) {
		t.Error("the video itself was removed")
	}
	if _, err := e.lib.Get(ctx, d.ID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("Get after Delete: %v; want ErrNotFound", err)
	}
	// History outlives the video.
	if _, total, _ := e.lib.History(ctx, "", 10, 0); total != 2 {
		t.Errorf("history entries = %d; want the download and the deletion", total)
	}
	if err := e.lib.Delete(ctx, d.ID, false); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("second Delete: %v; want ErrNotFound", err)
	}
}

func TestBlock_RemovesTheDownloadAndWantsItAgain(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.profile(t, "Default", lang("en"))
	video, req := e.episode(t, "Show.S01E02.mkv")
	d, _, _ := e.lib.Upsert(ctx, req)
	ours := testutil.WriteFile(t, filepath.Join(filepath.Dir(video), "Show.S01E02.en.srt"), testutil.SRT)
	if err := e.lib.RecordDownload(ctx, d.ID, library.Download{Path: ours, Language: "en", Provider: "fake", ProviderSubtitleID: "a1"}); err != nil {
		t.Fatal(err)
	}

	after, err := e.lib.Block(ctx, d.ID, "fake", "a1", "out of sync")
	if err != nil {
		t.Fatal(err)
	}
	if testutil.Exists(ours) || len(after.Subtitles) != 0 {
		t.Error("the blocklisted subtitle is still there")
	}
	if got := wantedLangs(after); !equal(got, []string{"en"}) {
		t.Errorf("wanted = %v; want en back on the list", got)
	}
	blocked, _ := e.lib.Blocked(ctx, d.ID)
	if !blocked[library.BlockKey("fake", "a1")] {
		t.Error("the subtitle is not on the blocklist")
	}
	list, total, _ := e.lib.Blocklist(ctx, 10, 0)
	if total != 1 || list[0].Reason != "out of sync" || list[0].Title != "Show S01E02" {
		t.Fatalf("blocklist = %+v", list)
	}
	// Blocking twice is not an error and adds nothing.
	if _, err := e.lib.Block(ctx, d.ID, "fake", "a1", "again"); err != nil {
		t.Fatal(err)
	}
	if _, total, _ := e.lib.Blocklist(ctx, 10, 0); total != 1 {
		t.Errorf("blocklist entries = %d; want 1", total)
	}
	if _, err := e.lib.Block(ctx, d.ID, "fake", "../etc", ""); !errors.Is(err, library.ErrInvalid) {
		t.Errorf("unsafe subtitle id: %v; want ErrInvalid", err)
	}
	if err := e.lib.Unblock(ctx, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.Unblock(ctx, list[0].ID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("second Unblock: %v; want ErrNotFound", err)
	}
}
