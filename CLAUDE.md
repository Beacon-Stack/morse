# Morse — Claude Code Rules

Morse is the Beacon stack's subtitle service (inspired by Bazarr). It
registers with Pulse so Pilot (TV) and Prism (movies) can discover it, and
it writes subtitle files next to the videos in the shared `/data` library.

The design and build order are in `docs/plans/design.md`. Phases 1 (the
skeleton), 2 (provider engine: search, scoring, download, file writing) and
most of 3 (language profiles, tracking, the wanted queue, history,
blocklist) are done. Upgrades, the UI for phase 3 and the Pilot/Prism hooks
are not.

## Layout

Standard Beacon Go app layout:

- `cmd/morse/main.go` — entry point
- `internal/api/` — Chi + Huma v2 router, `middleware/` (auth), `v1/` handlers, `ws/` hub
- `internal/config/` — Viper config (`MORSE_*` env vars)
- `internal/db/` — SQLite open + goose migrations (`migrations/`), sqlc queries (`queries/sqlite/`)
- `internal/pulse/` — Pulse registration (background `Manager`)
- `internal/events/` — in-process event bus
- `internal/safedialer/` — SSRF-safe HTTP transports
- `internal/appmetrics/` — Morse's own figures for `/metrics`
- `internal/core/` — the subtitle engine:
  - `provider/` — the `Provider` interface and the shared HTTP `Client` (rate limit, size caps, back-off)
  - `search/` — asks every provider, scores and sorts
  - `scoring/` — match weights; `release/` — release-name parsing; `language/` — language codes
  - `subfile/` — path checks, unzip, UTF-8 conversion, atomic write
  - `mediaprobe/` — ffprobe (embedded tracks) and sidecar files
  - `profile/` — language profiles (one is the default)
  - `library/` — tracked videos, their subtitles, wanted rows, history, blocklist
  - `wanted/` — the queue worker: search, automatic pick, back-off
- `plugins/providers/` — one package per subtitle site
- `web/ui/` — React 19 + Vite + Tailwind v4 source; `web/static/` is the build output (not committed)

The app name is the constant in `internal/version/version.go`. Port: 8585.

## Development

```bash
make build          # bin/morse (run `make web` first to embed the UI)
make web            # build the frontend into web/static
make test           # go test ./...
make check          # lint + Go tests + frontend typecheck + frontend tests
make generate       # sqlc generate (needs sqlc installed)
```

After changing a migration or a file in `internal/db/queries/sqlite/`, run
`make generate` and commit `internal/db/generated/` with it.

## Conventions

- Always work on a feature branch, never directly on `main`.
- Run `make check` before every push.
- IDs are UUID strings; timestamps are RFC3339 UTC strings; languages are
  lower-case codes (`en`, `pt-br`).
- `internal/db/generated/` is sqlc output — never edit it by hand.
- `web/ui/src/shared/` is a copy of the Beacon shared components
  (`beacon-stack/web-shared`). Do not edit it here; fix upstream.

## Regression guard: API authentication

The auth middleware is ported from Pilot, where `Sec-Fetch-Site:
same-origin` was once treated as a credential and leaked the API key.
**Run `make test` before touching:**

- `internal/api/middleware/auth.go`, `trust.go`, `localaddr.go`
- `internal/api/router.go` — every `/api` route goes on `protected` (or the
  huma API mounted on it), never on `r`. The only unauthenticated routes are
  `/health`, `/api/v1/auth/{status,login,logout}` and the static SPA.
  `/metrics` is outside `/api` but goes on `protected` too.
- `internal/api/ws/hub.go` — has no auth of its own; relies on the router.
- `web/ui/src/lib/auth.ts`

Suite: `internal/api/router_auth_test.go` (drives the real router) and the
tests in `internal/api/middleware/`. When you add a protected surface
(endpoint, hook, stream), add it to `protectedEndpoints` in
`router_auth_test.go`. If a test fails, fix the code, not the test.

## Regression guard: config from environment

Viper's `AutomaticEnv` silently ignores an env var whose key has neither a
`SetDefault` nor a `BindEnv` in `internal/config/load.go`. When you add a
setting, add it to `Load` **and** to `TestLoadFromEnv_Critical`.

## Regression guard: file paths from the API

Requests carry file paths, and Morse writes files. Every path from a
request goes through `subfile.ResolveVideo` before anything else touches
it, including before a provider is contacted. **Run `make test` before
touching `internal/core/subfile/` or the path handling in
`internal/api/v1/subtitles.go`.**

- `TestResolveVideo_RejectsEscapes` — `..`, symlinked files and folders,
  relative paths, sibling folders sharing the root's prefix.
- `TestDownload_RefusesPathsOutsideMediaFolders` — the same through the
  real router; also checks no provider download is spent on a refused path.
- `TestSave_DoesNotOverwriteUnlessAsked` — an existing subtitle is the
  person's file until the request says `overwrite`.
