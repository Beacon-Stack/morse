package api

// End-to-end tests for tracking: real router, auth, database, queue worker
// and file writing, with a fake provider in place of the network.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mediaResp struct {
	ID        string `json:"id"`
	FilePath  string `json:"file_path"`
	ProfileID string `json:"profile_id"`
	Profile   *struct {
		Name string `json:"name"`
	} `json:"profile"`
	Languages []struct {
		Language string `json:"language"`
		State    string `json:"state"`
	} `json:"languages"`
	Subtitles []struct {
		Language string `json:"language"`
		Origin   string `json:"origin"`
		Path     string `json:"path"`
		Provider string `json:"provider"`
		SubID    string `json:"provider_subtitle_id"`
		Score    int    `json:"score"`
	} `json:"subtitles"`
	Wanted []struct {
		ID        string `json:"id"`
		Language  string `json:"language"`
		State     string `json:"state"`
		Attempts  int    `json:"attempts"`
		LastError string `json:"last_error"`
	} `json:"wanted"`
}

func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return v
}

func (e *testEnv) createProfile(t *testing.T, name string, langs ...string) string {
	t.Helper()
	items := []map[string]any{}
	for _, l := range langs {
		items = append(items, map[string]any{"language": l})
	}
	r, body := e.do(t, "POST", "/api/v1/language-profiles", apiHdr, mustJSON(t, map[string]any{"name": name, "items": items}))
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create profile: status = %d: %s", r.StatusCode, body)
	}
	return decode[struct {
		ID string `json:"id"`
	}](t, body).ID
}

func (e *testEnv) request(t *testing.T, video string, over map[string]any) (int, mediaResp, string) {
	t.Helper()
	req := map[string]any{
		"media_type": "episode", "file_path": video, "title": "Show", "season": 1, "episode": 2,
		"source": map[string]any{"service": "pilot", "id": "ep-42"},
	}
	for k, v := range over {
		req[k] = v
	}
	r, body := e.do(t, "POST", "/api/v1/requests", apiHdr, mustJSON(t, req))
	var m mediaResp
	if r.StatusCode < 300 {
		m = decode[mediaResp](t, body)
	}
	return r.StatusCode, m, body
}

func TestLanguageProfiles_CRUD(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	r, body := e.do(t, "GET", "/api/v1/language-profiles", apiHdr, "")
	if r.StatusCode != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty list: %d %s; want []", r.StatusCode, body)
	}

	r, body = e.do(t, "POST", "/api/v1/language-profiles", apiHdr,
		`{"name":"English","items":[{"language":"English"},{"language":"pt_BR","hearing_impaired":true}]}`)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", r.StatusCode, body)
	}
	p := decode[struct {
		ID              string `json:"id"`
		IsDefault       bool   `json:"is_default"`
		MinScoreEpisode int    `json:"min_score_episode"`
		MinScoreMovie   int    `json:"min_score_movie"`
		Items           []struct {
			Language        string `json:"language"`
			HearingImpaired bool   `json:"hearing_impaired"`
		} `json:"items"`
	}](t, body)
	if !p.IsDefault || p.MinScoreEpisode != 90 || p.MinScoreMovie != 70 {
		t.Errorf("created = %+v; want the default with thresholds 90 and 70", p)
	}
	if len(p.Items) != 2 || p.Items[0].Language != "en" || p.Items[1].Language != "pt-br" || !p.Items[1].HearingImpaired {
		t.Errorf("items = %+v; want languages normalised", p.Items)
	}

	for name, c := range map[string]struct {
		method, path, body string
		want               int
	}{
		"unknown language": {"POST", "/api/v1/language-profiles", `{"name":"X","items":[{"language":"klingonese"}]}`, 422},
		"no items":         {"POST", "/api/v1/language-profiles", `{"name":"X","items":[]}`, 422},
		"name taken":       {"POST", "/api/v1/language-profiles", `{"name":"English","items":[{"language":"fr"}]}`, 409},
		"demote default":   {"PUT", "/api/v1/language-profiles/" + p.ID, `{"name":"English","items":[{"language":"en"}]}`, 409},
		"unknown id":       {"GET", "/api/v1/language-profiles/nope", "", 404},
	} {
		if r, body := e.do(t, c.method, c.path, apiHdr, c.body); r.StatusCode != c.want {
			t.Errorf("%s: status = %d; want %d: %s", name, r.StatusCode, c.want, body)
		}
	}

	r, body = e.do(t, "PUT", "/api/v1/language-profiles/"+p.ID, apiHdr,
		`{"name":"English only","is_default":true,"items":[{"language":"en"}],"min_score_episode":95}`)
	if r.StatusCode != http.StatusOK || !strings.Contains(body, `"min_score_episode":95`) || !strings.Contains(body, `"English only"`) {
		t.Fatalf("update: %d %s", r.StatusCode, body)
	}
	if r, body := e.do(t, "DELETE", "/api/v1/language-profiles/"+p.ID, apiHdr, ""); r.StatusCode != http.StatusNoContent {
		t.Fatalf("delete the last profile: %d %s", r.StatusCode, body)
	}
}

