// Package version holds the application name and build metadata.
package version

import "runtime"

// AppName is the single source of truth for the application name. It is
// used for the binary name, config directory, env prefix, Pulse
// registration and log service label.
const AppName = "morse"

// DisplayName is the name shown to people (API title, UI, log banner).
const DisplayName = "Morse"

// These variables are set at build time via -ldflags.
var (
	Version   = "dev"
	BuildTime = "unknown"
)

// GoVersion returns the Go runtime version.
func GoVersion() string {
	return runtime.Version()
}
