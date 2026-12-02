# ── Frontend build stage ──────────────────────────────────────────────────────
FROM node:22-alpine AS frontend

WORKDIR /app

# Copy the package files first so the dependency layer caches until they change.
COPY web/ui/package.json web/ui/package-lock.json ./web/ui/
RUN cd web/ui && npm ci

COPY web/ui/ ./web/ui/
RUN cd web/ui && npm run build
# Output lands in /app/web/static/

# ── Go build stage ───────────────────────────────────────────────────────────
FROM golang:1.25-alpine AS builder

ARG VERSION=dev
ARG BUILD_TIME=unknown

WORKDIR /app

# Download dependencies first so the layer caches until go.mod/go.sum change.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Replace web/static/ with the freshly built frontend.
COPY --from=frontend /app/web/static/ ./web/static/

# No cgo dependencies (modernc.org/sqlite is pure Go), so the binary is static.
RUN CGO_ENABLED=0 GOOS=linux go build \
      -ldflags "-X github.com/beacon-stack/morse/internal/version.Version=${VERSION} \
                -X github.com/beacon-stack/morse/internal/version.BuildTime=${BUILD_TIME} \
                -s -w" \
      -o /morse ./cmd/morse

# ── Final stage ───────────────────────────────────────────────────────────────
FROM alpine:3.21

# ca-certificates: outbound HTTPS to subtitle providers.
# tzdata: correct local times in the UI.
# ffmpeg: provides ffprobe, used to detect subtitle tracks inside video files.
RUN apk add --no-cache ca-certificates tzdata ffmpeg && \
    adduser -D -u 1000 morse

COPY --from=builder /morse /usr/local/bin/morse

# Beacon-stack-shaped defaults: the published image expects to land in a
# compose with a service named `pulse`. For standalone use, override these
# in the container's `environment:` block (see docker/docker-compose.yml).
ENV MORSE_DATABASE_PATH=/config/morse.db \
    MORSE_PULSE_URL=http://pulse:9696 \
    MORSE_MEDIA_ROOTS=/data \
    MORSE_LOG_LEVEL=info \
    TZ=UTC

# /config holds the database and settings; /data is the media library.
VOLUME ["/config"]

EXPOSE 8585

USER morse

ENTRYPOINT ["/usr/local/bin/morse"]
