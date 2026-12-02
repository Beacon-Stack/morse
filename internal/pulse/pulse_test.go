package pulse

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/beacon-stack/pulse/pkg/sdk"

	"github.com/beacon-stack/morse/internal/config"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakePulse records what Morse sends when it registers.
type fakePulse struct {
	mu       sync.Mutex
	body     map[string]any
	apiKey   string
	requests int
}

func (f *fakePulse) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/services/register", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		f.apiKey = r.Header.Get("X-Api-Key")
		_ = json.NewDecoder(r.Body).Decode(&f.body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sdk.Service{ID: "svc-123", Name: "morse", Type: ServiceType})
	})
	return mux
}

// The registration payload is a contract with Pulse and with every app
// that discovers Morse through it: Pilot and Prism look Morse up by the
// supports_subtitles capability and call it with the api_key sent here.
func TestNew_RegistersAsSubtitleService(t *testing.T) {
	fake := &fakePulse{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	t.Setenv("ADVERTISE_HOST", "morse.lan")

	integ, err := New(config.PulseConfig{URL: srv.URL, APIKey: "pulse-key"}, "0.0.0.0", 8585, "morse-own-key", discardLogger())
	if err != nil || integ == nil {
		t.Fatalf("New = %v, %v; want an integration", integ, err)
	}
	defer integ.Close()

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.apiKey != "pulse-key" {
		t.Errorf("X-Api-Key sent to Pulse = %q; want pulse-key", fake.apiKey)
	}
	want := map[string]any{
		"name":       "morse",
		"type":       "subtitle-manager",
		"api_url":    "http://morse.lan:8585",
		"health_url": "http://morse.lan:8585/health",
		"api_key":    "morse-own-key",
	}
	for k, v := range want {
		if fake.body[k] != v {
			t.Errorf("registration %s = %v; want %v", k, fake.body[k], v)
		}
	}
	caps, _ := fake.body["capabilities"].([]any)
	found := false
	for _, c := range caps {
		if c == CapabilitySubtitles {
			found = true
		}
	}
	if !found {
		t.Errorf("capabilities = %v; must include %q so other apps can discover Morse", caps, CapabilitySubtitles)
	}
	if integ.Client.ServiceID() != "svc-123" {
		t.Errorf("ServiceID = %q; want svc-123", integ.Client.ServiceID())
	}
}

func TestNew_DisabledWithoutURL(t *testing.T) {
	integ, err := New(config.PulseConfig{}, "0.0.0.0", 8585, "k", discardLogger())
	if integ != nil || err != nil {
		t.Fatalf("New with no URL = %v, %v; want nil, nil", integ, err)
	}
}

func TestAdvertiseURL(t *testing.T) {
	t.Setenv("ADVERTISE_HOST", "")
	if got := AdvertiseURL("192.168.1.5", 8585); got != "http://192.168.1.5:8585" {
		t.Errorf("explicit bind host: got %q", got)
	}
	if got := AdvertiseURL("::1", 8585); got != "http://[::1]:8585" {
		t.Errorf("IPv6 bind host: got %q", got)
	}
	t.Setenv("ADVERTISE_HOST", "nas")
	for _, bind := range []string{"0.0.0.0", "", "::"} {
		if got := AdvertiseURL(bind, 8585); got != "http://nas:8585" {
			t.Errorf("bind %q with ADVERTISE_HOST: got %q", bind, got)
		}
	}
	// An explicit bind address wins over ADVERTISE_HOST.
	if got := AdvertiseURL("10.0.0.9", 8585); got != "http://10.0.0.9:8585" {
		t.Errorf("explicit bind host with ADVERTISE_HOST set: got %q", got)
	}
}

func TestAPIKeyFromPulseConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got := apiKeyFromPulseConfig(write("a.yaml", "auth:\n  api_key: \"abc123\"\n")); got != "abc123" {
		t.Errorf("quoted key: got %q", got)
	}
	if got := apiKeyFromPulseConfig(write("b.yaml", "auth:\n  api_key: '***'\n")); got != "" {
		t.Errorf("masked key must be ignored: got %q", got)
	}
	if got := apiKeyFromPulseConfig(filepath.Join(dir, "missing.yaml")); got != "" {
		t.Errorf("missing file: got %q", got)
	}
}

func waitDone(t *testing.T, m *Manager) {
	t.Helper()
	select {
	case <-m.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("registration did not finish")
	}
}

func TestManager_DisabledWithoutURL(t *testing.T) {
	m := Start(config.PulseConfig{}, "0.0.0.0", 8585, "k", discardLogger())
	waitDone(t, m)
	if s := m.Status(); s.State != StateDisabled {
		t.Fatalf("state = %q; want disabled", s.State)
	}
	if m.Integration() != nil {
		t.Fatal("Integration() must be nil when disabled")
	}
	m.Close() // must not panic
}

func TestManager_Connects(t *testing.T) {
	fake := &fakePulse{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	m := Start(config.PulseConfig{URL: srv.URL, APIKey: "pulse-key"}, "127.0.0.1", 8585, "k", discardLogger())
	waitDone(t, m)
	defer m.Close()

	s := m.Status()
	if s.State != StateConnected || s.ServiceID != "svc-123" || s.URL != srv.URL {
		t.Fatalf("status = %+v; want connected with service id svc-123", s)
	}
	if s.AdvertiseURL != "http://127.0.0.1:8585" {
		t.Errorf("AdvertiseURL = %q", s.AdvertiseURL)
	}
	if m.Integration() == nil {
		t.Fatal("Integration() is nil after connecting")
	}
}

func TestManager_FailureKeepsRunningStandalone(t *testing.T) {
	failing := func(config.PulseConfig, string, int, string, *slog.Logger) (*Integration, error) {
		return nil, errors.New("connection refused")
	}
	m := start(failing, config.PulseConfig{URL: "http://pulse.invalid:9696", APIKey: "k"}, "0.0.0.0", 8585, "k", discardLogger())
	waitDone(t, m)
	s := m.Status()
	if s.State != StateFailed || s.Error != "connection refused" {
		t.Fatalf("status = %+v; want failed with the error", s)
	}
	if m.Integration() != nil {
		t.Fatal("Integration() must be nil after a failed registration")
	}
	m.Close()
}

// Shutting down while registration is still retrying must not leave a
// heartbeat goroutine running once the registration finally succeeds.
func TestManager_CloseDuringRegistration(t *testing.T) {
	fake := &fakePulse{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	release := make(chan struct{})
	slow := func(cfg config.PulseConfig, host string, port int, key string, logger *slog.Logger) (*Integration, error) {
		<-release
		return New(cfg, host, port, key, logger)
	}
	m := start(slow, config.PulseConfig{URL: srv.URL, APIKey: "k"}, "127.0.0.1", 8585, "k", discardLogger())
	if s := m.Status(); s.State != StateConnecting {
		t.Fatalf("state before registration finishes = %q; want connecting", s.State)
	}
	m.Close()
	close(release)
	waitDone(t, m)
	if m.Integration() != nil {
		t.Fatal("Integration() must stay nil when Close ran before registration finished")
	}
}
