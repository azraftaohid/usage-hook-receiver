package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/azraftaohid/usage-hook-receiver/internal/payload"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// IngestResult summarizes the outcome of persisting a webhook delivery.
type IngestResult struct {
	Duplicate   bool
	DaysApplied int
	DaysSkipped int
}

// Store encapsulates SQLite persistence for Usage Hook webhook snapshots.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open initializes the SQLite database at dbPath with the requested journal mode,
// applies embedded schema migrations, and ensures 0755 (newly created dirs) / 0644 (DB file)
// permissions when permitted for external read-only readers (such as Grafana).
func Open(ctx context.Context, dbPath string, journalMode string) (*Store, error) {
	journalMode = strings.ToUpper(strings.TrimSpace(journalMode))
	switch journalMode {
	case "DELETE", "TRUNCATE", "WAL":
	default:
		return nil, fmt.Errorf("unsupported SQLite journal mode: %q", journalMode)
	}

	filePath, isFileDB := parseDBFilePath(dbPath)
	if isFileDB {
		if err := ensureDBDir(filepath.Dir(filePath)); err != nil {
			return nil, err
		}
	}

	syncMode := "FULL"
	if journalMode == "WAL" {
		syncMode = "NORMAL"
	}
	dsn := buildSQLiteDSN(dbPath, journalMode, syncMode, isFileDB)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}

	// Single writer/reader connection keeps access serialized and prevents
	// SQLITE_BUSY contention inside the receiver process. Per-connection PRAGMAs
	// are attached via DSN _pragma parameters so recreated connections inherit them.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	s := &Store{
		db:  db,
		now: time.Now,
	}

	if err := s.configureJournalMode(ctx, journalMode, isFileDB); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := s.applyMigrations(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}

	if isFileDB {
		if err := os.Chmod(filePath, 0o644); err != nil && !errors.Is(err, os.ErrPermission) {
			_ = db.Close()
			return nil, fmt.Errorf("chmod database file %q: %w", filePath, err)
		}
	}

	return s, nil
}

// Close closes the underlying SQLite database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// DB exposes the underlying *sql.DB (primarily useful for read-only verification in tests).
func (s *Store) DB() *sql.DB {
	return s.db
}

// Ping verifies database connectivity.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return err
	}
	return nil
}

func (s *Store) configureJournalMode(ctx context.Context, journalMode string, isFileDB bool) error {
	var appliedMode string
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf("PRAGMA journal_mode = %s", journalMode)).Scan(&appliedMode); err != nil {
		return fmt.Errorf("set journal_mode=%s: %w", journalMode, err)
	}
	if isFileDB && !strings.EqualFold(appliedMode, journalMode) {
		return fmt.Errorf("requested journal_mode %s, SQLite reported %s", journalMode, appliedMode)
	}
	return nil
}

type migration struct {
	version int
	name    string
	sql     string
}

func (s *Store) applyMigrations(ctx context.Context) error {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	var migs []migration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(entry.Name(), "_", 2)
		if len(parts) < 2 {
			return fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		ver, err := strconv.Atoi(parts[0])
		if err != nil || ver <= 0 {
			return fmt.Errorf("invalid migration version in %q", entry.Name())
		}
		rawSQL, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migs = append(migs, migration{
			version: ver,
			name:    entry.Name(),
			sql:     string(rawSQL),
		})
	}

	sort.Slice(migs, func(i, j int) bool {
		return migs[i].version < migs[j].version
	})

	return s.withImmediateTx(ctx, func(conn *sql.Conn) error {
		const createMigTable = `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version    INTEGER PRIMARY KEY,
				name       TEXT NOT NULL,
				applied_at INTEGER NOT NULL
			);`
		if _, err := conn.ExecContext(ctx, createMigTable); err != nil {
			return fmt.Errorf("create schema_migrations table: %w", err)
		}

		for _, m := range migs {
			var existing int
			err := conn.QueryRowContext(ctx, "SELECT version FROM schema_migrations WHERE version = ?", m.version).Scan(&existing)
			if err == nil {
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("check migration %d: %w", m.version, err)
			}

			if _, err := conn.ExecContext(ctx, m.sql); err != nil {
				return fmt.Errorf("apply migration %s: %w", m.name, err)
			}
			if _, err := conn.ExecContext(
				ctx,
				"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
				m.version, m.name, s.now().UnixMilli(),
			); err != nil {
				return fmt.Errorf("record migration %s: %w", m.name, err)
			}
		}
		return nil
	})
}

