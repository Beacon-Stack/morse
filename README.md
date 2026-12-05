# Morse

Subtitles for the Beacon media stack.

**Morse** finds and downloads subtitles for the videos that
[Pilot](https://github.com/beacon-stack/pilot) (TV) and
[Prism](https://github.com/beacon-stack/prism) (movies) manage, and saves
them next to each video. It registers with
[Pulse](https://github.com/beacon-stack/pulse) so the other apps can find
it without any manual wiring. It is inspired by Bazarr.

> **Status: early development.** Morse can be asked through its API to keep
> a video subtitled: it tracks the file, downloads the languages its
> language profile wants and keeps retrying the ones it cannot find yet.
> Pilot and Prism ask it after each import. These features have no pages
> in the web UI yet. See [docs/plans/design.md](docs/plans/design.md).

## What works now

- **Search and download**: scored results from every provider, best match
  first; the chosen subtitle is converted to UTF-8 and saved as
  `<video name>.<language>.srt` beside the video
- **Providers that need no account**:
  - **Gestdown** (Addic7ed's catalogue): TV episodes only
  - **Podnapisi.NET**: TV episodes and movies. *Unverified*: its API is
    undocumented and it has only been tested against assumed responses,
    not the live site
- **OpenSubtitles.com**: TV episodes and movies, with your own (free)
  OpenSubtitles account; see [OpenSubtitles](#opensubtitles). Built from
  its published API description; not yet run against the live service
- **Language profiles**: which languages a video should have, and how
  good a match must be before it is downloaded automatically (90% for
  episodes, 70% for movies by default). Nothing is downloaded automatically
  until you create one
- **Tracking and the wanted queue**: `POST /api/v1/requests` tracks a
  video; a background worker searches for each missing language, downloads
  the best match above the threshold and otherwise retries after 1 hour,
  then 3, 6, 12, 24 hours, 3 days, then weekly
- **History and blocklist**: a log of what was downloaded, and "never pick
  this subtitle again" (which removes it and searches for another)
- **Renames and deletions**: `POST /api/v1/media/moved` renames a video's
  subtitles with it; `DELETE /api/v1/media/{id}` stops tracking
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

- [x] Phase 3 (most of it): sqlc queries, language profiles, `POST /requests`, tracking of downloaded, existing and embedded subtitles, wanted queue with back-off, automatic pick, history, blocklist, `POST /media/moved`, `DELETE /media/{id}`

**Left in phase 3**

- [ ] Upgrades: replace a subtitle Morse downloaded when a better match appears. The profile fields (`upgrade_allowed`, `upgrade_days`) are stored but unused. This is the only place Morse will overwrite a file without being asked, and it must only ever be one Morse wrote
- [ ] Ignore a wanted item ("stop looking for this one"); the `ignored` state exists but nothing sets it
- [ ] Rescan one video or the whole library on request; today a video is re-read when it is requested again, moved, or due for a search
- [ ] Check embedded-track detection against real video files; the tests cover ffprobe's output format, not a real file end to end

**Phase 4: UI**

- [ ] Wanted, History and Blocklist pages (placeholders today)
- [ ] Language Profiles page
- [ ] Live updates over the WebSocket
- [ ] Search page: pick the video from the library instead of pasting a file path
- [ ] Check every page in a browser; so far the UI has only been through automated tests

**Phase 5: Pilot and Prism**

- [x] Pilot: after an import, look Morse up in Pulse (`supports_subtitles`) and call `POST /requests` for each episode file
- [x] Prism: the same for movies
- [x] Both: tell Morse when a file is renamed or deleted
- [ ] Contract tests on both sides for the `/requests` body (Morse's side is `TestRequests_EndToEnd`)

**Providers**

- [ ] **Verify Podnapisi against the live site.** It has only run against hand-written sample responses; record a real response as the test fixture and fix whatever differs
- [x] OpenSubtitles.com (account entered through the API; waits out the daily download quota)
- [ ] Run OpenSubtitles against the live service and register Morse's built-in API key (until then set `MORSE_OPENSUBTITLES_API_KEY`)
- [ ] SubDL (needs an API key)
- [x] Store provider accounts in the `providers` table, with API endpoints to enter, test and remove them
- [ ] A Providers page to enter and test accounts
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

# Keep a video subtitled: create a language profile once...
curl -X POST http://localhost:8585/api/v1/language-profiles -H 'Content-Type: application/json' -d '{
  "name": "English", "items": [{"language": "en"}]
}'

# ...then ask for each file. Safe to repeat; the search runs in the background.
curl -X POST http://localhost:8585/api/v1/requests -H 'Content-Type: application/json' -d '{
  "media_type": "episode", "title": "Breaking Bad", "tvdb_id": "81189",
  "season": 1, "episode": 1, "source": {"service": "pilot", "id": "1234"},
  "file_path": "/data/tv/Breaking Bad/Season 01/Breaking.Bad.S01E01.1080p.BluRay.x264-CtrlHD.mkv"
}'

# What is still missing, and why
curl http://localhost:8585/api/v1/wanted
```

Also: `GET /media` (filter with `?source=pilot&ids=1,2`), `GET /media/{id}`,
`POST /media/moved`, `DELETE /media/{id}`, `POST /wanted/{id}/search`,
`GET /history`, `GET|POST /blocklist`, `DELETE /blocklist/{id}`. The full
reference is at `/api/docs`.

Morse only reads videos and writes subtitles inside `MORSE_MEDIA_ROOTS`.
An existing subtitle file is never replaced unless a request to
`/download` says `"overwrite": true`; the wanted queue never replaces one.

How the queue decides:

- A language counts as present when the video has a subtitle file or a
  text track in it. A regional variant covers the plain language (`pt-BR`
  for `pt`). Image tracks (PGS, VobSub) and files with no language in
  their name do not count.
- Forced subtitles are tracked separately from full ones.
- `hearing_impaired` in a profile is a preference: such subtitles rank
  higher, and any subtitle in the language still counts.
- A video with no profile of its own follows the default profile, including
  when the default changes.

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
| `MORSE_OPENSUBTITLES_API_KEY` | built in | Application key for OpenSubtitles.com, replacing the one built into Morse |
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

## OpenSubtitles

OpenSubtitles.com needs an account, and every download counts against
that account's daily quota (a free account allows a small number a day;
their site has the current figure). Create one at opensubtitles.com, then
give Morse the username and password:

```bash
curl -X PUT http://localhost:8585/api/v1/providers/opensubtitles/account \
  -H 'Content-Type: application/json' \
  -d '{"username":"you","password":"your-password"}'
```

Morse signs in first and saves the account only if OpenSubtitles accepts
it. `GET /api/v1/providers` shows whether the provider is ready;
`POST /api/v1/providers/opensubtitles/account/test` signs in again;
`DELETE /api/v1/providers/opensubtitles/account` forgets the account.

When the day's quota is used up, Morse stops asking OpenSubtitles until
the time it says the quota resets. Videos still missing a subtitle stay in
the wanted queue and are picked up after that.

**How the password is kept.** Morse has to send your password to
OpenSubtitles, so it is stored as entered, in Morse's database. The
database file is readable only by the user Morse runs as (mode 600), and
no API endpoint or log line returns the password: only the username comes
back. Use a password you use nowhere else. The application API key is a
different thing: it names Morse, not you, and is not a secret.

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