- Provider subtitle IDs go into provider URLs, so they must pass
  `provider.ValidID` (`TestDownload_RejectsUnsafeIDs`).
- `TestRequests_RefusePathsOutsideMediaFolders` — the same refusals for
  `POST /requests` and `POST /media/moved`.
- Paths read back from the database are not trusted either: a video path
  goes through `ResolveVideo` again before a search or a write, and a
  subtitle path through `subfile.ResolveSubtitle` before it is renamed or
  removed (`TestResolveSubtitle_RejectsEscapes`). `subfile.FormerVideo`
  results are lookup keys only; never open them.

## Regression guard: Morse does not replace or remove other people's files

The wanted queue writes subtitles without being asked, so these hold
whatever else changes. **Run `make test` before touching
`internal/core/wanted/` or `internal/core/library/`.**

- The queue always saves with `Overwrite: false`
  (`TestPass_NeverOverwritesAnExistingSubtitle`).
- Nothing under the profile's threshold is downloaded
  (`TestPass_BelowThresholdIsNotDownloaded`).
- A move never lands on an existing file (`TestMove_NeverReplaces`,
  `TestMoved_RenamesSubtitlesAndNeverReplaces`).
- Only `origin = downloaded` files are ever deleted
  (`TestDelete_OnlyRemovesFilesMorseWrote`).

## Regression guard: provider passwords

OpenSubtitles needs a person's account, and Morse stores the password as
entered (`internal/core/accounts`; the package comment says why). What
protects it:

- No endpoint returns it and no error or log line carries it:
  `TestProviderAccount_EnterTestAndForget`,
  `TestErrorsDoNotCarryThePassword`, `TestStored_UnreadableSettingsDoNotLeak`.
- The database file is mode 600 (`TestOpen_RestrictsFileMode`).
- An account is saved only after the provider accepts it, and refused
  credentials are not sent again
  (`TestSet_SavesOnlyAnAccountTheProviderAccepts`,
  `TestLogin_BadCredentialsAreNotSentAgain`).
- The password and token go to the API host only, never with the request
  for the subtitle file (`TestDownload`).

## Metrics

`GET /metrics` serves Prometheus figures, behind the same auth as the API:
a local scraper needs nothing, any other (or any at all when
`auth.required` is `enabled`) sends the `X-Api-Key` header.

- `beacon_*`, `go_*`, `process_*` are the same in every Beacon app and come
  from `pulse/pkg/metrics`; change them there.
- State read at scrape time (videos, wanted queue, providers) is in
  `internal/appmetrics`. Its answers are cached ten seconds; keep the
  queries to plain counts, because they hold the one database connection.
- Things counted as they happen are in the `metrics.go` (or `Instrument`
  method) of the package that does them: `provider`, `search`, `wanted`,
  `mediaprobe`, `events`, `ws`, `pulse`. They do nothing until `main.go`
  calls `Instrument`, so tests can leave it out.

Rules for a new figure:

- Name it `morse_*`: `_total` for counters, `_seconds` for durations,
  `_timestamp_seconds` for Unix times.
- A label's values are a small fixed set: a state, an outcome, a provider's
  name. Never a title, path, URL, error text or anything a
  request sent; map those to a known word (`source="other"`) or leave them
  out.
- Never a password, API key, username or address
  (`TestMetrics_State` checks).
- Build a provider's HTTP client with `calls.Client(<Name>)` in `main.go`,
  or its requests are not counted.
- A count of a table whose rows can be deleted is a gauge, not a counter.

## Database access

SQLite runs on one connection (`internal/db/db.go`). Inside a transaction,
use only the transaction's queries (`q.WithTx`); a call on the plain handle
waits forever for the connection the transaction holds. Read what the
transaction needs (profile, disk state, ffprobe) before it begins. See the
package comment of `internal/core/library`.

## Adding a provider

1. Confirm the site's API against its documentation or a recorded real
   response, and save that response under `testdata/`. Say so in the package
   comment if you could not (see `plugins/providers/podnapisi`).
2. Build it on `provider.NewClient`; never use `http.DefaultClient`. The
   default client refuses private addresses, so tests inject `srv.Client()`.
3. Validate every ID with `provider.ValidID` before it enters a URL.
4. Register it in `cmd/morse/main.go`. Order there is the tie-break order.

## Scoring

Weights and the reasoning are in the package comment of
`internal/core/scoring`. `TestMaxAndThresholdAnchors` and
`TestWrongEpisodeNeverBeatsRightEpisode` pin the two properties everything
else relies on: the right video clears the default thresholds on identity
alone, and release details can never rescue the wrong episode.

## Contracts with other services

- **Pulse registration** (`internal/pulse/integration.go`): service type
  `subtitle-manager`, capability `supports_subtitles`. Pilot and Prism find
  Morse by that capability, so changing either string breaks discovery.
  `TestNew_RegistersAsSubtitleService` pins the payload.
- **File safety**: Morse only writes inside `media.roots`. Any code that
  takes a file path from an API request must check it against the roots.
