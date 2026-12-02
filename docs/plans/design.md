# Morse — subtitle service for the Beacon stack (design)

## Context

The Beacon stack (Pulse, Pilot, Prism, Haul) has no subtitle handling beyond copying
sidecar files that arrive with a download. Morse is a new app, inspired by Bazarr,
that finds, scores, downloads and tracks subtitles. It registers with Pulse so
Pilot (TV) and Prism (movies) can discover it and ask it for subtitles.

Decisions already made:

| Topic | Decision |
|---|---|
| Name / port | **Morse**, port **8585**, env prefix `MORSE_`, module `github.com/beacon-stack/morse` |
| Model | **Hybrid**: an API that Pilot/Prism call on import, plus Morse's own "wanted" queue that retries later |
| File writes | **Morse writes** the subtitle beside the video (shares the `/data` mount) |
| v1 sources | OpenSubtitles.com, Podnapisi, SubDL, plus embedded-track detection (ffprobe) |

Decisions I am proposing (change any of them at review):

- **Language profiles live in Morse** for v1, not in Pulse. Moving them to Pulse (like quality profiles) is a later step and would need Pulse + SDK changes.
- **Service type `subtitle-manager`**, capability `supports_subtitles` (plus `content:tv`, `content:movies`). Callers find Morse with `sdk.DiscoverByCapability("supports_subtitles")`. Pulse does not validate type strings (`pulse/internal/core/registry/service.go`), so no Pulse change is needed to register.
- **Auth copies Pilot's hardened middleware**, not Haul's. Pilot is the only app with the session + API key + local-trust model and its regression suite.
- **SQLite + sqlc + goose**, same as Pulse/Pilot/Prism (Haul uses raw SQL; Morse has enough tables to want sqlc).

## How it fits

```
Pilot / Prism ──(import_complete)──► POST morse /api/v1/requests
      ▲   discover via Pulse                 │
      │   (supports_subtitles)               ▼
      │                               wanted queue ──► providers (OpenSubtitles,
   Pulse ◄── register + heartbeat ── Morse            Podnapisi, SubDL)
                                             │            │ score, pick best
                                             ▼            ▼
                                   ffprobe (embedded)   write  Movie.en.srt
                                                        beside the video in /data
```

## API contract (what other apps use)

All under `/api/v1`, `X-Api-Key` auth, Huma v2 so it is in OpenAPI at `/api/docs`.

| Endpoint | Purpose |
|---|---|
| `POST /requests` | "Make sure this file has subtitles." Idempotent upsert keyed on `file_path`. Body: `media_type` (`episode`/`movie`), `file_path`, `source {service, id}`, title, year, season, episode, `imdb_id`/`tmdb_id`/`tvdb_id`, `release_name`, `release_group`, optional `profile_id`. Returns 202 with the media item and per-language state. Triggers an immediate search; misses go to the wanted queue. |
| `GET /media?source=pilot&ids=…` / `GET /media/{id}` | Per-file subtitle status, for badges in Pilot/Prism. |
| `POST /media/moved` | `{old_path, new_path}` — Pilot/Prism renamed a file; Morse renames the sidecars. |
| `DELETE /media/{id}` | File removed; drop tracking (optionally delete sidecars). |
| `POST /search` | Interactive search: scored candidates, nothing downloaded. |
| `POST /download` | Download one chosen candidate for a media item. |
| `GET /wanted`, `POST /wanted/{id}/search` | The queue, and "search now". |
| `/language-profiles`, `/providers` (+ `/providers/{id}/test`), `/history`, `/blocklist`, `/settings`, `/system/*`, `/ws` | Management, matching the other apps' shapes. |

