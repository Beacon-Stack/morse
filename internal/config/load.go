package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"

	"github.com/beacon-stack/pulse/pkg/secretfile"

	"github.com/beacon-stack/morse/internal/version"
)

// Defaults applied when neither config.yaml nor the environment sets a value.
const (
	DefaultHost      = "0.0.0.0"
	DefaultPort      = 8585
	DefaultLogLevel  = "info"
	DefaultLogFormat = "json"
	DefaultMediaRoot = "/data"
)

// Load reads configuration from a YAML file and environment variables.
// If cfgFile is empty, the following paths are searched in order:
//
//	/config/config.yaml              (Docker volume mount)
//	$HOME/.config/morse/config.yaml
//	/etc/morse/config.yaml
//	./config.yaml
//
// A missing config file is not an error: defaults and environment
// variables are always applied.
func Load(cfgFile string) (*Config, error) {
	name := version.AppName
	envPrefix := strings.ToUpper(name)

	v := viper.New()

	// Every key that can come from the environment needs a SetDefault (or
	// an explicit BindEnv below). Viper's AutomaticEnv only sees keys it
	// already knows about, so a key missing here silently ignores its
	// MORSE_* variable. TestLoadFromEnv_Critical guards this.
	v.SetDefault("server.host", DefaultHost)
	v.SetDefault("server.port", DefaultPort)
	v.SetDefault("server.trusted_proxies", []string{})
	v.SetDefault("server.allowed_hosts", []string{})
	v.SetDefault("log.level", DefaultLogLevel)
	v.SetDefault("log.format", DefaultLogFormat)
	v.SetDefault("auth.required", "disabled_for_local")
	v.SetDefault("auth.username", "")
	v.SetDefault("media.roots", []string{DefaultMediaRoot})
	v.SetDefault("media.ffprobe_path", "")
	v.SetDefault("pulse.url", "")

	if cfgFile != "" {
		v.SetConfigFile(cfgFile)
	} else {
		home, _ := os.UserHomeDir()
		v.SetConfigName("config")
		v.SetConfigType("yaml")
		v.AddConfigPath("/config") // Docker volume mount point
		if home != "" {
			v.AddConfigPath(filepath.Join(home, ".config", name))
		}
		v.AddConfigPath("/etc/" + name)
		v.AddConfigPath(".")
	}

	v.SetEnvPrefix(envPrefix)
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	// Explicit bindings for keys with no default.
	_ = v.BindEnv("auth.api_key", envPrefix+"_AUTH_API_KEY")
	_ = v.BindEnv("auth.password_hash", envPrefix+"_AUTH_PASSWORD_HASH")
	_ = v.BindEnv("database.path", envPrefix+"_DATABASE_PATH")
	_ = v.BindEnv("pulse.api_key", envPrefix+"_PULSE_API_KEY")
	_ = v.BindEnv("pulse.api_key_file", envPrefix+"_PULSE_API_KEY_FILE")
	_ = v.BindEnv("opensubtitles.api_key", envPrefix+"_OPENSUBTITLES_API_KEY")

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("reading config file: %w", err)
		}
	}
	configFileUsed := v.ConfigFileUsed()

	var cfg Config
	if err := v.Unmarshal(&cfg, viper.DecodeHook(
		mapstructure.ComposeDecodeHookFunc(
			secretDecodeHook,
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		),
	)); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if cfg.Pulse.APIKeyFile != "" {
		contents, err := secretfile.Read(cfg.Pulse.APIKeyFile)
		if err != nil {
			return nil, fmt.Errorf("reading Pulse API key file: %w", err)
		}
		cfg.Pulse.APIKey = Secret(contents)
	}

	// Default database path: /config when it exists (Docker volume),
	// otherwise ~/.config/morse/ (bare metal).
	if cfg.Database.Path == "" {
		dbFile := name + ".db"
		if info, err := os.Stat("/config"); err == nil && info.IsDir() {
			cfg.Database.Path = filepath.Join("/config", dbFile)
		} else if home, _ := os.UserHomeDir(); home != "" {
			cfg.Database.Path = filepath.Join(home, ".config", name, dbFile)
		} else {
			cfg.Database.Path = filepath.Join("/config", dbFile)
		}
	}

	roots, err := cleanRoots(cfg.Media.Roots)
	if err != nil {
		return nil, err
	}
	cfg.Media.Roots = roots

	cfg.ConfigFile = configFileUsed
	return &cfg, nil
}

// cleanRoots trims, cleans and de-duplicates the media roots. Every root
// must be an absolute path other than "/": a relative root would depend on
// the working directory, and "/" would allow writes anywhere on disk.
func cleanRoots(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		r = filepath.Clean(r)
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("media.roots: %q is not an absolute path", raw)
		}
		if r == string(filepath.Separator) {
			return nil, fmt.Errorf("media.roots: %q is not allowed; name the media folder itself", raw)
		}
		if seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out, nil
}

// EnsureAPIKey generates a random API key if none is configured.
func EnsureAPIKey(cfg *Config) (generated bool, err error) {
	if !cfg.Auth.APIKey.IsEmpty() {
		return false, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return false, fmt.Errorf("generating API key: %w", err)
	}
	cfg.Auth.APIKey = Secret(hex.EncodeToString(b))
	return true, nil
}

// secretDecodeHook lets mapstructure convert plain strings into Secret.
func secretDecodeHook(from reflect.Type, to reflect.Type, data any) (any, error) {
	if to == reflect.TypeOf(Secret("")) && from.Kind() == reflect.String {
		return Secret(data.(string)), nil
	}
	return data, nil
}
