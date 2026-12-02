package middleware

// hardening_test.go — regression suite for the local-bypass hardening
// (security review of PR #75). Each test names the finding it guards.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Finding 6: auth.required must fail closed on anything unexpected.
func TestParseAuthRequired(t *testing.T) {
	for in, want := range map[string]string{
		"": AuthDisabledForLocal, "disabled_for_local": AuthDisabledForLocal,
		"enabled": AuthEnabled, "Enabled": AuthEnabled, " ENABLED ": AuthEnabled,
	} {
		if got, err := ParseAuthRequired(in); err != nil || got != want {
			t.Errorf("ParseAuthRequired(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"true", "yes", "required", "enable", "disabled"} {
		if _, err := ParseAuthRequired(bad); err == nil {
			t.Errorf("ParseAuthRequired(%q) accepted; unknown values must be an error", bad)
		}
	}
}

func TestSetSettings_UnknownRequiredFailsClosed(t *testing.T) {
	a := NewAuth(testKey, testSettings(t, "Enable")) // typo
	if a.Settings().Required != AuthEnabled {
		t.Fatalf("required = %q, want %q: a typo must not leave the local bypass on", a.Settings().Required, AuthEnabled)
	}
	r := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:8383/api/v1/x", nil)
	r.RemoteAddr = "192.168.1.20:1"
	if a.authenticate(r) != authNone {
		t.Fatal("LAN request let in under a mistyped auth.required")
	}
}

// Finding 2: DNS rebinding. Only hosts nobody on the internet can point at
// a LAN IP may use the local bypass.
func TestHostAllowsLocal(t *testing.T) {
	allowed := []string{"pilot.home.example.com"}
	cases := map[string]bool{
		"192.168.1.10:8383": true, "192.168.1.10": true, "[fd00::5]:8383": true, "[::1]:8383": true,
		"localhost:8383": true, "LOCALHOST": true, "nas:8383": true, "pilot": true,
		"nas.local:8383": true, "pilot.lan": true, "pilot.home.arpa": true, "pilot.internal": true,
		"app.localhost": true, "pilot.home.example.com:8383": true, "Pilot.Home.Example.Com.": true,
		"rebind.attacker.example:8383": false, "pilot.example.com": false, "evil.local.example.com": false,
		"": false,
	}
	for host, want := range cases {
		if got := hostAllowsLocal(host, allowed); got != want {
			t.Errorf("hostAllowsLocal(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestAuthenticate_RebindingHostNeedsLogin(t *testing.T) {
	a := NewAuth(testKey, AuthSettings{})
	r := httptest.NewRequest(http.MethodGet, "http://rebind.attacker.example:8383/api/v1/system/config/apikey", nil)
	r.RemoteAddr = "192.168.1.20:1" // the victim's LAN browser
	if a.authenticate(r) != authNone {
		t.Fatal("REGRESSION: local bypass accepted a public Host (DNS rebinding). See hostAllowsLocal in trust.go.")
	}
}

// Finding 1: a trusted proxy that forwards without saying who the client
// is must not make the client look local.
func TestClientIsLocalWith_TrustedProxy(t *testing.T) {
	trust, err := ParseNetworkTrust([]string{"172.18.0.0/16", "10.0.0.2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := func(peer string, hdr ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:8383/", nil)
		r.RemoteAddr = peer
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		return r
	}
	cases := []struct {
		name string
		r    *http.Request
		want bool
	}{
		{"trusted proxy, no header", req("172.18.0.5:1"), false},
		{"trusted single IP, no header", req("10.0.0.2:1"), false},
		{"trusted proxy, LAN client", req("172.18.0.5:1", "X-Forwarded-For", "192.168.1.30"), true},
		{"trusted proxy, internet client", req("172.18.0.5:1", "X-Forwarded-For", "203.0.113.9"), false},
		{"untrusted LAN peer, no header", req("192.168.1.30:1"), true},
		{"internet peer", req("203.0.113.9:1"), false},
	}
	for _, c := range cases {
		if got := clientIsLocalWith(c.r, trust); got != c.want {
			t.Errorf("%s: clientIsLocalWith = %v, want %v", c.name, got, c.want)
		}
	}
	if _, err := ParseNetworkTrust([]string{"not-a-cidr"}, nil); err == nil {
		t.Error("ParseNetworkTrust accepted a bad proxy entry")
	}
}

// Finding 5: login attempts are throttled per client address.
func TestLogin_RateLimited(t *testing.T) {
	a := NewAuth(testKey, testSettings(t, AuthEnabled))
	now := time.Unix(1_800_000_000, 0)
	a.now = func() time.Time { return now }
	attempt := func(peer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:8383/api/v1/auth/login",
			strings.NewReader(`{"username":"admin","password":"wrong"}`))
		r.RemoteAddr = peer
		w := httptest.NewRecorder()
		a.LoginHandler()(w, r)
		return w
	}
	for i := 0; i < loginBurst; i++ {
		if w := attempt("203.0.113.9:1"); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want 401", i+1, w.Code)
		}
	}
	w := attempt("203.0.113.9:1")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("attempt past the burst: status %d (Retry-After %q), want 429 with Retry-After", w.Code, w.Header().Get("Retry-After"))
	}
	if w := attempt("198.51.100.7:1"); w.Code != http.StatusUnauthorized {
		t.Fatalf("another client was throttled too: status %d", w.Code)
	}
	now = now.Add(loginRefill)
	if w := attempt("203.0.113.9:1"); w.Code != http.StatusUnauthorized {
		t.Fatalf("after one refill interval: status %d, want 401 (allowed again)", w.Code)
	}
}

func TestClientAddr_UsesForwardedOnlyFromTrustedProxy(t *testing.T) {
	trust, _ := ParseNetworkTrust([]string{"172.18.0.0/16"}, nil)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr = "172.18.0.5:1"
	r.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.9")
	if got := clientAddr(r, trust); got != "203.0.113.9" {
		t.Errorf("behind trusted proxy: clientAddr = %q, want the proxy-reported 203.0.113.9", got)
	}
	r.RemoteAddr = "203.0.113.50:1"
	if got := clientAddr(r, trust); got != "203.0.113.50" {
		t.Errorf("untrusted peer: clientAddr = %q; a client must not pick its own rate-limit key", got)
	}
}