// IngestTest handles usage_hook.test deliveries inside an atomic BEGIN IMMEDIATE
// transaction: deduplicates syncId, upserts device metadata, records sync_deliveries,
// and never modifies daily_usage or daily_app_usage.
func (s *Store) IngestTest(ctx context.Context, env *payload.Envelope) (IngestResult, error) {
	var res IngestResult
	receivedMs := s.now().UnixMilli()

	err := s.withImmediateTx(ctx, func(conn *sql.Conn) error {
		dup, err := deliveryExists(ctx, conn, env.SyncID)
		if err != nil {
			return err
		}
		if dup {
			res.Duplicate = true
			return nil
		}

		if err := upsertDevice(ctx, conn, env, receivedMs); err != nil {
			return err
		}

		if err := insertDelivery(ctx, conn, env, receivedMs, 0, 0, 0); err != nil {
			return err
		}
		return nil
	})
	return res, err
}

// IngestSync handles usage_hook.sync deliveries inside a single atomic BEGIN IMMEDIATE
// transaction enforcing duplicate syncId deduplication and all Section 7.1 merge rules.
func (s *Store) IngestSync(ctx context.Context, env *payload.Envelope) (IngestResult, error) {
	var res IngestResult
	receivedMs := s.now().UnixMilli()

	err := s.withImmediateTx(ctx, func(conn *sql.Conn) error {
		dup, err := deliveryExists(ctx, conn, env.SyncID)
		if err != nil {
			return err
		}
		if dup {
			res.Duplicate = true
			return nil
		}

		if err := upsertDevice(ctx, conn, env, receivedMs); err != nil {
			return err
		}

		for _, day := range env.Days {
			applied, err := mergeDay(ctx, conn, env, day, receivedMs)
			if err != nil {
				return err
			}
			if applied {
				res.DaysApplied++
			} else {
				res.DaysSkipped++
			}
		}

		if err := insertDelivery(ctx, conn, env, receivedMs, len(env.Days), res.DaysApplied, res.DaysSkipped); err != nil {
			return err
		}
		return nil
	})
	return res, err
}

type existingDayState struct {
	isFinal          bool
	dataSource       string
	windowEndEpochMs int64
	sentEpochMs      int64
}

// shouldApplyDay implements Section 7.1 merge precedence rules for (device_id, date).
func shouldApplyDay(existing *existingDayState, incoming payload.DayUsage, incomingSentEpochMs int64) bool {
	if existing == nil {
		return true
	}

	// Never overwrite a finalized day with a partial snapshot.
	if existing.isFinal && !incoming.IsFinal {
		return false
	}

	// Always allow upgrading a partial day to finalized.
	if !existing.isFinal && incoming.IsFinal {
		return true
	}

	// Both snapshots are partial: advance monotonically by windowEnd UTC epoch ms,
	// breaking ties on equal windowEnd with sentAt UTC epoch ms >= existing.
	if !existing.isFinal && !incoming.IsFinal {
		if incoming.WindowEndEpochMs > existing.windowEndEpochMs {
			return true
		}
		if incoming.WindowEndEpochMs == existing.windowEndEpochMs && incomingSentEpochMs >= existing.sentEpochMs {
			return true
		}
		return false
	}

	// Both snapshots are finalized (existing.isFinal && incoming.IsFinal):
	// Never downgrade finalized 'events' to 'daily_stats'.
	if existing.dataSource == payload.DataSourceEvents && incoming.DataSource == payload.DataSourceDailyStats {
		return false
	}

	// Always allow upgrading finalized 'daily_stats' to 'events'.
	if existing.dataSource == payload.DataSourceDailyStats && incoming.DataSource == payload.DataSourceEvents {
		return true
	}

	// Treat finalized 'events' as immutable: a later BACKFILL near Android's 3-7 day
	// raw-event retention boundary can emit a partially pruned day still tagged
	// 'events' with a newer sentAt, which must never overwrite an earlier complete
	// finalized snapshot.
	if existing.dataSource == payload.DataSourceEvents && incoming.DataSource == payload.DataSourceEvents {
		return false
	}

	// Same-source finalized 'daily_stats': gate strictly on sentAt first so delayed
	// older pre-eastward-travel snapshots (with a larger UTC windowEndEpochMs) cannot
	// overwrite newer ones.
	return incomingSentEpochMs >= existing.sentEpochMs
}

