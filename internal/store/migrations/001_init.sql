-- Usage Hook Receiver initial schema (v1)

CREATE TABLE IF NOT EXISTS devices (
    device_id      TEXT PRIMARY KEY,
    device_label   TEXT NOT NULL,
    android_sdk    INTEGER NOT NULL CHECK (android_sdk >= 29),
    app_version    TEXT NOT NULL,
    first_seen_ms  INTEGER NOT NULL,
    last_seen_ms   INTEGER NOT NULL,
    last_sync_id   TEXT NOT NULL,
    last_event     TEXT NOT NULL CHECK (last_event IN ('usage_hook.sync', 'usage_hook.test')),
    last_trigger   TEXT NOT NULL CHECK (last_trigger IN ('AUTO', 'MANUAL', 'BACKFILL', 'TEST')),
    last_timezone  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS daily_usage (
    device_id                TEXT NOT NULL REFERENCES devices(device_id) ON DELETE CASCADE,
    date                     TEXT NOT NULL,
    timezone                 TEXT NOT NULL,
    window_start             TEXT NOT NULL,
    window_start_epoch_ms    INTEGER NOT NULL,
    window_end               TEXT NOT NULL,
    window_end_epoch_ms      INTEGER NOT NULL,
    is_final                 INTEGER NOT NULL CHECK (is_final IN (0, 1)),
    data_source              TEXT NOT NULL CHECK (data_source IN ('events', 'daily_stats')),
    total_screen_on_ms       INTEGER NOT NULL CHECK (total_screen_on_ms >= 0),
    total_app_foreground_ms  INTEGER NOT NULL CHECK (total_app_foreground_ms >= 0),
    screen_on_count          INTEGER NOT NULL CHECK (screen_on_count >= 0),
    unlock_count             INTEGER NOT NULL CHECK (unlock_count >= 0),
    last_sync_id             TEXT NOT NULL,
    last_trigger             TEXT NOT NULL CHECK (last_trigger IN ('AUTO', 'MANUAL', 'BACKFILL')),
    sent_at                  TEXT NOT NULL,
    sent_epoch_ms            INTEGER NOT NULL,
    received_epoch_ms        INTEGER NOT NULL,
    PRIMARY KEY (device_id, date)
);

CREATE TABLE IF NOT EXISTS daily_app_usage (
    device_id          TEXT NOT NULL,
    date               TEXT NOT NULL,
    package_name       TEXT NOT NULL,
    app_name           TEXT NOT NULL,
    foreground_ms      INTEGER NOT NULL CHECK (foreground_ms >= 0),
    launch_count       INTEGER NOT NULL CHECK (launch_count >= 0),
    last_used_at       TEXT NOT NULL,
    last_used_epoch_ms INTEGER NOT NULL,
    is_launchable      INTEGER NOT NULL CHECK (is_launchable IN (0, 1)),
    PRIMARY KEY (device_id, date, package_name),
    FOREIGN KEY (device_id, date) REFERENCES daily_usage(device_id, date) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS sync_deliveries (
    sync_id            TEXT PRIMARY KEY,
    device_id          TEXT NOT NULL REFERENCES devices(device_id) ON DELETE CASCADE,
    event              TEXT NOT NULL CHECK (event IN ('usage_hook.sync', 'usage_hook.test')),
    trigger            TEXT NOT NULL CHECK (trigger IN ('AUTO', 'MANUAL', 'BACKFILL', 'TEST')),
    schema_version     INTEGER NOT NULL,
    timezone           TEXT NOT NULL DEFAULT '',
    sent_at            TEXT NOT NULL,
    sent_epoch_ms      INTEGER NOT NULL,
    received_epoch_ms  INTEGER NOT NULL,
    days_count         INTEGER NOT NULL DEFAULT 0 CHECK (days_count >= 0),
    days_applied       INTEGER NOT NULL DEFAULT 0 CHECK (days_applied >= 0),
    days_skipped       INTEGER NOT NULL DEFAULT 0 CHECK (days_skipped >= 0)
);

-- Indexes for date/time range and per-app queries
CREATE INDEX IF NOT EXISTS idx_daily_usage_date
    ON daily_usage (date, device_id);

CREATE INDEX IF NOT EXISTS idx_daily_usage_window_start
    ON daily_usage (window_start_epoch_ms, device_id);

CREATE INDEX IF NOT EXISTS idx_daily_usage_device_window_start
    ON daily_usage (device_id, window_start_epoch_ms);

CREATE INDEX IF NOT EXISTS idx_daily_app_usage_date_fg
    ON daily_app_usage (date, foreground_ms DESC);

CREATE INDEX IF NOT EXISTS idx_daily_app_usage_device_pkg_date
    ON daily_app_usage (device_id, package_name, date);

CREATE INDEX IF NOT EXISTS idx_daily_app_usage_pkg_date
    ON daily_app_usage (package_name, date);

CREATE INDEX IF NOT EXISTS idx_daily_app_usage_launchable
    ON daily_app_usage (device_id, is_launchable, date);

CREATE INDEX IF NOT EXISTS idx_sync_deliveries_device_received
    ON sync_deliveries (device_id, received_epoch_ms DESC);

CREATE INDEX IF NOT EXISTS idx_sync_deliveries_device_event_received
    ON sync_deliveries (device_id, event, received_epoch_ms DESC);

CREATE INDEX IF NOT EXISTS idx_sync_deliveries_received
    ON sync_deliveries (received_epoch_ms DESC);

-- Grafana-friendly views

CREATE VIEW IF NOT EXISTS v_daily_usage AS
SELECT
    du.device_id,
    d.device_label,
    du.date,
    du.timezone,
    du.window_start,
    du.window_start_epoch_ms,
    du.window_end,
    du.window_end_epoch_ms,
    CAST(du.window_start_epoch_ms / 1000 AS INTEGER) AS time_sec,
    du.is_final,
    du.data_source,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE du.total_screen_on_ms END AS screen_on_ms,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE ROUND(du.total_screen_on_ms / 60000.0, 2) END AS screen_on_min,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE ROUND(du.total_screen_on_ms / 3600000.0, 3) END AS screen_on_hours,
    du.total_app_foreground_ms AS app_foreground_ms,
    ROUND(du.total_app_foreground_ms / 60000.0, 2) AS app_foreground_min,
    ROUND(du.total_app_foreground_ms / 3600000.0, 3) AS app_foreground_hours,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE du.screen_on_count END AS screen_on_count,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE du.unlock_count END AS unlock_count,
    du.last_sync_id,
    du.last_trigger,
    du.sent_at,
    du.sent_epoch_ms,
    du.received_epoch_ms
FROM daily_usage du
JOIN devices d ON d.device_id = du.device_id;

CREATE VIEW IF NOT EXISTS v_daily_app_usage AS
SELECT
    dau.device_id,
    d.device_label,
    dau.date,
    du.timezone,
    du.window_start_epoch_ms,
    CAST(du.window_start_epoch_ms / 1000 AS INTEGER) AS time_sec,
    du.is_final,
    du.data_source,
    dau.package_name,
    dau.app_name,
    dau.is_launchable,
    dau.foreground_ms,
    ROUND(dau.foreground_ms / 60000.0, 2) AS foreground_min,
    ROUND(dau.foreground_ms / 3600000.0, 3) AS foreground_hours,
    CASE WHEN du.data_source = 'daily_stats' THEN NULL ELSE dau.launch_count END AS launch_count,
    dau.last_used_at,
    dau.last_used_epoch_ms
FROM daily_app_usage dau
JOIN daily_usage du ON du.device_id = dau.device_id AND du.date = dau.date
JOIN devices d ON d.device_id = dau.device_id;

CREATE VIEW IF NOT EXISTS v_device_sync_status AS
SELECT
    d.device_id,
    d.device_label,
    d.android_sdk,
    d.app_version,
    d.last_timezone,
    d.first_seen_ms,
    d.last_seen_ms,
    CAST(d.last_seen_ms / 1000 AS INTEGER) AS last_seen_sec,
    d.last_sync_id,
    d.last_event,
    d.last_trigger,
    sd.sent_at AS last_sent_at,
    sd.sent_epoch_ms AS last_sent_epoch_ms,
    sd.received_epoch_ms AS last_received_epoch_ms,
    CAST(sd.received_epoch_ms / 1000 AS INTEGER) AS last_received_sec,
    COALESCE(sd.days_count, 0) AS last_days_count,
    COALESCE(sd.days_applied, 0) AS last_days_applied,
    COALESCE(sd.days_skipped, 0) AS last_days_skipped,
    COALESCE(u.tracked_days, 0) AS tracked_days,
    COALESCE(u.finalized_days, 0) AS finalized_days,
    u.earliest_date,
    u.latest_date,
    COALESCE(dc.total_deliveries, 0) AS total_deliveries,
    lus.sync_id AS last_usage_sync_id,
    lus.trigger AS last_usage_sync_trigger,
    lus.sent_at AS last_usage_sync_sent_at,
    lus.received_epoch_ms AS last_usage_sync_received_ms,
    CAST(lus.received_epoch_ms / 1000 AS INTEGER) AS last_usage_sync_received_sec
FROM devices d
LEFT JOIN sync_deliveries sd ON sd.sync_id = d.last_sync_id
LEFT JOIN (
    SELECT
        device_id,
        COUNT(*) AS tracked_days,
        SUM(CASE WHEN is_final = 1 THEN 1 ELSE 0 END) AS finalized_days,
        MIN(date) AS earliest_date,
        MAX(date) AS latest_date
    FROM daily_usage
    GROUP BY device_id
) u ON u.device_id = d.device_id
LEFT JOIN (
    SELECT
        device_id,
        COUNT(*) AS total_deliveries
    FROM sync_deliveries
    GROUP BY device_id
) dc ON dc.device_id = d.device_id
LEFT JOIN (
    SELECT
        device_id,
        sync_id,
        trigger,
        sent_at,
        received_epoch_ms
    FROM (
        SELECT
            device_id,
            sync_id,
            trigger,
            sent_at,
            received_epoch_ms,
            ROW_NUMBER() OVER (
                PARTITION BY device_id
                ORDER BY received_epoch_ms DESC, rowid DESC
            ) AS rn
        FROM sync_deliveries
        WHERE event = 'usage_hook.sync'
    )
    WHERE rn = 1
) lus ON lus.device_id = d.device_id;