The `POST /requests` body is an inter-service contract (like Haul's `/api/v1/stalls`); it gets a contract test on both sides.

## Data model (goose migration `00001_initial.sql`)

UUID string IDs and RFC3339 UTC timestamps, per stack convention.

- `providers` — kind, name, enabled, priority, settings JSON (credentials), `throttled_until`, `last_error`
- `language_profiles` — name, `is_default`, items JSON (`language`, `forced`, `hearing_impaired`), `min_score`, upgrade settings
- `media_items` — media_type, source service + id, `file_path` UNIQUE, title/year/season/episode, external IDs, release name/group, file size + OpenSubtitles hash, `profile_id`, `embedded_languages` JSON, `last_probed_at`
- `subtitles` — media_item_id, language, forced, hi, path, origin (`downloaded` / `embedded` / `existing`), provider, provider subtitle id, score
- `wanted_items` — media_item_id + language (+forced/hi), state (`wanted` / `searching` / `failed` / `ignored`), attempts, `next_search_at`, `last_error`
- `history` — action, provider, language, score, detail
- `blocklist` — provider + provider subtitle id, per media item, reason
- `settings` — key/value

## Package layout (`/home/davidfif/dev/beacon/morse`, its own git repo)

Mirrors the standard Beacon layout. Files copied from a sibling are named so they are reused, not reinvented.

```
cmd/morse/main.go                 ← shape of haul/cmd/haul/main.go (config → log → key → db → bus → ws → pulse → router → shutdown)
internal/version/version.go       ← AppName = "morse" (haul pattern)
internal/config/                  ← haul/internal/config (Viper, Secret, EnsureAPIKey, *_PULSE_API_KEY_FILE); every key gets SetDefault + an env-binding test
internal/db/                      ← haul/internal/db/db.go pragmas + migrate.go; sqlc.yaml from pulse/sqlc.yaml
internal/events/, internal/api/ws/← haul's bus and hub
internal/api/middleware/          ← pilot's auth.go, trust.go, localaddr.go, loginlimit.go, password.go, security.go + their tests
internal/api/router.go, v1/       ← Huma + Chi; every route on `protected`; router_auth_test.go with a protectedEndpoints list
internal/pulse/integration.go     ← haul/internal/pulse/integration.go (NewWithRetry, ADVERTISE_HOST, ServiceAPIKey)
internal/safedialer/              ← pilot/internal/safedialer; strict Transport for all provider calls
internal/ratelimit/               ← pilot/internal/ratelimit
internal/core/
  provider/     Provider interface (Search, Download, Test) + registry + throttling on 429/quota
  scoring/      Bazarr-style score: hash match, then title/year/season/episode, release group, source, resolution, codec; min score per media type
  search/       orchestrator: providers in priority order, dedupe, blocklist filter, pick best
  subfile/      unzip, convert to UTF-8, atomic write as <video>.<lang>[.forced|.hi].srt; refuses paths outside MORSE_MEDIA_ROOTS
  mediaprobe/   ffprobe wrapper (approach from prism/internal/core/mediainfo/scanner.go) → embedded subtitle languages; also scans existing sidecars
  library/      media_items + subtitles CRUD, moved/deleted handling
  wanted/       queue + ticker worker with backoff (frequent at first, then weekly), started and stopped via context from main
  profile/, history/, blocklist/
plugins/providers/opensubtitles|podnapisi|subdl/
pkg/log                            ← imported from pulse/pkg/log, including its log routes
web/ui/                            ← React 19 + Vite + Tailwind v4; copy haul/web/ui/src/shared (Shell, PageHeader, Modal, LogViewer…) and theme.ts
docker/Dockerfile, docker-compose.yml, Makefile, .github/workflows, .goreleaser.yaml, CLAUDE.md, README.md  ← haul's, plus ffmpeg in the image
```

UI pages: Wanted (home), History, Providers, Language Profiles, Blocklist, Settings, System/Logs.

## Build order

Each phase ends in something runnable. Work happens on feature branches.

**Status:** phases 1 and 2 are built, and phase 3 except upgrades. Phase 4 onward is not started.

Phase 3 as built differs from the plan below in these ways:

- **Packages**: history and the blocklist live in `internal/core/library` with the media items they hang off, not in packages of their own.
- **No profile is created for you.** Until a language profile exists, videos are tracked but nothing is wanted, so a fresh install never writes into the library unasked.
- **`profile_id` NULL means "follow the default"**, resolved when used, so changing the default profile re-targets every video that has none of its own.
- **`POST /requests` only queues.** It returns 202 with each language as present or wanted; the worker does the search. Repeating a request does not reset a back-off.
- **Back-off**: 1 h, 3 h, 6 h, 12 h, 24 h, 3 days, then weekly. A search where no provider could be asked (errors, rate limits) is retried in 15 minutes and not counted.
- **Schema**: migration `00002` adds `codec` and `text_based` to `subtitles`, because image tracks (PGS) do not count towards a wanted language.
- **Blocklisting** a subtitle Morse downloaded removes that file and queues the language again.
- **Not built**: upgrades, ignoring a wanted item, an on-demand rescan.

Phase 2 as built differs from the plan below in these ways:

- **Providers**: Gestdown (key-less proxy over Addic7ed, TV only) was added and is verified against the live service. Podnapisi is built from subliminal's provider source and assumed response shapes; it is **unverified** because podnapisi.net was not reachable from the development machine. OpenSubtitles and SubDL (both need keys) are deferred.
- **Providers are built in**, not rows in the `providers` table yet. The table and CRUD arrive with the first provider that needs credentials.
- **Endpoints added**: `GET /api/v1/providers`, `POST /api/v1/search`, `POST /api/v1/download`, `GET /api/v1/media/subtitles`.
- **Scoring**: subliminal's weights, with one change: release details only count once title, season and episode already match. With the original rule a wrong episode from the right release group scored 91%, above the 90% threshold.
- **UI**: a manual Search page and a read-only Providers page were pulled forward from phase 4.

1. **Skeleton** — repo, config, DB, auth, `/health`, logging, Pulse registration, empty UI shell, Makefile/CI/Docker. *Done when Morse shows up in Pulse's Services page and heartbeats.*
2. **Provider engine** — provider interface, scoring, `subfile`, `mediaprobe`, OpenSubtitles first, then SubDL and Podnapisi; `POST /search` and `POST /download`. *Done when a curl call puts a correct `.en.srt` beside a real video.*
3. **Tracking** — media items, language profiles, `POST /requests`, wanted queue + worker, history, blocklist, moved/deleted endpoints.
4. **UI** — the pages above, WebSocket live updates.
5. **Pilot + Prism hooks** (separate PRs in those repos) — an `import_complete` subscriber modelled on `prism/internal/mediaservers/dispatcher.go` that discovers Morse through the existing `internal/pulse` integration and posts to `/requests`; rename/delete calls to `/media/moved` and `DELETE /media/{id}`. Pilot's event carries only `grab_id` + `content_path`, so its subscriber resolves the grab's episode files first.
6. **Later** — backfill of the existing library (Morse pulls series/movie files from Pilot/Prism), subtitle badges in Pilot/Prism, Morse tile on Pulse's dashboard (`pulse/internal/core/dashboard/aggregator.go` only knows two service types), language profiles in Pulse.

## Risks and things to check during the build

- **Paths**: Morse must see media at the same paths as Pilot/Prism (the shared `/data` mount). Path mapping is deferred; the compose file and README must say this.
- **Provider APIs**: OpenSubtitles needs an API key plus a user login and has a daily download quota; SubDL needs an API key; Podnapisi has no documented official API. Each provider's current API gets confirmed against its docs before its plugin is written; Podnapisi goes last and can slip without blocking v1.
- **SDK version**: Morse pins the same Pulse module version as the sibling apps (`v0.3.1-0.20260504190202-3c12cd16bb1e`). That version's `sdk.Service` already carries `api_key`, and a local run confirmed Pulse hands Morse's key to callers that discover it.
- **File safety**: the API takes file paths, so `subfile` only writes inside `MORSE_MEDIA_ROOTS` and never overwrites a subtitle it did not create, unless upgrading its own.
- **Repository**: the GitHub repo `beacon-stack/morse` does not exist yet; nothing has been pushed.
- **Shared UI components**: `web/ui/src/shared` is a plain copy of Pilot's vendored `beacon-stack/web-shared`. The siblings vendor it with `git subtree`; Morse should switch to that once it has a remote.
- **Pulse ignores `PULSE_AUTH_API_KEY`**: seen during the phase 1 test run (Pulse generated its own key instead). Its README documents the variable. Unrelated to Morse, but worth a fix in Pulse.

## Verification

- `make check` (golangci-lint + `go test ./...`) and `cd web/ui && npm run build && npm test`.
- Unit tests: scoring table tests, `subfile` (zip, encodings, path-escape rejection, atomic write), wanted backoff, config env binding (Haul's `TestLoadFromEnv_Critical` pattern), auth suite ported from Pilot with Morse's endpoint list.
- Providers tested against `httptest` fakes with recorded responses; no live calls in CI.
- End to end, locally: run Pulse (`:9696`) and Morse (`:8585`) with `MORSE_PULSE_URL` set → `GET pulse/api/v1/services/discover?capability=supports_subtitles` returns Morse → `POST /api/v1/requests` for a real video under a temp media root → subtitle file appears, `GET /media/{id}` shows it, history has a row. Repeat with no provider match and confirm a `wanted_items` row with a future `next_search_at`.
- Phase 5: import an episode in Pilot and a movie in Prism and watch the request arrive in Morse.