func mergeDay(ctx context.Context, conn *sql.Conn, env *payload.Envelope, day payload.DayUsage, receivedMs int64) (bool, error) {
	var existing *existingDayState
	var isFinalInt int
	var ds string
	var winEndMs, sentMs int64

	err := conn.QueryRowContext(
		ctx,
		`SELECT is_final, data_source, window_end_epoch_ms, sent_epoch_ms
		 FROM daily_usage
		 WHERE device_id = ? AND date = ?`,
		env.Device.ID, day.Date,
	).Scan(&isFinalInt, &ds, &winEndMs, &sentMs)
	if err == nil {
		existing = &existingDayState{
			isFinal:          isFinalInt != 0,
			dataSource:       ds,
			windowEndEpochMs: winEndMs,
			sentEpochMs:      sentMs,
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("query existing daily_usage (%s, %s): %w", env.Device.ID, day.Date, err)
	}

	if !shouldApplyDay(existing, day, env.SentEpochMs) {
		return false, nil
	}

	const upsertDailySQL = `
		INSERT INTO daily_usage (
			device_id, date, timezone,
			window_start, window_start_epoch_ms,
			window_end, window_end_epoch_ms,
			is_final, data_source,
			total_screen_on_ms, total_app_foreground_ms,
			screen_on_count, unlock_count,
			last_sync_id, last_trigger,
			sent_at, sent_epoch_ms, received_epoch_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id, date) DO UPDATE SET
			timezone                = excluded.timezone,
			window_start            = excluded.window_start,
			window_start_epoch_ms   = excluded.window_start_epoch_ms,
			window_end              = excluded.window_end,
			window_end_epoch_ms     = excluded.window_end_epoch_ms,
			is_final                = excluded.is_final,
			data_source             = excluded.data_source,
			total_screen_on_ms      = excluded.total_screen_on_ms,
			total_app_foreground_ms = excluded.total_app_foreground_ms,
			screen_on_count         = excluded.screen_on_count,
			unlock_count            = excluded.unlock_count,
			last_sync_id            = excluded.last_sync_id,
			last_trigger            = excluded.last_trigger,
			sent_at                 = excluded.sent_at,
			sent_epoch_ms           = excluded.sent_epoch_ms,
			received_epoch_ms       = excluded.received_epoch_ms`

	if _, err := conn.ExecContext(
		ctx, upsertDailySQL,
		env.Device.ID, day.Date, env.Timezone,
		day.WindowStart, day.WindowStartEpochMs,
		day.WindowEnd, day.WindowEndEpochMs,
		boolToInt(day.IsFinal), day.DataSource,
		day.TotalScreenOnMs, day.TotalAppForegroundMs,
		day.ScreenOnCount, day.UnlockCount,
		env.SyncID, env.Trigger,
		env.SentAt, env.SentEpochMs, receivedMs,
	); err != nil {
		return false, fmt.Errorf("upsert daily_usage (%s, %s): %w", env.Device.ID, day.Date, err)
	}

	// Atomically replace all app rows for this (device_id, date).
	if _, err := conn.ExecContext(
		ctx,
		"DELETE FROM daily_app_usage WHERE device_id = ? AND date = ?",
		env.Device.ID, day.Date,
	); err != nil {
		return false, fmt.Errorf("delete daily_app_usage (%s, %s): %w", env.Device.ID, day.Date, err)
	}

	if len(day.Apps) > 0 {
		stmt, err := conn.PrepareContext(ctx, `
			INSERT INTO daily_app_usage (
				device_id, date, package_name, app_name,
				foreground_ms, launch_count,
				last_used_at, last_used_epoch_ms, is_launchable
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return false, fmt.Errorf("prepare daily_app_usage insert: %w", err)
		}
		defer stmt.Close()

		for _, app := range day.Apps {
			if _, err := stmt.ExecContext(
				ctx,
				env.Device.ID, day.Date, app.PackageName, app.AppName,
				app.ForegroundMs, app.LaunchCount,
				app.LastUsedAt, app.LastUsedEpochMs, boolToInt(app.IsLaunchable),
			); err != nil {
				return false, fmt.Errorf("insert daily_app_usage (%s, %s, %s): %w", env.Device.ID, day.Date, app.PackageName, err)
			}
		}
	}

	return true, nil
}

func deliveryExists(ctx context.Context, conn *sql.Conn, syncID string) (bool, error) {
	var one int
	err := conn.QueryRowContext(ctx, "SELECT 1 FROM sync_deliveries WHERE sync_id = ?", syncID).Scan(&one)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, fmt.Errorf("check sync_deliveries (%s): %w", syncID, err)
}

func upsertDevice(ctx context.Context, conn *sql.Conn, env *payload.Envelope, receivedMs int64) error {
	const sqlStmt = `
		INSERT INTO devices (
			device_id, device_label, android_sdk, app_version,
			first_seen_ms, last_seen_ms, last_sync_id, last_event, last_trigger, last_timezone
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET
			device_label  = excluded.device_label,
			android_sdk   = excluded.android_sdk,
			app_version   = excluded.app_version,
			last_seen_ms  = excluded.last_seen_ms,
			last_sync_id  = excluded.last_sync_id,
			last_event    = excluded.last_event,
			last_trigger  = excluded.last_trigger,
			last_timezone = CASE
				WHEN excluded.last_timezone != '' THEN excluded.last_timezone
				ELSE devices.last_timezone
			END`

	_, err := conn.ExecContext(
		ctx, sqlStmt,
		env.Device.ID, env.Device.Label, env.Device.AndroidSDK, env.Device.AppVersion,
		receivedMs, receivedMs, env.SyncID, env.Event, env.Trigger, env.Timezone,
	)
	if err != nil {
		return fmt.Errorf("upsert device %s: %w", env.Device.ID, err)
	}
	return nil
}

func insertDelivery(ctx context.Context, conn *sql.Conn, env *payload.Envelope, receivedMs int64, daysCount, daysApplied, daysSkipped int) error {
	const sqlStmt = `
		INSERT INTO sync_deliveries (
			sync_id, device_id, event, trigger, schema_version,
			timezone, sent_at, sent_epoch_ms, received_epoch_ms,
			days_count, days_applied, days_skipped
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err := conn.ExecContext(
		ctx, sqlStmt,
		env.SyncID, env.Device.ID, env.Event, env.Trigger, env.SchemaVersion,
		env.Timezone, env.SentAt, env.SentEpochMs, receivedMs,
		daysCount, daysApplied, daysSkipped,
	)
	if err != nil {
		return fmt.Errorf("insert sync_deliveries %s: %w", env.SyncID, err)
	}
	return nil
}

func (s *Store) withImmediateTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate transaction: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	committed = true
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func buildSQLiteDSN(dbPath, journalMode, syncMode string, isFileDB bool) string {
	base := dbPath
	if strings.HasPrefix(base, "file:") {
		if idx := strings.IndexByte(base, '#'); idx >= 0 {
			base = base[:idx]
		}
	}

	pragmas := []string{
		"_pragma=busy_timeout(5000)",
		"_pragma=foreign_keys(1)",
		"_pragma=temp_store(MEMORY)",
		"_pragma=synchronous(" + syncMode + ")",
	}
	if isFileDB {
		pragmas = append(pragmas, "_pragma=journal_mode("+journalMode+")")
	}
	params := strings.Join(pragmas, "&")
	if strings.ContainsRune(base, '?') {
		if strings.HasSuffix(base, "?") || strings.HasSuffix(base, "&") {
			return base + params
		}
		return base + "&" + params
	}
	return base + "?" + params
}

// parseDBFilePath extracts the underlying filesystem path from a plain path or
// SQLite file: URI and reports whether the target is file-backed (false for
// in-memory databases such as :memory:, file::memory:, or ?mode=memory).
func parseDBFilePath(dbPath string) (string, bool) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" || trimmed == ":memory:" {
		return "", false
	}

	if strings.HasPrefix(trimmed, "file:") {
		if u, err := url.Parse(trimmed); err == nil {
			if strings.EqualFold(u.Query().Get("mode"), "memory") {
				return "", false
			}
			var p string
			if u.Path != "" {
				p = u.Path
			} else if u.Opaque != "" {
				p = u.Opaque
				if unescaped, err := url.PathUnescape(p); err == nil {
					p = unescaped
				}
			}
			if p == "" || p == ":memory:" {
				return "", false
			}
			return p, true
		}

		// Fallback parser if the file: URI contains characters url.Parse rejects.
		raw := strings.TrimPrefix(trimmed, "file:")
		if idx := strings.IndexByte(raw, '#'); idx >= 0 {
			raw = raw[:idx]
		}
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			q, _ := url.ParseQuery(raw[idx+1:])
			if strings.EqualFold(q.Get("mode"), "memory") {
				return "", false
			}
			raw = raw[:idx]
		}
		if strings.HasPrefix(raw, "//") {
			rest := strings.TrimPrefix(raw, "//")
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				raw = rest[slash:]
			} else {
				raw = ""
			}
		}
		if unescaped, err := url.PathUnescape(raw); err == nil {
			raw = unescaped
		}
		if raw == "" || raw == ":memory:" {
			return "", false
		}
		return raw, true
	}

	if idx := strings.IndexByte(trimmed, '?'); idx >= 1 {
		q, _ := url.ParseQuery(trimmed[idx+1:])
		if strings.EqualFold(q.Get("mode"), "memory") {
			return "", false
		}
		trimmed = trimmed[:idx]
	}
	if trimmed == "" || trimmed == ":memory:" {
		return "", false
	}
	return trimmed, true
}

// ensureDBDir creates any missing parent directories for the SQLite file and
// sets mode 0755 only on directories newly created by Open, leaving pre-existing
// directories (such as /tmp or shared mounts owned by another UID) untouched.
func ensureDBDir(dir string) error {
	if dir == "" || dir == "." {
		return nil
	}

	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("database directory path %q is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat database directory %q: %w", dir, err)
	}

	// Collect the chain of missing directories from deepest up to the first existing ancestor.
	var toCreate []string
	cur := filepath.Clean(dir)
	for {
		toCreate = append(toCreate, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		if _, statErr := os.Stat(parent); statErr == nil {
			break
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("stat parent directory %q: %w", parent, statErr)
		}
		cur = parent
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create database directory %q: %w", dir, err)
	}

	// Explicitly apply 0755 to newly created directories so restrictive process umasks
	// do not block external read-only readers (e.g. Grafana).
	for i := len(toCreate) - 1; i >= 0; i-- {
		if err := os.Chmod(toCreate[i], 0o755); err != nil && !errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("chmod database directory %q: %w", toCreate[i], err)
		}
	}
	return nil
}
