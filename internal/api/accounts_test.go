package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/beacon-stack/morse/internal/api/middleware"
)

// fakeOpenSubtitles answers the login the way OpenSubtitles does: a token
// for the password "right", 401 for anything else.
type fakeOpenSubtitles struct {
	srv    *httptest.Server
	mu     sync.Mutex
	logins int
}

func newFakeOpenSubtitles(t *testing.T) *fakeOpenSubtitles {
	t.Helper()
	f := &fakeOpenSubtitles{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login" {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		f.mu.Lock()
		f.logins++
		f.mu.Unlock()
		var body struct{ Username, Password string }
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		if body.Password != "right" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"tok","base_url":"api.opensubtitles.com","user":{"allowed_downloads":20,"vip":false},"status":200}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// openEnv lets the test client in without a login, as on a home network.
func openEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, routerTestKey, middleware.AuthSettings{Required: middleware.AuthDisabledForLocal})
}

func providerEntry(t *testing.T, e *testEnv, name string) (map[string]any, string) {
	t.Helper()
	resp, body := e.do(t, "GET", "/api/v1/providers", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /providers = %d: %s", resp.StatusCode, body)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p["name"] == name {
			return p, body
		}
	}
	t.Fatalf("provider %q is not listed: %s", name, body)
	return nil, ""
}

func TestProviderAccount_EnterTestAndForget(t *testing.T) {
	e := openEnv(t)
	json := map[string]string{"Content-Type": "application/json"}
	const path = "/api/v1/providers/opensubtitles/account"

	p, _ := providerEntry(t, e, "opensubtitles")
	if p["ready"] != false || p["requires_key"] != true || !strings.Contains(p["not_ready_reason"].(string), "account") {
		t.Fatalf("before an account is entered: %v", p)
	}

	// A refused password is reported and not kept.
	resp, body := e.do(t, "PUT", path, json, `{"username":"me","password":"wr0ng-pass"}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "refused") {
		t.Fatalf("wrong password: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "wr0ng-pass") {
		t.Fatalf("the error echoed the password: %s", body)
	}
	if p, _ := providerEntry(t, e, "opensubtitles"); p["ready"] != false || p["username"] != nil {
		t.Fatalf("after a refused account: %v", p)
	}

	resp, body = e.do(t, "PUT", path, json, `{"username":"me","password":"right"}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"daily_downloads":20`) || !strings.Contains(body, `"username":"me"`) {
		t.Fatalf("right password: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "right") {
		t.Fatalf("the answer contains the password: %s", body)
	}
	p, listing := providerEntry(t, e, "opensubtitles")
	if p["ready"] != true || p["username"] != "me" {
		t.Fatalf("after the account is entered: %v", p)
	}
	if strings.Contains(listing, "right") || strings.Contains(listing, "password") || strings.Contains(listing, "test-app-key") {
		t.Fatalf("the provider list reveals a secret: %s", listing)
	}

	if resp, body := e.do(t, "POST", path+"/test", json, ""); resp.StatusCode != http.StatusOK || strings.Contains(body, "right") {
		t.Fatalf("test: %d %s", resp.StatusCode, body)
	}

	if resp, body := e.do(t, "DELETE", path, nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d %s", resp.StatusCode, body)
	}
	if p, _ := providerEntry(t, e, "opensubtitles"); p["ready"] != false || p["username"] != nil {
		t.Fatalf("after the account is forgotten: %v", p)
	}

	// Providers without accounts, and names that do not exist.
	if resp, _ := e.do(t, "PUT", "/api/v1/providers/stub/account", json, `{"username":"a","password":"b"}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("account on a provider that has none: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", "/api/v1/providers/nope/account", json, `{"username":"a","password":"b"}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown provider: %d", resp.StatusCode)
	}
}
