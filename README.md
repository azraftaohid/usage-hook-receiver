# Usage Hook Receiver

A lightweight, pure-Go webhook receiver and SQLite ingestion service for the **Usage Hook** Android screen-time app (`me.azraftaohid.usagehook`).

It implements **Usage Hook Webhook Specification v1** with idempotent day-level snapshot merging, atomic `BEGIN IMMEDIATE` transactions, zero `3xx` redirects, and Grafana-ready SQLite views designed to be mounted read-only (`:ro`) into Grafana via `frser-sqlite-datasource`.

---

## Features

- **Pure Go & Zero CGO:** Single static binary backed by `modernc.org/sqlite` and Go's stdlib `net/http`.
- **Exact Routing, Zero Redirects:** Custom `http.Handler` dispatching directly on `r.URL.Path` (never issues `301`/`302`/`307`/`308` path-cleaning redirects).
- **Constant-Time API Key Auth:** Verifies `X-API-Key` using `crypto/subtle.ConstantTimeCompare`; fails fast on startup if `API_KEY` is empty; never logs secrets.
- **Full Webhook Spec v1 Compliance:**
  - Dedicated ISO-8601 offset timestamp parser supporting Java `OffsetDateTime.toString()` shortest-form output (optional `:SS`, optional `.1`–`.9` fractional seconds, `Z` or `±HH:MM`).
  - Forward-compatible JSON decoding (`schemaVersion == 1`, unknown additive fields ignored, trailing garbage rejected).
  - Validates `X-UsageHook-Delivery-Id == syncId` when present, deduplicates identical `syncId`s idempotently, handles `usage_hook.test` and empty `days: []` batches.
  - Enforces all Section 7.1 merge precedence rules atomically inside `BEGIN IMMEDIATE` transactions.
- **Grafana Read-Only Ready:** Defaults to `PRAGMA journal_mode = DELETE`, ensures `0755` directory and `0644` DB file permissions, and ships built-in views (`v_daily_usage`, `v_daily_app_usage`, `v_device_sync_status`).

---

## Quick Start (Docker Compose)

1. **Clone the repository and create `.env`:**

   ```bash
   git clone <your-repo-url> usage-hook-receiver
   cd usage-hook-receiver
   cp .env.example .env
   ```

2. **Generate a strong `API_KEY`** and set it in `.env`:

   ```bash
   openssl rand -hex 32
   ```

3. **Prepare the `./data` directory** so the non-root container user (defaults to UID/GID `65532:65532`, distroless `nonroot`, overridable via `PUID`/`PGID` in `.env` or `user:` in `docker-compose.yml`) can write to it while external containers (such as Grafana UID `472`) can read it:

   ```bash
   mkdir -p data
   sudo chown 65532:65532 data   # replace with your PUID:PGID if customized in .env
   chmod 0755 data
   ```

4. **Ensure the external `monitoring` Docker network exists** (if not already created by your monitoring stack):

   ```bash
   docker network create monitoring
   ```

5. **Build and start the service:**

   ```bash
   docker compose up -d --build
   ```

6. **Verify health:**

   ```bash
   docker compose ps
   docker exec usage-hook-receiver /app/receiver -healthcheck && echo "healthy"
   ```

---

## Environment Variables

| Variable | Required | Default | Description |
| :--- | :--- | :--- | :--- |
| `API_KEY` | **Yes** | — | Shared secret validated against the `X-API-Key` header. Service exits immediately on startup if unset or blank. |
| `LISTEN_ADDR` | No | `:8080` | TCP address for the HTTP server. |
| `WEBHOOK_PATH` | No | `/webhook` | Exact POST endpoint path. Must start with `/` and must not be `/health`. |
| `DB_PATH` | No | `/data/usage-hook.db` | Path to the SQLite database file. |
| `MAX_BODY_BYTES` | No | `2097152` (2 MiB) | Maximum request body size in bytes; larger payloads receive `413`. |
| `SQLITE_JOURNAL_MODE` | No | `DELETE` | SQLite journal mode (`DELETE`, `TRUNCATE`, or `WAL`). Keep `DELETE` (default) when mounting `./data` read-only into Grafana. |
| `LOG_LEVEL` | No | `info` | Structured JSON log level (`debug`, `info`, `warn`, `error`). |
| `PUID` / `PGID` | No | `65532` | Optional Docker Compose UID/GID (`user: "${PUID:-65532}:${PGID:-65532}"`). Must match a user/group with write access to `./data`. |

### Container Hardening & Resource Limits

