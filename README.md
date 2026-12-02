# Morse

Subtitles for the Beacon media stack.

**Morse** finds and downloads subtitles for the videos that
[Pilot](https://github.com/beacon-stack/pilot) (TV) and
[Prism](https://github.com/beacon-stack/prism) (movies) manage, and saves
them next to each video. It registers with
[Pulse](https://github.com/beacon-stack/pulse) so the other apps can find
it without any manual wiring. It is inspired by Bazarr.

> **Status: early development.** The service skeleton works today: it
> starts, registers with Pulse, serves its API and a web UI shell. Searching
> for and downloading subtitles is not built yet. See
> [docs/plans/design.md](docs/plans/design.md) for the design and build order.

## What works now

- Registers with Pulse as a `subtitle-manager` with the `supports_subtitles`
  capability, and sends heartbeats
- REST API under `/api/v1/` with OpenAPI docs at `/api/docs`
- Login and API key authentication (the same model as Pilot)
- Web UI shell with System, Security and Logs pages
- SQLite database with the full schema for providers, language profiles,
  tracked videos, the wanted queue, history and the blocklist

## Planned

- Providers: OpenSubtitles.com, SubDL, Podnapisi
- Detection of subtitle tracks already inside a video (ffprobe)
- Language profiles, match scoring and upgrades
- A "wanted" queue that keeps looking when nothing is found at first
- Pilot and Prism asking Morse for subtitles after every import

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
