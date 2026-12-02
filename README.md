# Usage Hook Receiver

A lightweight, webhook receiver and SQLite ingestion service for the [Usage Hook](github.com/azraftaohid/usage-hook-android) Android screen-time app written in [Go](https://go.dev). It comes with a ready-made [Grafana dashboard](grafana/dashboard.json).

## Screenshots

<p align="center">
  <img src="docs/screenshots/grafana-dashboard.png" alt="Grafana Dashboard" width="750" />
</p>

## Quick Start (Docker Compose)

1. **Clone the repository and create `.env`:**

   ```bash
   git clone https://github.com/azraftaohid/usage-hook-receiver usage-hook-receiver
   cd usage-hook-receiver
   cp .env.example .env
   ```

2. **Generate secret key:**

   ```bash
   openssl rand -hex 32
   ```

Set it in `.env` as `API_KEY`.

1. **Prepare the `./data` directory**

   ```bash
   mkdir -p data
   sudo chown 65532:65532 data   # replace with your PUID:PGID if customized in .env
   chmod 0755 data
   ```

If you changed `PUID`/`PGID` in `.env`, use those values instead of `65532`.

1. **Build and start the service:**

   ```bash
   docker compose up -d --build
   ```

2. **Verify health:**

   ```bash
   docker compose ps
   docker exec usage-hook-receiver /app/receiver -healthcheck && echo "healthy"
   ```

## Connect the Android app

In Usage Hook, add a webhook with:

- **URL:** `https://your-domain.example/webhook`
- **Custom header:** `X-API-Key` = your `API_KEY`

Tap **Test** to confirm it connects, then **Sync Now** or **Backfill**.

## Environment Variables

| Variable | Required | Default | Description |
| :--- | :--- | :--- | :--- |
| `API_KEY` | **Yes** | — | Secret the app sends in `X-API-Key`. The service won't start without it. |
| `LISTEN_ADDR` | No | `:8080` | Address the server listens on. |
| `WEBHOOK_PATH` | No | `/webhook` | URL path the app posts to. Must start with `/` and can't be `/health`. |
| `DB_PATH` | No | `/data/usage-hook.db` | Path to the SQLite database file. |
| `MAX_BODY_BYTES` | No | `2097152` (2 MiB) | Maximum request body size in bytes; larger payloads receive `413`. |
| `SQLITE_JOURNAL_MODE` | No | `DELETE` | Leave as is if Grafana will read the database. |
| `LOG_LEVEL` | No | `info` | `debug`, `info`, `warn` or `error`. |
| `PUID` / `PGID` | No | `65532` | User and group the container runs as. They need write access to `./data`. |

The container is locked down by default (non-root, read-only filesystem, no extra privileges, CPU and memory limits). If you raise `MAX_BODY_BYTES` a lot, adjust the limits in `docker-compose.yml`.

## HTTP Endpoints

### `GET /health`

- Unauthenticated readiness probe.
- Pings SQLite (`SELECT 1`).
- Returns `200 {"status":"ok"}` when ready, or `503 {"error":"database unavailable"}`.

### `POST /webhook` (or configured `WEBHOOK_PATH`)

- Requires header `X-API-Key: <API_KEY>` (`401` on missing/invalid key).
- Requires `Content-Type: application/json` with optional parameters such as `; charset=utf-8` (`415` otherwise).
- Returns `405` for non-`POST` methods, `413` if body exceeds `MAX_BODY_BYTES`, `400` on schema/validation errors, `404` on any unmatched path.
- Never returns `3xx` redirects.

## Reverse Proxy

By default the service listens only on `127.0.0.1:8080`, so you'll want a proxy (Caddy, Nginx, Traefik, etc.) to expose it over HTTPS.

**The app treats any redirect as a failure.** So:

- Enter the exact final URL in the app: `https://` and the exact path, with no missing or extra trailing slash.
- Don't redirect HTTP to HTTPS or rewrite trailing slashes on that URL.
- Allow request bodies of at least 2 MB.
- If your proxy runs in Docker, put it on the same Docker network and point it to `usage-hook-receiver:8080`.

**Caddy**

```caddyfile
usage.example.com {
    reverse_proxy /webhook 127.0.0.1:8080
}
```

**Nginx**

```nginx
location = /webhook {
    client_max_body_size 2m;
    proxy_pass http://127.0.0.1:8080/webhook;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

## Grafana Setup & Dashboard Import

Because `usage-hook-receiver` defaults to `SQLITE_JOURNAL_MODE=DELETE` and maintains `0755` directory / `0644` file permissions, an existing Grafana container running as non-root UID can safely mount the database directory read-only (`:ro`) and see committed updates immediately without WAL `-shm` file write errors.

### 1. Mount `./data` Read-Only (`:ro`) into Grafana

Add the read-only bind mount and `frser-sqlite-datasource` plugin to your existing Grafana service (adjust the host path to match your `usage-hook-receiver/data` directory):

```yaml
services:
  grafana:
    image: grafana/grafana:latest
    environment:
      - GF_INSTALL_PLUGINS=frser-sqlite-datasource
    volumes:
      - /path/to/usage-hook-receiver/data:/var/lib/grafana/usage-hook:ro
```

Restart Grafana (`docker compose up -d grafana`) so the plugin installs and the volume is mounted.

### 2. Configure the `frser-sqlite-datasource` Data Source

In Grafana, go to **Connections → Data sources → Add data source → SQLite** (`frser-sqlite-datasource`):

- **Name:** `Usage Hook SQLite` (or any name you prefer)
- **Path:** `/var/lib/grafana/usage-hook/usage-hook.db`
- **Path Options:** `mode=ro&_pragma=busy_timeout(5000)`
  - Sets a 5-second SQLite busy timeout so concurrent Grafana reads during `DELETE`-mode commits wait cleanly instead of failing with `SQLITE_BUSY` (`database is locked`). Use `_pragma=busy_timeout(5000)` for modern `modernc.org/sqlite`-based `frser-sqlite-datasource` v3+ builds (or `_busy_timeout=5000` on older builds).
  - **Important:** Do **not** set `immutable=1`, or SQLite will cache the initial file snapshot and miss newly synced days.
- Click **Save & test** — you should see a green confirmation.

### 3. Import `grafana/dashboard.json`

1. In Grafana, open **Dashboards → New → Import**.
2. Click **Upload dashboard JSON file** and select `grafana/dashboard.json` from this repository (or paste its contents).
3. When prompted for **Usage Hook SQLite**, select the `frser-sqlite-datasource` data source you created in Step 2.
4. Click **Import**.

## Development & Testing

```bash
go test -race -v ./...
go vet ./...
go build -o receiver ./cmd/receiver
```