// The whole flow another app relies on: ask for subtitles, the queue
// fetches them, the file is beside the video and the status says so.
func TestRequests_EndToEnd(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, routerTestKey)
	e.createProfile(t, "Default", "en", "fr")
	video := e.video(t, "Show.S01E02.1080p.WEB.h264-NTB.mkv")
	// French is already there, so only English should be fetched.
	e.video(t, "Show.S01E02.1080p.WEB.h264-NTB.fr.srt")

	code, m, body := e.request(t, video, nil)
	if code != http.StatusAccepted {
		t.Fatalf("status = %d; want 202: %s", code, body)
	}
	if m.Profile == nil || m.Profile.Name != "Default" || m.ProfileID != "" {
		t.Errorf("profile = %+v assigned = %q; want it following Default", m.Profile, m.ProfileID)
	}
	if len(m.Languages) != 2 || m.Languages[0].State != "wanted" || m.Languages[1].State != "present" {
		t.Fatalf("languages = %+v; want en wanted and fr present", m.Languages)
	}
	// Nothing has been fetched yet: the request only queues.
	if e.stub.downloadCount() != 0 {
		t.Fatal("the request downloaded synchronously")
	}

	// The same request again is the same item.
	if code, again, _ := e.request(t, video, nil); code != http.StatusAccepted || again.ID != m.ID {
		t.Fatalf("repeat: %d id %s; want 202 and id %s", code, again.ID, m.ID)
	}

	e.queue.Pass(ctx)

	want := strings.TrimSuffix(video, ".mkv") + ".en.srt"
	if got, err := os.ReadFile(want); err != nil || string(got) != stubSRT {
		t.Fatalf("subtitle = %q, %v; want it saved beside the video", got, err)
	}
	r, body := e.do(t, "GET", "/api/v1/media/"+m.ID, apiHdr, "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("get media: %d %s", r.StatusCode, body)
	}
	got := decode[mediaResp](t, body)
	if len(got.Wanted) != 0 || got.Languages[0].State != "present" {
		t.Errorf("after the queue ran: wanted=%+v languages=%+v", got.Wanted, got.Languages)
	}
	var downloaded bool
	for _, s := range got.Subtitles {
		if s.Origin == "downloaded" {
			// The file name supplied the release, so the exact match won.
			downloaded = s.Path == want && s.Provider == "stub" && s.SubID == "exact" && s.Score == 99
		}
	}
	if !downloaded {
		t.Errorf("subtitles = %+v; want the exact match recorded as downloaded at 99%%", got.Subtitles)
	}

	// Status lookups for badges, by the caller's own IDs.
	r, body = e.do(t, "GET", "/api/v1/media?source=pilot&ids=ep-42,ep-43", apiHdr, "")
	if list := decode[[]mediaResp](t, body); r.StatusCode != http.StatusOK || len(list) != 1 || list[0].ID != m.ID {
		t.Errorf("list by source ids: %d %s", r.StatusCode, body)
	}
	r, body = e.do(t, "GET", "/api/v1/media?source=prism", apiHdr, "")
	if r.StatusCode != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Errorf("list for another source: %d %s; want []", r.StatusCode, body)
	}

	r, body = e.do(t, "GET", "/api/v1/history?media_id="+m.ID, apiHdr, "")
	hist := decode[struct {
		Total int `json:"total"`
		Items []struct {
			Action string `json:"action"`
			Title  string `json:"title"`
		} `json:"items"`
	}](t, body)
	if r.StatusCode != http.StatusOK || hist.Total != 1 || hist.Items[0].Action != "downloaded" || hist.Items[0].Title != "Show S01E02" {
		t.Errorf("history: %d %s", r.StatusCode, body)
	}

	// "This one is out of sync": the file goes, the language is wanted
	// again, and the next pass takes the other candidate.
	r, body = e.do(t, "POST", "/api/v1/blocklist", apiHdr,
		mustJSON(t, map[string]any{"media_id": m.ID, "provider": "stub", "subtitle_id": "exact", "reason": "out of sync"}))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("blocklist: %d %s", r.StatusCode, body)
	}
	if _, err := os.Stat(want); err == nil {
		t.Fatal("the blocklisted subtitle file is still there")
	}
	e.queue.Pass(ctx)
	r, body = e.do(t, "GET", "/api/v1/media/"+m.ID, apiHdr, "")
	got = decode[mediaResp](t, body)
	for _, s := range got.Subtitles {
		if s.Origin == "downloaded" && s.SubID != "plain" {
			t.Errorf("after blocklisting: downloaded %q; want the other candidate", s.SubID)
		}
	}
	if _, err := os.Stat(want); err != nil {
		t.Error("no replacement subtitle was downloaded")
	}
	r, body = e.do(t, "GET", "/api/v1/blocklist", apiHdr, "")
	bl := decode[struct {
		Total int `json:"total"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, body)
	if bl.Total != 1 {
		t.Fatalf("blocklist: %s", body)
	}
	if r, _ := e.do(t, "DELETE", "/api/v1/blocklist/"+bl.Items[0].ID, apiHdr, ""); r.StatusCode != http.StatusNoContent {
		t.Errorf("unblock: status = %d", r.StatusCode)
	}

	// Stop tracking; the French file Morse did not write stays.
	if r, body := e.do(t, "DELETE", "/api/v1/media/"+m.ID+"?delete_files=true", apiHdr, ""); r.StatusCode != http.StatusNoContent {
		t.Fatalf("delete media: %d %s", r.StatusCode, body)
	}
	if _, err := os.Stat(want); err == nil {
		t.Error("the downloaded subtitle was not removed with delete_files")
	}
	if _, err := os.Stat(strings.TrimSuffix(video, ".mkv") + ".fr.srt"); err != nil {
		t.Error("REGRESSION: a subtitle Morse did not write was removed")
	}
	if r, _ := e.do(t, "GET", "/api/v1/media/"+m.ID, apiHdr, ""); r.StatusCode != http.StatusNotFound {
		t.Errorf("get after delete: status = %d; want 404", r.StatusCode)
	}
}

// Headline: the tracking endpoints take file paths too, and must refuse
// anything outside the media folders before recording or touching it.
func TestRequests_RefusePathsOutsideMediaFolders(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	e.createProfile(t, "Default", "en")
	base := filepath.Dir(e.root)
	outsideVideo := filepath.Join(base, "outside.mkv")
	if err := os.WriteFile(outsideVideo, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.root, "link.mkv")
	if err := os.Symlink(outsideVideo, link); err != nil {
		t.Fatal(err)
	}
	inside := e.video(t, "Show.S01E02.mkv")

	paths := map[string]string{
		"outside":      outsideVideo,
		"dot-dot":      filepath.Join(e.root, "..", "outside.mkv"),
		"symlink":      link,
		"relative":     "media/x.mkv",
		"system file":  "/etc/passwd",
		"config":       e.configPath,
		"missing+away": filepath.Join(base, "nope.mkv"),
	}
	for name, p := range paths {
		code, _, body := e.request(t, p, nil)
		if code != http.StatusForbidden && code != http.StatusUnprocessableEntity {
			t.Errorf("request %s: status = %d; want 403 or 422: %s", name, code, body)
		}
		if strings.Contains(body, base) {
			t.Errorf("request %s: the error echoes a filesystem path: %s", name, body)
		}
		r, body := e.do(t, "POST", "/api/v1/media/moved", apiHdr, mustJSON(t, map[string]any{"old_path": inside, "new_path": p}))
		if r.StatusCode != http.StatusForbidden && r.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("moved to %s: status = %d; want 403 or 422: %s", name, r.StatusCode, body)
		}
		// The old path is only looked up in Morse's records, never opened,
		// so one that merely looks like it is in the library is a plain
		// "not tracked". What matters is that it is not a success.
		r, body = e.do(t, "POST", "/api/v1/media/moved", apiHdr, mustJSON(t, map[string]any{"old_path": p, "new_path": inside}))
		if r.StatusCode != http.StatusForbidden && r.StatusCode != http.StatusUnprocessableEntity && r.StatusCode != http.StatusNotFound {
			t.Errorf("moved from %s: status = %d; want 403, 404 or 422: %s", name, r.StatusCode, body)
		}
		if strings.Contains(body, base) {
			t.Errorf("moved from %s: the error echoes a filesystem path: %s", name, body)
		}
	}
	r, body := e.do(t, "GET", "/api/v1/media", apiHdr, "")
	if strings.TrimSpace(body) != "[]" {
		t.Errorf("refused requests were recorded: %d %s", r.StatusCode, body)
	}
	e.queue.Pass(context.Background())
	if e.stub.downloadCount() != 0 || len(e.stub.queries) != 0 {
		t.Error("a refused request reached the provider")
	}
	entries, _ := os.ReadDir(base)
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".srt") {
			t.Errorf("a subtitle was written outside the media folder: %s", en.Name())
		}
	}
}

func TestRequests_ValidationAndQueueEndpoints(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, routerTestKey)
	video := e.video(t, "Show.S01E02.mkv")

	// No profile yet: tracked, nothing wanted, and the response says why.
	code, m, body := e.request(t, video, nil)
	if code != http.StatusAccepted || m.Profile != nil || len(m.Languages) != 0 || len(m.Wanted) != 0 {
		t.Fatalf("without a profile: %d %s", code, body)
	}
	for name, over := range map[string]map[string]any{
		"unknown profile":   {"profile_id": "nope"},
		"episode without n": {"episode": 0},
		"unknown type":      {"media_type": "song"},
		"empty title":       {"title": ""},
		"not a video":       {"file_path": filepath.Join(e.root, "tv", "Show", "notes.txt")},
	} {
		if code, _, body := e.request(t, video, over); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d; want 422: %s", name, code, body)
		}
	}
	if code, _, _ := e.request(t, filepath.Join(e.root, "tv", "missing.mkv"), nil); code != http.StatusNotFound {
		t.Errorf("missing video inside the root: status = %d; want 404", code)
	}

	// Creating a profile puts the video on the queue. Italian has no
	// provider result worth taking: the stub only "finds" the episode asked
	// for, so make it fail instead.
	e.createProfile(t, "Default", "it")
	e.queue.ProfilesChanged()
	e.stub.err = context.DeadlineExceeded
	e.queue.Pass(ctx)

	r, body := e.do(t, "GET", "/api/v1/wanted", apiHdr, "")
	q := decode[struct {
		Total int `json:"total"`
		Items []struct {
			ID        string `json:"id"`
			MediaID   string `json:"media_id"`
			Title     string `json:"title"`
			FileName  string `json:"file_name"`
			Language  string `json:"language"`
			State     string `json:"state"`
			LastError string `json:"last_error"`
		} `json:"items"`
	}](t, body)
	if r.StatusCode != http.StatusOK || q.Total != 1 || q.Items[0].MediaID != m.ID || q.Items[0].Language != "it" ||
		q.Items[0].Title != "Show S01E02" || q.Items[0].FileName != "Show.S01E02.mkv" || q.Items[0].LastError == "" {
		t.Fatalf("wanted: %d %s", r.StatusCode, body)
	}
	if strings.Contains(body, e.root) {
		t.Errorf("the queue listing exposes full paths: %s", body)
	}

	// Search now: accepted, and the next pass fetches it.
	e.stub.err = nil
	r, body = e.do(t, "POST", "/api/v1/wanted/"+q.Items[0].ID+"/search", apiHdr, "")
	if r.StatusCode != http.StatusAccepted || !strings.Contains(body, `"state":"wanted"`) {
		t.Fatalf("search now: %d %s", r.StatusCode, body)
	}
	e.queue.Pass(ctx)
	if _, err := os.Stat(strings.TrimSuffix(video, ".mkv") + ".it.srt"); err != nil {
		t.Errorf("search now did not fetch the subtitle: %v", err)
	}
	if r, _ := e.do(t, "POST", "/api/v1/wanted/nope/search", apiHdr, ""); r.StatusCode != http.StatusNotFound {
		t.Errorf("search now for an unknown item: status = %d; want 404", r.StatusCode)
	}
}

// A subtitle saved by hand for a tracked video shows up in its records.
func TestDownload_ManualIsRecordedForTrackedVideo(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	e.createProfile(t, "Default", "en")
	video := e.video(t, "Show.S01E02.mkv")
	_, m, _ := e.request(t, video, nil)

	r, body := e.do(t, "POST", "/api/v1/download", apiHdr,
		mustJSON(t, map[string]any{"file_path": video, "provider": "stub", "subtitle_id": "plain", "language": "en"}))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("download: %d %s", r.StatusCode, body)
	}
	_, body = e.do(t, "GET", "/api/v1/media/"+m.ID, apiHdr, "")
	got := decode[mediaResp](t, body)
	if len(got.Wanted) != 0 || len(got.Subtitles) != 1 || got.Subtitles[0].Origin != "downloaded" || got.Subtitles[0].SubID != "plain" {
		t.Errorf("after a manual download: %s", body)
	}
}

func TestMoved_ThroughTheAPI(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	e.createProfile(t, "Default", "en")
	oldVideo := e.video(t, "Show.S01E02.mkv")
	e.video(t, "Show.S01E02.en.srt")
	_, m, _ := e.request(t, oldVideo, nil)

	newVideo := filepath.Join(filepath.Dir(oldVideo), "Show - S01E02.mkv")
	if err := os.Rename(oldVideo, newVideo); err != nil {
		t.Fatal(err)
	}
	r, body := e.do(t, "POST", "/api/v1/media/moved", apiHdr, mustJSON(t, map[string]any{"old_path": oldVideo, "new_path": newVideo}))
	if r.StatusCode != http.StatusOK {
		t.Fatalf("moved: %d %s", r.StatusCode, body)
	}
	got := decode[mediaResp](t, body)
	wantSub := filepath.Join(filepath.Dir(oldVideo), "Show - S01E02.en.srt")
	if got.ID != m.ID || got.FilePath != newVideo || len(got.Subtitles) != 1 || got.Subtitles[0].Path != wantSub {
		t.Errorf("moved = %s", body)
	}
	if _, err := os.Stat(wantSub); err != nil {
		t.Errorf("the subtitle was not renamed with the video: %v", err)
	}
	r, _ = e.do(t, "POST", "/api/v1/media/moved", apiHdr,
		mustJSON(t, map[string]any{"old_path": filepath.Join(e.root, "tv", "gone.mkv"), "new_path": newVideo}))
	if r.StatusCode != http.StatusOK {
		// The video at new_path is tracked, so this reads as a repeat.
		t.Errorf("repeat-style move: status = %d; want 200", r.StatusCode)
	}
	other := e.video(t, "Other.S01E01.mkv")
	r, _ = e.do(t, "POST", "/api/v1/media/moved", apiHdr,
		mustJSON(t, map[string]any{"old_path": filepath.Join(e.root, "tv", "gone.mkv"), "new_path": other}))
	if r.StatusCode != http.StatusNotFound {
		t.Errorf("moving an untracked video: status = %d; want 404", r.StatusCode)
	}
}
