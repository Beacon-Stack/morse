package api

// Auth regression suite, ported from Pilot (internal/api/router_auth_test.go).
//
// Pilot once treated "Sec-Fetch-Site: same-origin" as proof of a browser
// and skipped the API key check, so any client could read the API key with
// one curl. These tests drive the real router and must keep passing: if
// TestAuth_SecFetchSiteIsNotACredential fails, that bypass is back. Fix
// the router or internal/api/middleware/auth.go, not the test.
//
// When you add a protected surface (endpoint, hook, stream), add it to
// protectedEndpoints.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/morse/internal/api/middleware"
	v1 "github.com/beacon-stack/morse/internal/api/v1"
	"github.com/beacon-stack/morse/internal/api/ws"
	"github.com/beacon-stack/morse/internal/config"
	"github.com/beacon-stack/morse/internal/core/accounts"
	"github.com/beacon-stack/morse/internal/core/library"
	"github.com/beacon-stack/morse/internal/core/mediaprobe"
	"github.com/beacon-stack/morse/internal/core/profile"
	"github.com/beacon-stack/morse/internal/core/search"
	"github.com/beacon-stack/morse/internal/core/wanted"
	"github.com/beacon-stack/morse/internal/testutil"
	"github.com/beacon-stack/morse/plugins/providers/opensubtitles"
)

const (
	routerTestKey  = "f00dfacef00dfacef00dfacef00dfacef00dfacef00dfacef00dfacef00dface"
	routerTestUser = "admin"
	routerTestPass = "correct horse battery"

	apiKeyPath = "/api/v1/system/apikey"
	// authPath accepts PUT and writes config.yaml, so "the config file
	// does not exist" proves an unsafe request never reached a handler.
	authPath     = "/api/v1/system/auth"
	harmlessAuth = `{"required":"disabled_for_local","username":""}`
)

type testEnv struct {
	srv        *httptest.Server
	configPath string
	// root is the media folder the subtitle endpoints may use.
	root string
	// stub is the fake subtitle provider behind those endpoints.
	stub *stubProvider
	// queue is the wanted-queue worker; it only runs when a test calls Pass.
	queue *wanted.Worker
	// openSubs is the fake OpenSubtitles service behind the account
	// endpoints; it accepts only the password "right".
	openSubs *fakeOpenSubtitles
}

// strictSettings requires a login from every address. httptest clients
// connect from 127.0.0.1, so the default (disabled_for_local) would let
// them straight in; the strict tests use this instead.
func strictSettings(t *testing.T) middleware.AuthSettings {
	t.Helper()
	fastPasswordHashing(t)
	hash, err := middleware.HashPassword(routerTestPass)
	if err != nil {
		t.Fatal(err)
	}
	return middleware.AuthSettings{Required: middleware.AuthEnabled, Username: routerTestUser, PasswordHash: hash}
}

func fastPasswordHashing(t *testing.T) {
	t.Helper()
	old := middleware.PasswordIterations
	middleware.PasswordIterations = 1000
	t.Cleanup(func() { middleware.PasswordIterations = old })
}

func newTestEnv(t *testing.T, apiKey string) *testEnv {
	t.Helper()
	return newTestEnvWith(t, apiKey, strictSettings(t))
}

func newTestEnvWith(t *testing.T, apiKey string, settings middleware.AuthSettings) *testEnv {
	t.Helper()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	configPath := filepath.Join(dir, "config.yaml")
	// EvalSymlinks: the temp dir can itself be a symlink on some systems.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, "media")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := newStubProvider()
	openSubs := newFakeOpenSubtitles(t)
	searchSvc := search.New(logger, stub, opensubtitles.New(openSubs.srv.Client(), openSubs.srv.URL, "test-app-key"))
	sqlDB := testutil.DB(t)
	profiles := profile.New(sqlDB)
	lib := library.New(sqlDB, profiles, mediaprobe.New(""), []string{root}, nil, logger)
	// The queue worker is not started: tests call queue.Pass themselves,
	// so nothing happens in the background.
	queue := wanted.New(lib, searchSvc, nil, logger)
	h := NewRouter(RouterConfig{
		Auth:         config.Secret(apiKey),
		AuthSettings: settings,
		ConfigFile:   configPath,
		Logger:       logger,
		StartTime:    time.Now(),
		DBPath:       filepath.Join(dir, "morse.db"),
		MediaRoots:   []string{root},
		WSHub:        ws.NewHub(logger),
		Subtitles: &v1.SubtitleDeps{
			Search:     searchSvc,
			Prober:     mediaprobe.New(""),
			MediaRoots: []string{root},
			Library:    lib,
			Accounts:   accounts.New(sqlDB, searchSvc.Providers()),
		},
		Tracking: &v1.TrackingDeps{Profiles: profiles, Library: lib},
		Metrics:  metrics.New(metrics.Options{App: "morse"}),
		Static: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<!doctype html><title>spa</title>"))
		}),
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &testEnv{srv: srv, configPath: configPath, root: root, stub: stub, queue: queue, openSubs: openSubs}
}

