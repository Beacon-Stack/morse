// Package api builds Morse's HTTP router.
package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/beacon-stack/pulse/pkg/metrics"

	"github.com/beacon-stack/morse/internal/api/middleware"
	v1 "github.com/beacon-stack/morse/internal/api/v1"
	"github.com/beacon-stack/morse/internal/api/ws"
	"github.com/beacon-stack/morse/internal/config"
	"github.com/beacon-stack/morse/internal/pulse"
	"github.com/beacon-stack/morse/internal/version"
)

// RouterConfig holds everything the router needs.
type RouterConfig struct {
	Auth         config.Secret
	AuthSettings middleware.AuthSettings
	AuthNetwork  middleware.NetworkTrust
	Logger       *slog.Logger
	StartTime    time.Time
	DBPath       string
	ConfigFile   string
	MediaRoots   []string
	FFprobePath  string
	WSHub        *ws.Hub
	// PulseStatus reports the Pulse connection for /system/status. Nil
	// when running standalone.
	PulseStatus func() pulse.Status
	// LogSystem + DockerLogs come from pulse/pkg/log. When LogSystem is
	// non-nil, /api/v1/system/{logs,log-level} are registered.
	LogSystem  *beaconlog.System
	DockerLogs *beaconlog.DockerLogsReader
	// Subtitles holds the provider search and file-writing services.
	// Nil registers no subtitle endpoints (some tests).
	Subtitles *v1.SubtitleDeps
	// Tracking holds language profiles, tracked media and the wanted
	// queue. Nil registers none of those endpoints (some tests).
	Tracking *v1.TrackingDeps
	// Metrics is what GET /metrics serves. Nil leaves the route out.
	Metrics *metrics.Registry
	// Static serves the embedded web UI for every path no API route
	// matches. Nil serves no UI (tests).
	Static http.Handler
}

// NewRouter builds and returns the application HTTP handler.
//
// Every /api route except the three auth routes below must be registered
// on `protected` (or on the huma API, which is mounted on it), never on
// `r`. router_auth_test.go drives this router and fails when a route is
// reachable without credentials.
func NewRouter(cfg RouterConfig) http.Handler {
	r := chi.NewRouter()

	// Global middleware, applied to every request including /health.
	r.Use(chimiddleware.RequestID)
	r.Use(middleware.SecurityHeaders)
	r.Use(middleware.MaxRequestBodySize(1 << 20)) // 1 MiB
	r.Use(beaconlog.RequestLogger(cfg.Logger, beaconlog.RequestOptions{}))
	// Outside Recovery, so the 500 a panic becomes is counted.
	r.Use(cfg.Metrics.Middleware)
	r.Use(middleware.Recovery(cfg.Logger))

	// Unauthenticated health check for container probes and Pulse.
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	// Browser login/logout/status: the only unauthenticated /api routes.
	auth := middleware.NewAuth(cfg.Auth.Value(), cfg.AuthSettings)
	auth.SetNetworkTrust(cfg.AuthNetwork)
	r.Get("/api/v1/auth/status", auth.StatusHandler())
	r.Post("/api/v1/auth/login", auth.LoginHandler())
	r.Post("/api/v1/auth/logout", auth.LogoutHandler())

	// Everything on `protected` (including the huma API and its docs)
	// requires an X-Api-Key header, a session cookie, or (by default) a
	// request from a local address. Auth is attached per route rather
	// than by path prefix so nothing can route around it.
	protected := r.With(auth.Middleware)

	// Metrics for Prometheus. On `protected` like the API: the figures
	// describe the library and what Morse is doing. A scraper on the local
	// network gets in as any local caller does; one elsewhere, or any at
	// all when auth.required is "enabled", sends the X-Api-Key header.
	if cfg.Metrics != nil {
		protected.Method(http.MethodGet, "/metrics", cfg.Metrics.Handler())
	}

	// WebSocket endpoint: registered directly on chi so the upgrade
	// bypasses the huma JSON stack. The hub does no auth of its own.
	if cfg.WSHub != nil {
		protected.Get("/api/v1/ws", cfg.WSHub.ServeHTTP)
	}

	humaConfig := huma.DefaultConfig(version.DisplayName+" API", version.Version)
	humaConfig.DocsPath = "/api/docs"
	humaConfig.OpenAPIPath = "/api/openapi"
	humaConfig.SchemasPath = "/api/schemas"
	humaConfig.Info.Description = version.DisplayName + " subtitle service API. " +
		"Requests from local addresses need no credentials unless auth.required is \"enabled\". " +
		"Browsers elsewhere log in with POST /api/v1/auth/login; other clients send X-Api-Key."

	humaAPI := humachi.New(protected, humaConfig)

	// Register the X-Api-Key security scheme for the docs UI.
	oapi := humaAPI.OpenAPI()
	if oapi.Components == nil {
		oapi.Components = &huma.Components{}
	}
	if oapi.Components.SecuritySchemes == nil {
		oapi.Components.SecuritySchemes = map[string]*huma.SecurityScheme{}
	}
	oapi.Components.SecuritySchemes["ApiKeyAuth"] = &huma.SecurityScheme{
		Type: "apiKey",
		In:   "header",
		Name: "X-Api-Key",
	}
	oapi.Security = []map[string][]string{{"ApiKeyAuth": {}}}

	v1.RegisterAuthSettingsRoutes(humaAPI, auth, cfg.ConfigFile)
	v1.RegisterSystemRoutes(humaAPI, v1.SystemInfo{
		StartTime:   cfg.StartTime,
		DBPath:      cfg.DBPath,
		ConfigFile:  cfg.ConfigFile,
		APIKey:      cfg.Auth.Value(),
		MediaRoots:  cfg.MediaRoots,
		FFprobePath: cfg.FFprobePath,
		PulseStatus: cfg.PulseStatus,
	})

	if cfg.Subtitles != nil {
		v1.RegisterSubtitleRoutes(humaAPI, *cfg.Subtitles)
	}

	if cfg.Tracking != nil {
		v1.RegisterTrackingRoutes(humaAPI, *cfg.Tracking)
	}

	if cfg.LogSystem != nil {
		beaconlog.RegisterRoutesWithDocker(humaAPI, cfg.LogSystem, cfg.DockerLogs)
	}

	// Unknown /api paths are a JSON 404, not the SPA's index.html, so a
	// mistyped endpoint fails loudly for API clients. Registered on
	// `protected` so a client without credentials gets 401 for every /api
	// path and cannot probe which routes exist.
	protected.HandleFunc("/api/*", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":404,"title":"Not Found"}`))
	})

	// The embedded React SPA: must come after all API routes.
	if cfg.Static != nil {
		r.Handle("/*", cfg.Static)
	}

	return r
}
