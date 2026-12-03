package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const testFixture = `
server:
  port: 8585
database:
  path: "/tmp/morse-test.db"
`

func writeFixture(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad_Defaults(t *testing.T) {
	cfg, err := Load(writeFixture(t, t.TempDir(), "config.yaml", "{}\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != DefaultPort {
		t.Errorf("Server.Port = %d; want %d", cfg.Server.Port, DefaultPort)
	}
	if cfg.Auth.Required != "disabled_for_local" {
		t.Errorf("Auth.Required = %q; want disabled_for_local", cfg.Auth.Required)
	}
	if want := []string{DefaultMediaRoot}; !reflect.DeepEqual(cfg.Media.Roots, want) {
		t.Errorf("Media.Roots = %q; want %q", cfg.Media.Roots, want)
	}
	if cfg.Database.Path == "" {
		t.Error("Database.Path is empty; a default must be chosen")
	}
}

// TestLoadFromEnv_Critical guards the Viper AutomaticEnv gotcha that has
// bitten the other Beacon apps: an env var whose key has neither a
// SetDefault nor a BindEnv in Load is silently dropped. If you add a
// setting that ships via environment variable, add it here too.
func TestLoadFromEnv_Critical(t *testing.T) {
	cfgPath := writeFixture(t, t.TempDir(), "config.yaml", "{}\n")

	t.Setenv("MORSE_SERVER_HOST", "127.0.0.1")
	t.Setenv("MORSE_SERVER_PORT", "9999")
	t.Setenv("MORSE_DATABASE_PATH", "/tmp/env.db")
	t.Setenv("MORSE_LOG_LEVEL", "debug")
	t.Setenv("MORSE_LOG_FORMAT", "text")
	t.Setenv("MORSE_AUTH_API_KEY", "env-key")
	t.Setenv("MORSE_AUTH_REQUIRED", "enabled")
	t.Setenv("MORSE_AUTH_USERNAME", "admin")
	t.Setenv("MORSE_AUTH_PASSWORD_HASH", "hash")
	t.Setenv("MORSE_MEDIA_ROOTS", "/data, /mnt/nas/media")
	t.Setenv("MORSE_MEDIA_FFPROBE_PATH", "/opt/ffprobe")
	t.Setenv("MORSE_PULSE_URL", "http://pulse:9696")
	t.Setenv("MORSE_PULSE_API_KEY", "pulse-key")
	t.Setenv("MORSE_OPENSUBTITLES_API_KEY", "os-key")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	checks := []struct {
		name      string
		got, want any
	}{
		{"MORSE_SERVER_HOST", cfg.Server.Host, "127.0.0.1"},
		{"MORSE_SERVER_PORT", cfg.Server.Port, 9999},
		{"MORSE_DATABASE_PATH", cfg.Database.Path, "/tmp/env.db"},
		{"MORSE_LOG_LEVEL", cfg.Log.Level, "debug"},
		{"MORSE_LOG_FORMAT", cfg.Log.Format, "text"},
		{"MORSE_AUTH_API_KEY", cfg.Auth.APIKey.Value(), "env-key"},
		{"MORSE_AUTH_REQUIRED", cfg.Auth.Required, "enabled"},
		{"MORSE_AUTH_USERNAME", cfg.Auth.Username, "admin"},
		{"MORSE_AUTH_PASSWORD_HASH", cfg.Auth.PasswordHash.Value(), "hash"},
		{"MORSE_MEDIA_ROOTS", cfg.Media.Roots, []string{"/data", "/mnt/nas/media"}},
		{"MORSE_MEDIA_FFPROBE_PATH", cfg.Media.FFprobePath, "/opt/ffprobe"},
		{"MORSE_PULSE_URL", cfg.Pulse.URL, "http://pulse:9696"},
		{"MORSE_PULSE_API_KEY", cfg.Pulse.APIKey.Value(), "pulse-key"},
		{"MORSE_OPENSUBTITLES_API_KEY", cfg.OpenSubtitles.APIKey.Value(), "os-key"},
	}
	for _, c := range checks {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s did not reach the config: got %#v, want %#v (missing SetDefault/BindEnv in Load?)", c.name, c.got, c.want)
		}
	}
}

func TestLoad_ReadsDatabasePath(t *testing.T) {
	cfg, err := Load(writeFixture(t, t.TempDir(), "config.yaml", testFixture))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Database.Path; got != "/tmp/morse-test.db" {
		t.Fatalf("Database.Path = %q; want /tmp/morse-test.db", got)
	}
}

func TestLoad_PulseAPIKeyFileOverridesInlineKey(t *testing.T) {
	dir := t.TempDir()
	cfgPath := writeFixture(t, dir, "config.yaml", testFixture)
	keyFile := writeFixture(t, dir, "pulse.txt", "secret-key\n")

	t.Setenv("MORSE_PULSE_API_KEY", "inline-loses")
	t.Setenv("MORSE_PULSE_API_KEY_FILE", keyFile)

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Pulse.APIKey.Value(); got != "secret-key" {
		t.Fatalf("Pulse.APIKey = %q; want secret-key (file must override the inline env value)", got)
	}
}

func TestLoad_InvalidPulseAPIKeyFilePath_Errors(t *testing.T) {
	cfgPath := writeFixture(t, t.TempDir(), "config.yaml", testFixture)
	t.Setenv("MORSE_PULSE_API_KEY_FILE", "/nonexistent/pulse-api-key")
	if _, err := Load(cfgPath); err == nil {
		t.Fatal("expected error when pulse api_key_file path is invalid")
	}
}

// The proxy and host lists must reach the config from both config.yaml and
// the environment (comma-separated). If MORSE_SERVER_TRUSTED_PROXIES were
// silently dropped, a proxy without forwarding headers would make every
// visitor look local.
func TestLoad_TrustedProxiesAndAllowedHosts(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(writeFixture(t, dir, "config.yaml", `
server:
  trusted_proxies: ["172.18.0.0/16"]
  allowed_hosts: ["morse.home.example.com"]
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Server.TrustedProxies; len(got) != 1 || got[0] != "172.18.0.0/16" {
		t.Fatalf("yaml trusted_proxies = %q", got)
	}
	if got := cfg.Server.AllowedHosts; len(got) != 1 || got[0] != "morse.home.example.com" {
		t.Fatalf("yaml allowed_hosts = %q", got)
	}

	t.Setenv("MORSE_SERVER_TRUSTED_PROXIES", "10.0.0.2,172.19.0.0/16")
	t.Setenv("MORSE_SERVER_ALLOWED_HOSTS", "a.example.com")
	cfg, err = Load(writeFixture(t, dir, "plain.yaml", testFixture))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Server.TrustedProxies; len(got) != 2 || got[0] != "10.0.0.2" || got[1] != "172.19.0.0/16" {
		t.Fatalf("MORSE_SERVER_TRUSTED_PROXIES = %q, want [10.0.0.2 172.19.0.0/16]", got)
	}
	if got := cfg.Server.AllowedHosts; len(got) != 1 || got[0] != "a.example.com" {
		t.Fatalf("MORSE_SERVER_ALLOWED_HOSTS = %q", got)
	}
}

func TestLoad_MediaRootsRejectsUnsafe(t *testing.T) {
	for name, yaml := range map[string]string{
		"relative":        "media:\n  roots: [\"media\"]\n",
		"filesystem root": "media:\n  roots: [\"/\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeFixture(t, t.TempDir(), "config.yaml", yaml)); err == nil {
				t.Fatalf("expected an error for %s media root", name)
			}
		})
	}
}

func TestLoad_MediaRootsCleanedAndDeduplicated(t *testing.T) {
	cfg, err := Load(writeFixture(t, t.TempDir(), "config.yaml",
		"media:\n  roots: [\"/data/\", \"/data\", \"/mnt/x/../media\"]\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"/data", "/mnt/media"}; !reflect.DeepEqual(cfg.Media.Roots, want) {
		t.Fatalf("Media.Roots = %q; want %q", cfg.Media.Roots, want)
	}
}

func TestEnsureAPIKey(t *testing.T) {
	cfg := &Config{}
	generated, err := EnsureAPIKey(cfg)
	if err != nil || !generated {
		t.Fatalf("EnsureAPIKey = %v, %v; want true, nil", generated, err)
	}
	if len(cfg.Auth.APIKey.Value()) != 64 {
		t.Fatalf("generated key length = %d; want 64 hex chars", len(cfg.Auth.APIKey.Value()))
	}
	first := cfg.Auth.APIKey.Value()
	if generated, _ := EnsureAPIKey(cfg); generated || cfg.Auth.APIKey.Value() != first {
		t.Fatal("EnsureAPIKey must not replace an existing key")
	}
}

// config.example.yaml is what people copy; it must load and must match the
// built-in defaults.
func TestLoad_ExampleConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatalf("config.example.yaml does not load: %v", err)
	}
	if cfg.Server.Port != DefaultPort || cfg.Server.Host != DefaultHost {
		t.Errorf("example server = %s:%d; want the defaults %s:%d", cfg.Server.Host, cfg.Server.Port, DefaultHost, DefaultPort)
	}
	if want := []string{DefaultMediaRoot}; !reflect.DeepEqual(cfg.Media.Roots, want) {
		t.Errorf("example media.roots = %q; want %q", cfg.Media.Roots, want)
	}
	if cfg.Log.Level != DefaultLogLevel || cfg.Log.Format != DefaultLogFormat {
		t.Errorf("example log = %s/%s; want the defaults", cfg.Log.Level, cfg.Log.Format)
	}
}
