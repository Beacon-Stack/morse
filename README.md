# Morse

Subtitles for the Beacon media stack.

**Morse** finds and downloads subtitles for the videos that
[Pilot](https://github.com/beacon-stack/pilot) (TV) and
[Prism](https://github.com/beacon-stack/prism) (movies) manage, and saves
them next to each video. It registers with
[Pulse](https://github.com/beacon-stack/pulse) so the other apps can find
it without any manual wiring. It is inspired by Bazarr.

> **Status: early development.** Morse can search for a subtitle and save
> it beside a video, on request (from the Search page or the API). It does
> not yet do this on its own: tracking videos, language profiles and the
> "wanted" queue are next. See [docs/plans/design.md](docs/plans/design.md).

## What works now

- **Search and download**: scored results from every provider, best match
  first; the chosen subtitle is converted to UTF-8 and saved as
  `<video name>.<language>.srt` beside the video
- **Providers that need no account**:
  - **Gestdown** (Addic7ed's catalogue): TV episodes only
  - **Podnapisi.NET**: TV episodes and movies. *Unverified*: its API is
    undocumented and it has only been tested against assumed responses,
    not the live site
- **Existing subtitles**: lists the subtitle tracks inside a video (via
  ffprobe) and the subtitle files beside it
- Registers with Pulse as a `subtitle-manager` with the `supports_subtitles`
  capability
- REST API under `/api/v1/` with OpenAPI docs at `/api/docs`
- Login and API key authentication (the same model as Pilot)
- Web UI: Search, Providers, System, Security and Logs pages

## TODO

Where things stand and what is left, in build order. The full design is in
[docs/plans/design.md](docs/plans/design.md).

**Done**

- [x] Phase 1: service skeleton, auth, Pulse registration, UI shell, CI and Docker image
- [x] Phase 2: provider engine (search, scoring, download, file writing), Gestdown and Podnapisi, manual Search page

**Next: phase 3, tracking and the wanted queue**

- [ ] Install `sqlc` and add queries for the existing schema (`make generate`)
- [ ] Language profiles: CRUD API, one default profile, match thresholds (90% episodes, 70% movies)
- [ ] `POST /api/v1/requests`: "make sure this file has subtitles" for Pilot and Prism to call; idempotent on the file path
- [ ] Track each video: record downloaded, existing and embedded subtitles so a language is not fetched twice
- [ ] Wanted queue with a background worker: search now, retry with back-off when nothing is found
- [ ] Automatic pick: download the best result above the profile's threshold
- [ ] Upgrades: replace a subtitle Morse downloaded when a better match appears
- [ ] History and blocklist APIs
- [ ] `POST /api/v1/media/moved` and `DELETE /api/v1/media/{id}` so renames and deletions keep subtitles in step
- [ ] Only overwrite subtitles Morse itself wrote (needs the tracking above)

**Phase 4: UI**

- [ ] Wanted, History and Blocklist pages (placeholders today)
- [ ] Language Profiles page
- [ ] Live updates over the WebSocket
- [ ] Search page: pick the video from the library instead of pasting a file path
- [ ] Check every page in a browser; so far the UI has only been through automated tests

**Phase 5: Pilot and Prism**

- [ ] Pilot: after an import, look Morse up in Pulse (`supports_subtitles`) and call `POST /requests` for each episode file
- [ ] Prism: the same for movies
- [ ] Both: tell Morse when a file is renamed or deleted
- [ ] Contract tests on both sides for the `/requests` body

**Providers**

- [ ] **Verify Podnapisi against the live site.** It has only run against hand-written sample responses; record a real response as the test fixture and fix whatever differs
- [ ] OpenSubtitles.com (needs an API key and login; daily download quota)
- [ ] SubDL (needs an API key)
- [ ] Store provider settings and credentials in the `providers` table, with a Providers page to edit and test them
- [ ] A no-key source for movies that is verified (today only the unverified Podnapisi covers movies)

**Housekeeping**

- [ ] Vendor `web/ui/src/shared` with `git subtree` from `beacon-stack/web-shared`, as the sibling apps do; it is a plain copy today
- [ ] Check that `ghcr.io/beacon-stack/morse` is public; a new package can default to private
- [ ] Pulse: show Morse on the dashboard (it only knows media managers and download clients)
- [ ] Pulse: `PULSE_AUTH_API_KEY` is ignored (Pulse generates its own key); its README documents the variable
- [ ] Later: backfill subtitles for the existing library, subtitle badges in Pilot and Prism, language profiles managed in Pulse

## API in brief

```bash
# Search (nothing is downloaded)
curl -X POST http://localhost:8585/api/v1/search -H 'Content-Type: application/json' -d '{
  "media_type": "episode", "title": "Breaking Bad", "tvdb_id": "81189",
  "season": 1, "episode": 1, "languages": ["en"],
  "file_path": "/data/tv/Breaking Bad/Season 01/Breaking.Bad.S01E01.1080p.BluRay.x264-CtrlHD.mkv"
}'

# Save one result beside the video
curl -X POST http://localhost:8585/api/v1/download -H 'Content-Type: application/json' -d '{
  "file_path": "/data/tv/Breaking Bad/Season 01/Breaking.Bad.S01E01.1080p.BluRay.x264-CtrlHD.mkv",
  "provider": "gestdown", "subtitle_id": "<id from the search>", "language": "en"
}'
```

Morse only reads videos and writes subtitles inside `MORSE_MEDIA_ROOTS`.
An existing subtitle file is never replaced unless the request says
`"overwrite": true`.

## Getting started

### Docker

Morse needs the same media folder as Pilot and Prism, mounted at the same
path, because it writes each subtitle next to its video.

Set the two host paths in [`docker/docker-compose.yml`](docker/docker-compose.yml), then:

```bash
docker compose -f docker/docker-compose.yml up -d
```

The web UI is at `http://<this-host>:8585`.

To connect Morse to Pulse, set `MORSE_PULSE_URL` and `MORSE_PULSE_API_KEY`
(Pulse → Settings → System), plus `ADVERTISE_HOST` so the other apps can reach Morse.

### Build from source

Requires Go 1.25+ and Node.js 22+.

```bash
make web      # build the web UI
make build    # compile bin/morse with the UI embedded
./bin/morse
```

## Configuration

Morse runs with no configuration. Settings come from `config.yaml` (see
[`config.example.yaml`](config.example.yaml)) or environment variables.

| Variable | Default | Description |
|---|---|---|
| `MORSE_SERVER_HOST` | `0.0.0.0` | Bind address |
| `MORSE_SERVER_PORT` | `8585` | HTTP port |
| `MORSE_DATABASE_PATH` | `/config/morse.db` | SQLite database file |
| `MORSE_MEDIA_ROOTS` | `/data` | Folders Morse may write subtitles into, comma-separated |
| `MORSE_MEDIA_FFPROBE_PATH` | search `$PATH` | ffprobe binary, used to detect embedded subtitle tracks |
| `MORSE_AUTH_API_KEY` | generated | API key for scripts and other apps |
| `MORSE_AUTH_REQUIRED` | `disabled_for_local` | `enabled` makes every address log in |
| `MORSE_PULSE_URL` | none | Pulse address, e.g. `http://192.168.1.10:9696` |
| `MORSE_PULSE_API_KEY` | none | Pulse's API key |
| `MORSE_PULSE_API_KEY_FILE` | none | File holding Pulse's API key (Docker secrets) |
| `ADVERTISE_HOST` | hostname | Address other apps use to reach Morse |
| `MORSE_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `MORSE_LOG_FORMAT` | `json` | `json` or `text` |

Morse looks for `config.yaml` in `/config`, `~/.config/morse`, `/etc/morse`
and the working directory, in that order.

### Who can open Morse

By default, browsers on your own network open the UI without logging in,
and anyone else needs a username and password, which you set in
Settings → Security. Scripts and other apps send the API key as the
`X-Api-Key` header.

## How other apps find Morse

```go
services, _ := pulseClient.DiscoverByCapability(ctx, "supports_subtitles")
// services[0].APIURL is Morse's address; services[0].APIKey is its API key.
```

## Privacy

Morse makes outbound connections only to the subtitle providers you
configure and to Pulse. No telemetry, analytics or update checks. The web UI
loads its fonts from Google Fonts, as the other Beacon apps do.

## Development

```bash
make check    # lint, Go tests, frontend typecheck and tests
make dev      # hot reload with air
cd web/ui && npm run dev   # Vite dev server, proxies /api to :8585
```

## License

MIT