func (e *testEnv) configWritten() bool {
	_, err := os.Stat(e.configPath)
	return err == nil
}

// result is the bits of a response the tests inspect. The body is already
// read and closed by do().
type result struct {
	StatusCode int
	cookies    []*http.Cookie
}

func (r result) Cookies() []*http.Cookie { return r.cookies }

func (e *testEnv) do(t *testing.T, method, path string, hdr map[string]string, body string) (result, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return result{StatusCode: resp.StatusCode, cookies: resp.Cookies()}, string(b)
}

// wsDial attempts a WebSocket handshake and returns the HTTP status of
// the handshake response (101 on success) plus the conn, if any.
func wsDial(ctx context.Context, url string, hdr http.Header) (int, *websocket.Conn) {
	conn, resp, _ := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hdr})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	return status, conn
}

// Every protected surface. Add new ones here.
var protectedEndpoints = []struct{ method, path string }{
	{"GET", "/metrics"},
	{"GET", apiKeyPath},
	{"GET", "/api/v1/system/status"},
	{"GET", authPath},
	{"PUT", authPath},
	{"GET", "/api/v1/ws"},
	{"GET", "/api/v1/providers"},
	{"PUT", "/api/v1/providers/opensubtitles/account"},
	{"POST", "/api/v1/providers/opensubtitles/account/test"},
	{"DELETE", "/api/v1/providers/opensubtitles/account"},
	{"POST", "/api/v1/search"},
	{"POST", "/api/v1/download"},
	{"GET", "/api/v1/media/subtitles?path=/etc/passwd"},
	{"GET", "/api/v1/language-profiles"},
	{"POST", "/api/v1/language-profiles"},
	{"GET", "/api/v1/language-profiles/x"},
	{"PUT", "/api/v1/language-profiles/x"},
	{"DELETE", "/api/v1/language-profiles/x"},
	{"POST", "/api/v1/requests"},
	{"GET", "/api/v1/media"},
	{"GET", "/api/v1/media/x"},
	{"DELETE", "/api/v1/media/x"},
	{"POST", "/api/v1/media/moved"},
	{"GET", "/api/v1/wanted"},
	{"POST", "/api/v1/wanted/x/search"},
	{"GET", "/api/v1/history"},
	{"GET", "/api/v1/blocklist"},
	{"POST", "/api/v1/blocklist"},
	{"DELETE", "/api/v1/blocklist/x"},
	{"GET", "/api/openapi.json"},
	{"GET", "/api/docs"},
	// Unknown /api paths must not reveal which routes exist.
	{"GET", "/api/v1/does-not-exist"},
	{"POST", "/api/v1/does-not-exist"},
}

func TestAuth_SecFetchSiteIsNotACredential(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	for _, ep := range protectedEndpoints {
		t.Run(ep.method+" "+ep.path, func(t *testing.T) {
			resp, body := e.do(t, ep.method, ep.path,
				map[string]string{"Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}, harmlessAuth)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (Sec-Fetch-Site must not authenticate). body: %s", resp.StatusCode, body)
			}
			if strings.Contains(body, routerTestKey) {
				t.Fatal("response leaked the API key")
			}
		})
	}
	if e.configWritten() {
		t.Fatal("an unauthenticated PUT reached the auth settings handler")
	}
}