`docker-compose.yml` enables the following runtime restrictions out of the box:
- **`user` (`${PUID:-65532}:${PGID:-65532}`):** Runs as an arbitrary non-root numeric UID/GID without needing an `/etc/passwd` entry (binary is static `CGO_ENABLED=0` and `/app/receiver` is world-executable). Set `PUID`/`PGID` in `.env` to match your host service account if preferred; keep `./data` world-readable (`0755`) so Grafana can mount it `:ro`.
- **`read_only: true`:** Mounts the container root filesystem read-only; only the `/data` bind mount is writable, and SQLite runs with `PRAGMA temp_store = MEMORY` so no writable `/tmp` is required.
- **`cap_drop: [ALL]` & `security_opt: [no-new-privileges:true]`:** Drops all Linux capabilities (the HTTP server binds unprivileged port `8080`) and blocks privilege escalation.
- **`deploy.resources.limits` (`cpus`, `memory`):** Caps CPU and RAM usage (enforced natively by Docker Compose v2). Go 1.26 automatically aligns `GOMAXPROCS` to container CPU quotas; tune `cpus`/`memory` in `docker-compose.yml` if you raise `MAX_BODY_BYTES` substantially.

---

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

### Configure in the Usage Hook Android App
- **URL:** `https://your-domain.example/webhook` (the final URL — no redirects!)
- **Custom Header:** Name `X-API-Key`, Value `<your API_KEY>`
- Tap **Test** to verify connectivity (`usage_hook.test`), then **Sync Now** or **Backfill**.

---

## Reverse Proxy Warning (No 3xx Redirects!)

The Usage Hook Android client explicitly sets `followRedirects = false` and `followSslRedirects = false`, treating **any `3xx` response as a permanent failure** so custom headers like `X-API-Key` are never leaked across redirects.

When placing Nginx, Caddy, Traefik, or Cloudflare in front of `usage-hook-receiver`:
1. Configure the Android app with the **exact final scheme (`https://`) and exact path** (e.g., `/webhook`, with no missing/extra trailing slash).
2. Ensure your proxy does **not** issue `301`/`302`/`307`/`308` redirects (for example, avoid trailing-slash rewrite rules or `http -> https` redirects on the URL configured in the app).
3. Ensure proxy body size limits allow at least `2m` (e.g. `client_max_body_size 2m;` in Nginx).
4. If your reverse proxy runs on the **host** rather than on the `monitoring` Docker network, uncomment the `127.0.0.1:8080:8080` port mapping in `docker-compose.yml` and proxy to `127.0.0.1:8080`.

Example Caddy snippet:
```caddyfile
usage.example.com {
    reverse_proxy /webhook usage-hook-receiver:8080
}
```

Example Nginx location snippet:
```nginx
location = /webhook {
    client_max_body_size 2m;
    proxy_pass http://usage-hook-receiver:8080/webhook;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

---

## Grafana Setup & Dashboard Import

Because `usage-hook-receiver` defaults to `SQLITE_JOURNAL_MODE=DELETE` and maintains `0755` directory / `0644` file permissions, an existing Grafana container running as non-root UID `472` can safely mount the database directory read-only (`:ro`) and see committed updates immediately without WAL `-shm` file write errors.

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
    networks:
      - monitoring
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

The dashboard includes:
- **Variables:** `Device` (multi-select + All) and `Apps Filter` (`Launchable apps only` vs. `All packages`).
- **Overview Stat Row:** Total App Foreground, Daily Avg Foreground, Daily Avg Screen-On (`events` days only), Daily Avg Unlocks (`events` days only), Tracked Days, and Latest Sync Age.
- **Daily Usage Trends:** Daily Screen Time (App Foreground vs. Screen-On) and Daily Unlocks & Screen-Ons (`events` days).
- **Application Breakdown:** Top Apps bar gauge, detailed sortable per-app table, and a stacked Top 8 Apps Daily Trend chart.
- **Sync & Device Health:** Device Status (`v_device_sync_status`) and Recent Webhook Deliveries (`sync_deliveries`).

### Built-In SQLite Views

If you also want to build custom panels, three Grafana-friendly views are maintained automatically:
- `v_daily_usage` — Daily totals joined with current `device_label`, exposing `time_sec`, `screen_on_min`/`screen_on_hours`, `app_foreground_min`/`app_foreground_hours`, and `NULL` for `screen_on_ms`, `screen_on_min`, `screen_on_hours`, `screen_on_count`, and `unlock_count` on `daily_stats` fallback days.
- `v_daily_app_usage` — Per-app daily usage joined with `devices` and `daily_usage`, exposing `time_sec`, `is_launchable`, `foreground_min`/`foreground_hours`, and `NULL`-safe `launch_count`.
- `v_device_sync_status` — Latest delivery metadata, latest `usage_hook.sync` metadata (`last_usage_sync_*`, unaffected by `usage_hook.test` pings), device info, `tracked_days`, `finalized_days`, `earliest_date`, `latest_date`, and `total_deliveries` per device.

---

## Development & Testing

```bash
go test -race -v ./...
go vet ./...
go build -o receiver ./cmd/receiver
```
