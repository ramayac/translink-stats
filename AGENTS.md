# AGENTS.md — `translink-stats`

## Purpose

`translink-stats` is a small Go HTTP service that polls TransLink's GTFS-RT V3 Protobuf feed and exposes a flat `/departures` JSON endpoint for the Homepage `customapi` widget.

Keep this repository simple:
- Minimal dependencies (`gtfs-realtime-bindings` and `protobuf` only).
- Static `CGO_ENABLED=0` binary packaged in a `FROM scratch` Docker image.
- No database, no UI, and no blocking upstream API calls inside HTTP handlers.

## Architecture

- `translink.go` — `STOPS` parser, GTFS-RT Protobuf HTTP client with API key redaction, departure extraction, sorting, and time formatting.
- `main.go` — `.env` loader, 12-factor configuration, `sync.RWMutex` JSON cache, background poller goroutine, graceful shutdown, and `GET /departures` + `GET /health` HTTP server.
- `translink_test.go` — Unit tests for `STOPS` parsing, departure extraction, sorting, time formatting, config loading, Protobuf HTTP client, and HTTP handlers.

## GTFS-RT Rules

- Poll `https://gtfsapi.translink.ca/v3/gtfsrealtime?apikey=<TRANSLINK_API_KEY>` in the background only; HTTP requests read from the in-memory cache.
- Never log `TRANSLINK_API_KEY` or raw URLs containing the API key.
- Prefer `StopTimeUpdate.Departure.Time`, fall back to `StopTimeUpdate.Arrival.Time` when departure is `0`, and ignore timestamps `<= now`, `SKIPPED` stops, and `CANCELED` trips.
- Format the next two sorted departures per stop as `"Now"` (`<= 0` min), `"<N> min"`, or `"--"` when unavailable.

## Configuration (`.env` / Environment Variables)

- `TRANSLINK_API_KEY` (required) — TransLink GTFS-RT V3 API key. Never hardcode or log this value.
- `STOPS` (required) — Comma-separated `friendly_name:stop_id` pairs.
- `POLL_INTERVAL` (optional, default `30s`) — Positive Go duration string.
- `CACHE_TTL` (optional, default `2m`) — Positive Go duration string; cached departures expire to `"--"` once older than `CACHE_TTL`.
- `PORT` (optional, default `8080`) — HTTP listen port.

## Governance & CI

- `.github/CODEOWNERS` assigns `@ramayac` as owner of all files.
- `.github/workflows/ci.yml` runs `Test & Lint`, `Go Vulnerability Check`, and `Security Scan (gosec + Trivy)` (matching the `default-branch` ruleset baseline).
- `.github/workflows/docker-publish.yml` builds and pushes `linux/amd64` and `linux/arm64` images to `ghcr.io/ramayac/translink-stats:latest` on pushes to `main`.
- `.github/workflows/release.yml` + `.goreleaser.yaml` publish versioned binary archives, `checksums.txt`, and multi-arch Docker images on `v*` tags.

## Commands

- Run tests: `go test -v ./...`
- Vet code: `go vet ./...`
- Build static binary: `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o translink-stats .`
- Build Docker image: `docker build -t translink-stats:local .`