func TestAuth_NoCredentialsRejected(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	for _, ep := range protectedEndpoints {
		resp, _ := e.do(t, ep.method, ep.path, nil, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", ep.method, ep.path, resp.StatusCode)
		}
	}
}

func TestAuth_WrongAPIKeyRejected(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	resp, _ := e.do(t, "GET", apiKeyPath, map[string]string{"X-Api-Key": "wrong", "Sec-Fetch-Site": "same-origin"}, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
}

func TestAuth_APIKeyAccepted(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	hdr := map[string]string{"X-Api-Key": routerTestKey}
	resp, body := e.do(t, "GET", apiKeyPath, hdr, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, routerTestKey) {
		t.Fatalf("status = %d body = %s, want 200 with key", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", "/api/v1/system/status", hdr, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"app_name":"Morse"`) {
		t.Fatalf("status = %d body = %s", resp.StatusCode, body)
	}
	if strings.Contains(body, routerTestKey) {
		t.Fatal("system status must not include the API key")
	}
	// An unknown API path is a JSON 404, not the SPA's index.html.
	resp, body = e.do(t, "GET", "/api/v1/does-not-exist", hdr, "")
	if resp.StatusCode != http.StatusNotFound || strings.Contains(body, "<!doctype") {
		t.Fatalf("unknown API path: status = %d body = %s, want a JSON 404", resp.StatusCode, body)
	}
}

func TestAuth_PublicRoutes(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	if resp, _ := e.do(t, "GET", "/health", nil, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("/health status = %d, want 200", resp.StatusCode)
	}
	// The SPA shell itself is public; it holds no data.
	for _, p := range []string{"/", "/wanted", "/settings/providers"} {
		resp, body := e.do(t, "GET", p, nil, "")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "spa") {
			t.Errorf("%s: status = %d, want the SPA", p, resp.StatusCode)
		}
	}
}

// Path variants must never reach a protected handler without auth. They
// may hit the SPA fallback (200 with index.html), but must not leak data.
func TestAuth_PathVariantsDoNotBypass(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	for _, p := range []string{
		"//api/v1/system/apikey",
		"/api/v1/system/apikey/",
		"/api//v1/system/apikey",
		"/API/v1/system/apikey",
		"/%61pi/v1/system/apikey",
		"/api/v1/system/apikey?x=../../health",
		"/./api/v1/system/apikey",
	} {
		resp, body := e.do(t, "GET", p, map[string]string{"Sec-Fetch-Site": "same-origin"}, "")
		if strings.Contains(body, routerTestKey) {
			t.Errorf("%s: leaked the API key (status %d)", p, resp.StatusCode)
		}
	}
}

func login(t *testing.T, e *testEnv, password string) (result, *http.Cookie) {
	t.Helper()
	resp, _ := e.do(t, "POST", "/api/v1/auth/login",
		map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"},
		`{"username":"`+routerTestUser+`","password":"`+password+`"}`)
	for _, c := range resp.Cookies() {
		if c.Name == middleware.SessionCookieName {
			return resp, c
		}
	}
	return resp, nil
}

func TestAuth_LoginCookieAuthenticates(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	resp, c := login(t, e, routerTestPass)
	if resp.StatusCode != http.StatusNoContent || c == nil {
		t.Fatalf("login status = %d cookie = %v", resp.StatusCode, c)
	}
	if c.Name != "morse_session" {
		t.Fatalf("cookie name = %q; want morse_session (a shared name would clash with other Beacon apps on the same host)", c.Name)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatalf("cookie flags wrong: %+v", c)
	}

	cookieHdr := map[string]string{"Cookie": c.Name + "=" + c.Value, "Sec-Fetch-Site": "same-origin"}
	r, body := e.do(t, "GET", apiKeyPath, cookieHdr, "")
	if r.StatusCode != http.StatusOK || !strings.Contains(body, routerTestKey) {
		t.Fatalf("cookie GET status = %d, want 200", r.StatusCode)
	}
}

func TestAuth_LoginWrongPassword(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	resp, c := login(t, e, "nope")
	if resp.StatusCode != http.StatusUnauthorized || c != nil {
		t.Fatalf("status = %d cookie = %v, want 401 and no cookie", resp.StatusCode, c)
	}
}

func TestAuth_LoginCrossSiteRejected(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	resp, _ := e.do(t, "POST", "/api/v1/auth/login",
		map[string]string{"Sec-Fetch-Site": "cross-site"}, `{"username":"`+routerTestUser+`","password":"`+routerTestPass+`"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestAuth_CookieCrossSiteRejected(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	_, c := login(t, e, routerTestPass)
	for _, ep := range []struct{ method, path string }{{"GET", apiKeyPath}, {"PUT", authPath}} {
		resp, body := e.do(t, ep.method, ep.path,
			map[string]string{"Cookie": c.Name + "=" + c.Value, "Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"}, harmlessAuth)
		if resp.StatusCode != http.StatusForbidden || strings.Contains(body, routerTestKey) {
			t.Errorf("%s cross-site with cookie: status = %d, want 403", ep.method, resp.StatusCode)
		}
	}
	if e.configWritten() {
		t.Fatal("cross-site PUT reached the handler")
	}
}

func TestAuth_ForgedAndStaleCookiesRejected(t *testing.T) {
	old := newTestEnv(t, "old-key-old-key-old-key-old-key-old-key")
	_, oldCookie := login(t, old, routerTestPass)

	e := newTestEnv(t, routerTestKey)
	for name, v := range map[string]string{
		"rotated api key": oldCookie.Value,
		"garbage":         "v1.99999999999.AAAA.forged",
		"empty":           "",
	} {
		resp, _ := e.do(t, "GET", apiKeyPath,
			map[string]string{"Cookie": middleware.SessionCookieName + "=" + v, "Sec-Fetch-Site": "same-origin"}, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, resp.StatusCode)
		}
	}
}

func TestAuth_LogoutClearsCookie(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	resp, _ := e.do(t, "POST", "/api/v1/auth/logout", map[string]string{"Sec-Fetch-Site": "same-origin"}, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	cs := resp.Cookies()
	if len(cs) != 1 || cs[0].Name != middleware.SessionCookieName || cs[0].MaxAge >= 0 {
		t.Fatalf("logout did not expire the cookie: %+v", cs)
	}
}

func TestAuth_WebSocket(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	wsURL := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/v1/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Header bypass: rejected.
	if status, _ := wsDial(ctx, wsURL, http.Header{"Sec-Fetch-Site": {"same-origin"}}); status != http.StatusUnauthorized {
		t.Fatalf("ws with only Sec-Fetch-Site: status = %d, want 401", status)
	}

	// Session cookie: accepted.
	_, c := login(t, e, routerTestPass)
	cookie := c.Name + "=" + c.Value
	status, conn := wsDial(ctx, wsURL, http.Header{"Cookie": {cookie}, "Sec-Fetch-Site": {"same-origin"}})
	if conn == nil {
		t.Fatalf("ws with session cookie failed: status = %d", status)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	// API key: accepted (how another service would listen for events).
	status, conn = wsDial(ctx, wsURL, http.Header{"X-Api-Key": {routerTestKey}})
	if conn == nil {
		t.Fatalf("ws with API key failed: status = %d", status)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	// Cross-site WebSocket hijack with a valid cookie: rejected.
	if status, _ := wsDial(ctx, wsURL, http.Header{"Cookie": {cookie}, "Sec-Fetch-Site": {"cross-site"}}); status != http.StatusForbidden {
		t.Fatalf("cross-site ws with cookie: status = %d, want 403", status)
	}
}

// ── Default mode: no login on your own network ────────────────────────────

// remote makes a request look like it came from the internet through a
// local reverse proxy (the test client itself is on 127.0.0.1).
var remote = map[string]string{"X-Forwarded-For": "203.0.113.9", "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}

func TestAuth_DefaultLocalNeedsNoLogin(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	sameOrigin := map[string]string{"Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}
	r, _ := e.do(t, "GET", "/api/v1/system/status", sameOrigin, "")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("local GET with no credentials: status = %d, want 200", r.StatusCode)
	}
	r, _ = e.do(t, "PUT", authPath, sameOrigin, harmlessAuth)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("local PUT with no credentials: status = %d, want 200", r.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/v1/ws"
	status, conn := wsDial(ctx, wsURL, http.Header{"Sec-Fetch-Site": {"same-origin"}})
	if conn == nil {
		t.Fatalf("local ws with no credentials failed: status = %d", status)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

func TestAuth_DefaultRemoteStillNeedsLogin(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	for _, ep := range protectedEndpoints {
		resp, body := e.do(t, ep.method, ep.path, remote, harmlessAuth)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s from the internet: status = %d, want 401", ep.method, ep.path, resp.StatusCode)
		}
		if strings.Contains(body, routerTestKey) {
			t.Errorf("%s %s leaked the API key", ep.method, ep.path)
		}
	}
	if e.configWritten() {
		t.Fatal("a remote request reached the auth settings handler")
	}
}

// A malicious web page open in a browser on the LAN must not be able to
// drive the API through the local bypass.
func TestAuth_DefaultLocalCrossSiteRejected(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	resp, _ := e.do(t, "PUT", authPath, map[string]string{"Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"}, harmlessAuth)
	if resp.StatusCode != http.StatusForbidden || e.configWritten() {
		t.Fatalf("cross-site PUT via local bypass: status = %d config written = %v, want 403 and false", resp.StatusCode, e.configWritten())
	}
	resp, body := e.do(t, "GET", apiKeyPath, map[string]string{"Sec-Fetch-Site": "cross-site"}, "")
	if resp.StatusCode != http.StatusForbidden || strings.Contains(body, routerTestKey) {
		t.Fatalf("cross-site GET via local bypass: status = %d, want 403 without the key", resp.StatusCode)
	}
}

func TestAuth_Status(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	_, body := e.do(t, "GET", "/api/v1/auth/status", map[string]string{"Sec-Fetch-Site": "same-origin"}, "")
	if !strings.Contains(body, `"authenticated":true`) || !strings.Contains(body, `"method":"local"`) ||
		!strings.Contains(body, `"credentials_configured":false`) {
		t.Fatalf("local status = %s", body)
	}
	_, body = e.do(t, "GET", "/api/v1/auth/status", remote, "")
	if !strings.Contains(body, `"authenticated":false`) {
		t.Fatalf("remote status = %s", body)
	}

	strict := newTestEnv(t, routerTestKey)
	_, body = strict.do(t, "GET", "/api/v1/auth/status", nil, "")
	if !strings.Contains(body, `"authenticated":false`) || !strings.Contains(body, `"credentials_configured":true`) {
		t.Fatalf("strict status = %s", body)
	}
}

func TestAuth_LoginWithoutCredentialsConfigured(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	resp, _ := e.do(t, "POST", "/api/v1/auth/login", remote, `{"username":"admin","password":"anything"}`)
	if resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 {
		t.Fatalf("status = %d, want 401 with no cookie", resp.StatusCode)
	}
	// The API key is not a login password.
	resp, _ = e.do(t, "POST", "/api/v1/auth/login", remote, `{"username":"admin","password":"`+routerTestKey+`"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("API key as password: status = %d, want 401", resp.StatusCode)
	}
}

func TestAuth_SettingsFlow(t *testing.T) {
	fastPasswordHashing(t)

	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	local := map[string]string{"Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}

	// Can't require a login everywhere before one exists.
	r, _ := e.do(t, "PUT", authPath, local, `{"required":"enabled","username":""}`)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("enable without login: status = %d, want 400", r.StatusCode)
	}
	r, _ = e.do(t, "PUT", authPath, local, `{"required":"disabled_for_local","username":"me","password":"short"}`)
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("short password: status = %d, want 400", r.StatusCode)
	}

	// Set a login; LAN still needs none, the internet can now log in.
	r, body := e.do(t, "PUT", authPath, local, `{"required":"disabled_for_local","username":"me","password":"long enough pw"}`)
	if r.StatusCode != http.StatusOK || strings.Contains(body, "pbkdf2") {
		t.Fatalf("set login: status = %d body = %s", r.StatusCode, body)
	}
	raw, _ := os.ReadFile(e.configPath)
	if !strings.Contains(string(raw), "pbkdf2-sha256$") || strings.Contains(string(raw), "long enough pw") {
		t.Fatalf("config.yaml should hold the hash, not the password:\n%s", raw)
	}
	if r, _ := e.do(t, "GET", "/api/v1/system/status", local, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("LAN after setting login: status = %d, want 200", r.StatusCode)
	}
	r, _ = e.do(t, "POST", "/api/v1/auth/login", remote, `{"username":"me","password":"long enough pw"}`)
	var cookie *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == middleware.SessionCookieName {
			cookie = c
		}
	}
	if r.StatusCode != http.StatusNoContent || cookie == nil {
		t.Fatalf("remote login: status = %d", r.StatusCode)
	}
	withCookie := map[string]string{
		"X-Forwarded-For": "203.0.113.9", "Sec-Fetch-Site": "same-origin",
		"Content-Type": "application/json", "Cookie": cookie.Name + "=" + cookie.Value,
	}
	if r, _ := e.do(t, "GET", "/api/v1/system/status", withCookie, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("remote with session: status = %d, want 200", r.StatusCode)
	}

	// Once a login exists, changing it from a browser needs the current
	// password: the local bypass (anyone on the LAN) and a copied session
	// cookie must not be enough to take the login over.
	r, _ = e.do(t, "PUT", authPath, local, `{"required":"enabled","username":"me","password":"attacker pw 123"}`)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("REGRESSION: change login from the LAN without the current password: status = %d, want 403", r.StatusCode)
	}
	r, _ = e.do(t, "PUT", authPath, withCookie, `{"required":"enabled","username":"me","current_password":"wrong"}`)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("change login with a session but wrong current password: status = %d, want 403", r.StatusCode)
	}

	// Require login everywhere (keeping the password); LAN now needs it too.
	r, _ = e.do(t, "PUT", authPath, local, `{"required":"enabled","username":"me","current_password":"long enough pw"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("enable: status = %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/v1/system/status", local, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("LAN with required=enabled: status = %d, want 401", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/v1/system/status", withCookie, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("session after enabling (same password): status = %d, want 200", r.StatusCode)
	}

	// Changing the password logs existing sessions out.
	apiKey := map[string]string{"X-Api-Key": routerTestKey, "Content-Type": "application/json"}
	r, _ = e.do(t, "PUT", authPath, apiKey, `{"required":"enabled","username":"me","password":"a new password"}`)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("change password: status = %d", r.StatusCode)
	}
	if r, _ := e.do(t, "GET", "/api/v1/system/status", withCookie, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old session after password change: status = %d, want 401", r.StatusCode)
	}
}

// ── Local-bypass hardening ────────────────────────────────────────────────

// A page on another site, open in a LAN browser, must not be able to open
// the event stream through the local bypass. Over plain HTTP the browser
// sends no Sec-Fetch-Site, only Origin.
func TestAuth_DefaultLocalWebSocketForeignOriginRejected(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/v1/ws"
	if status, conn := wsDial(ctx, wsURL, http.Header{"Origin": {"https://evil.example"}}); conn != nil || status != http.StatusForbidden {
		if conn != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}
		t.Fatalf("REGRESSION: cross-site ws via local bypass: status = %d, want 403 (crossSiteSafe must check Origin on GET)", status)
	}
	// Same-origin ws (Origin matches Host) still works without a login.
	status, conn := wsDial(ctx, wsURL, http.Header{"Origin": {e.srv.URL}})
	if conn == nil {
		t.Fatalf("same-origin ws via local bypass failed: status = %d", status)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// DNS rebinding: the request comes from the LAN browser, but the Host is
// the attacker's domain; the local bypass must not apply.
func TestAuth_DefaultLocalRebindingHostRejected(t *testing.T) {
	e := newTestEnvWith(t, routerTestKey, middleware.AuthSettings{})
	for _, ep := range []struct{ method, path string }{
		{"GET", apiKeyPath},
		{"PUT", authPath},
	} {
		req, err := http.NewRequestWithContext(context.Background(), ep.method, e.srv.URL+ep.path, strings.NewReader(harmlessAuth))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Host = "rebind.attacker.example:8585"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || strings.Contains(string(b), routerTestKey) {
			t.Fatalf("REGRESSION: %s %s with a rebinding Host: status = %d, want 401 without the key", ep.method, ep.path, resp.StatusCode)
		}
	}
	if e.configWritten() {
		t.Fatal("a rebinding request reached the auth settings handler")
	}
}
