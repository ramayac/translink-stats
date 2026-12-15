# translink-stats

Small Go service that polls TransLink's GTFS-RT V3 Protobuf feed and exposes `/departures` as flat JSON for [Homepage](https://gethomepage.dev/).

## Configuration

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `TRANSLINK_API_KEY` | Yes | — | TransLink GTFS-RT V3 API key. |
| `STOPS` | Yes | — | Comma-separated `friendly_name:stop_id` pairs (for example, `bus_stop_a:11111,train_station_a:22222`). |
| `POLL_INTERVAL` | No | `30s` | Background poll interval (Go duration format). |
| `CACHE_TTL` | No | `2m` | Max age of cached departures before resetting to `--` on errors/expiry. |
| `PORT` | No | `8080` | HTTP listen port. |

## Finding GTFS `stop_id` Values

The GTFS-RT feed uses the internal `stop_id` column from TransLink's static GTFS `stops.txt`. This value is often different from the 5-digit `stop_code` printed on bus stop signs.

Download TransLink's static GTFS archive and search `stops.txt`:

```bash
curl -fsSL -o google_transit.zip https://gtfs-static.translink.ca/gtfs/google_transit.zip
unzip -p google_transit.zip stops.txt | head -n 1
# Search by 5-digit stop_code or station name:
unzip -p google_transit.zip stops.txt | grep -i "Waterfront"
```

Use the first column (`stop_id`) in your `STOPS` environment variable.

## Docker Compose

Copy `.env.example` to `.env`, set `TRANSLINK_API_KEY` and `STOPS`, and start the container:

```bash
cp .env.example .env
docker compose up -d
```

[`docker-compose.yml`](docker-compose.yml):

```yaml
services:
  translink-stats:
    image: ghcr.io/ramayac/translink-stats:latest
    container_name: translink-stats
    restart: unless-stopped
    env_file:
      - .env
    ports:
      - "8080:8080"
    read_only: true
    security_opt:
      - no-new-privileges:true
    mem_limit: 16m
```

## Homepage Widget (`services.yaml`)

```yaml
- Commute:
    - TransLink:
        icon: mdi-bus-clock
        href: https://www.translink.ca/next-bus
        description: Next Departures
        widget:
          type: customapi
          url: http://translink-stats:8080/departures
          refreshInterval: 30000
          display: list
          mappings:
            - field: bus_stop_a
              label: Bus Stop A (Next)
              format: text
            - field: bus_stop_a_2
              label: Bus Stop A (2nd)
              format: text
            - field: train_station_a
              label: Train Station A (Next)
              format: text
            - field: train_station_b
              label: Train Station B (Next)
              format: text
```

Use `http://translink-stats:8080/departures` when both containers share a Docker network, or `http://<NAS_IP>:8080/departures` across hosts.

## Endpoints

- `GET /departures` — Latest cached departures as flat JSON:
  ```json
  {
    "bus_stop_a": "Now",
    "bus_stop_a_2": "12 min",
    "train_station_a": "4 min",
    "train_station_a_2": "9 min",
    "train_station_b": "--",
    "train_station_b_2": "--",
    "updated_at": "2026-12-10T23:45:00Z",
    "status": "ok"
  }
  ```
- `GET /health` — Returns `{"status":"ok"}`.
