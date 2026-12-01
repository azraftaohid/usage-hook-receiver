package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azraftaohid/usage-hook-receiver/internal/payload"
)

const testDeviceID = "7ac7d348-ab68-4240-a7ae-d0311df64fca"

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "nested", "usage-hook.db")
	st, err := Open(context.Background(), dbPath, "DELETE")
	if err != nil {
		t.Fatalf("Open(%s): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func makeSyncEnv(t *testing.T, syncID, trigger, sentAt, tz, label, appVer string, sdk int, days ...payload.DayUsage) *payload.Envelope {
	t.Helper()
	_, sentMs, err := payload.ParseISOOffsetDateTime(sentAt)
	if err != nil {
		t.Fatalf("bad sentAt %q: %v", sentAt, err)
	}
	return &payload.Envelope{
		SchemaVersion: 1,
		Event:         payload.EventSync,
		SyncID:        syncID,
		Trigger:       trigger,
		SentAt:        sentAt,
		SentEpochMs:   sentMs,
		Device: payload.Device{
			ID:         testDeviceID,
			Label:      label,
			AndroidSDK: sdk,
			AppVersion: appVer,
		},
		Timezone: tz,
		Days:     days,
	}
}

func makeDay(t *testing.T, date, start, end string, isFinal bool, ds string, screenMs, fgMs int64, screenCnt, unlockCnt int, apps ...payload.AppUsage) payload.DayUsage {
	t.Helper()
	_, startMs, err := payload.ParseISOOffsetDateTime(start)
	if err != nil {
		t.Fatalf("bad windowStart %q: %v", start, err)
	}
	_, endMs, err := payload.ParseISOOffsetDateTime(end)
	if err != nil {
		t.Fatalf("bad windowEnd %q: %v", end, err)
	}
	return payload.DayUsage{
		Date:                 date,
		WindowStart:          start,
		WindowStartEpochMs:   startMs,
		WindowEnd:            end,
		WindowEndEpochMs:     endMs,
		IsFinal:              isFinal,
		TotalScreenOnMs:      screenMs,
		TotalAppForegroundMs: fgMs,
		ScreenOnCount:        screenCnt,
		UnlockCount:          unlockCnt,
		DataSource:           ds,
		Apps:                 apps,
	}
}

func makeApp(t *testing.T, pkg, name string, fgMs int64, launches int, lastUsed string, launchable bool) payload.AppUsage {
	t.Helper()
	_, lastMs, err := payload.ParseISOOffsetDateTime(lastUsed)
	if err != nil {
		t.Fatalf("bad lastUsedAt %q: %v", lastUsed, err)
	}
	return payload.AppUsage{
		PackageName:     pkg,
		AppName:         name,
		ForegroundMs:    fgMs,
		LaunchCount:     launches,
		LastUsedAt:      lastUsed,
		LastUsedEpochMs: lastMs,
		IsLaunchable:    launchable,
	}
}

func TestOpenPragmasPermissionsAndReadOnlyAccess(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dir, "usage-hook.db")

	st, err := Open(ctx, dbPath, "DELETE")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Verify directory (0755) and DB file (0644) permissions for Grafana UID 472 read-only access.
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o755 {
		t.Errorf("dir perm = %o, want 0755", perm)
	}
	fileInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o644 {
		t.Errorf("db file perm = %o, want 0644", perm)
	}

	// Verify PRAGMAs.
	var fk, busy, syncMode int
	var journal string
	if err := st.DB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d (err=%v), want 1", fk, err)
	}
	if err := st.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 5000 {
		t.Fatalf("busy_timeout = %d (err=%v), want 5000", busy, err)
	}
	if err := st.DB().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 1 {
		t.Fatalf("synchronous = %d (err=%v), want 1 (NORMAL)", syncMode, err)
	}
	if err := st.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || !strings.EqualFold(journal, "delete") {
		t.Fatalf("journal_mode = %q (err=%v), want delete", journal, err)
	}

	// Write a row, then verify a separate read-only SQLite connection (?mode=ro) can read it cleanly.
	env := makeSyncEnv(t,
		"11111111-1111-4111-8111-111111111111", "MANUAL",
		"2026-12-01T12:00Z", "UTC", "pixel-9", "1.0.0", 36,
		makeDay(t, "2026-12-01", "2026-12-01T00:00Z", "2026-12-01T12:00Z", false, "events", 60000, 30000, 5, 3,
			makeApp(t, "com.example.a", "App A", 30000, 2, "2026-12-01T11:55Z", true),
		),
	)
	if _, err := st.IngestSync(ctx, env); err != nil {
		t.Fatalf("IngestSync: %v", err)
	}

	roDB, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open read-only sqlite: %v", err)
	}
	defer roDB.Close()

	var count int
	if err := roDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM v_daily_usage").Scan(&count); err != nil {
		t.Fatalf("read-only query v_daily_usage: %v", err)
	}
	if count != 1 {
		t.Fatalf("v_daily_usage count = %d, want 1", count)
	}
}

func TestSection71MergePrecedenceAndAtomicAppsReplacement(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. Initial partial day at 10:00 with App A + App B.
	d1 := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T10:00+06:00", false, "events", 100000, 60000, 10, 5,
		makeApp(t, "com.example.a", "App A", 40000, 2, "2026-12-01T09:50+06:00", true),
		makeApp(t, "com.example.b", "App B", 20000, 1, "2026-12-01T08:00+06:00", true),
	)
	res, err := st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000001", "AUTO", "2026-12-01T10:00:05+06:00", "Asia/Dhaka", "atlas-4", "1.0.0", 36, d1))
	if err != nil || res.DaysApplied != 1 || res.DaysSkipped != 0 {
		t.Fatalf("step 1: res=%+v err=%v", res, err)
	}

	// 2. Stale partial (earlier windowEnd 09:00) must be ignored.
	dStale := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T09:00+06:00", false, "events", 50000, 30000, 4, 2,
		makeApp(t, "com.example.a", "App A", 30000, 1, "2026-12-01T08:50+06:00", true),
	)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000002", "MANUAL", "2026-12-01T10:05:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.0", 36, dStale))
	if err != nil || res.DaysApplied != 0 || res.DaysSkipped != 1 {
		t.Fatalf("step 2 (stale windowEnd): res=%+v err=%v", res, err)
	}

	// 3. Equal windowEnd 10:00 with OLDER sentAt must be ignored.
	dSameWinOlderSent := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T10:00+06:00", false, "events", 99999, 60000, 10, 5)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000003", "MANUAL", "2026-12-01T10:00:01+06:00", "Asia/Dhaka", "atlas-4", "1.0.0", 36, dSameWinOlderSent))
	if err != nil || res.DaysApplied != 0 || res.DaysSkipped != 1 {
		t.Fatalf("step 3 (equal windowEnd, older sentAt): res=%+v err=%v", res, err)
	}

	// 4. Equal windowEnd 10:00 with NEWER sentAt must apply.
	dSameWinNewerSent := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T10:00+06:00", false, "events", 105000, 65000, 11, 6,
		makeApp(t, "com.example.a", "App A", 65000, 3, "2026-12-01T09:55+06:00", true),
	)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000004", "MANUAL", "2026-12-01T10:01:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.0", 36, dSameWinNewerSent))
	if err != nil || res.DaysApplied != 1 || res.DaysSkipped != 0 {
		t.Fatalf("step 4 (equal windowEnd, newer sentAt): res=%+v err=%v", res, err)
	}

	// Verify App B disappeared via atomic replacement!
	var appCount int
	if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM daily_app_usage WHERE device_id = ? AND date = ?", testDeviceID, "2026-12-01").Scan(&appCount); err != nil {
		t.Fatalf("query app count: %v", err)
	}
	if appCount != 1 {
		t.Fatalf("expected 1 app after atomic replacement (App B removed), got %d", appCount)
	}

	// 5. Partial monotonic advance (windowEnd 15:00) applies and replaces apps atomically.
	dAdv := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T15:00+06:00", false, "events", 200000, 120000, 20, 12,
		makeApp(t, "com.example.c", "App C", 120000, 4, "2026-12-01T14:55+06:00", false),
	)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000005", "AUTO", "2026-12-01T15:00:01+06:00", "Asia/Dhaka", "atlas-4", "1.0.0", 36, dAdv))
	if err != nil || res.DaysApplied != 1 {
		t.Fatalf("step 5 (partial advance): res=%+v err=%v", res, err)
	}

	// 6. Partial -> Final upgrade (isFinal: false -> true) applies.
	dFinal := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-02T00:00+06:00", true, "events", 400000, 250000, 35, 22,
		makeApp(t, "com.example.c", "App C", 250000, 7, "2026-12-01T23:45+06:00", true),
	)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000006", "AUTO", "2026-12-02T01:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.1", 37, dFinal))
	if err != nil || res.DaysApplied != 1 {
		t.Fatalf("step 6 (partial -> final): res=%+v err=%v", res, err)
	}

	// 7. Finalized day MUST be protected from incoming partial (even with later sentAt).
	dLatePartial := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-01T23:59+06:00", false, "events", 999, 999, 1, 1)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000007", "MANUAL", "2026-12-02T02:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.1", 37, dLatePartial))
	if err != nil || res.DaysApplied != 0 || res.DaysSkipped != 1 {
		t.Fatalf("step 7 (final protected from partial): res=%+v err=%v", res, err)
	}

	// 8. Finalized 'events' MUST be protected from 'daily_stats' backfill downgrade.
	dDailyStatsDowngrade := makeDay(t, "2026-12-01", "2026-12-01T00:00+06:00", "2026-12-02T00:00+06:00", true, "daily_stats", 0, 240000, 0, 0,
		makeApp(t, "com.example.c", "App C", 240000, 0, "2026-12-01T23:45+06:00", true),
	)
	res, err = st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000008", "BACKFILL", "2026-12-10T02:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.1", 37, dDailyStatsDowngrade))
	if err != nil || res.DaysApplied != 0 || res.DaysSkipped != 1 {
		t.Fatalf("step 8 (events protected from daily_stats): res=%+v err=%v", res, err)
	}

	// Confirm finalized events values stayed intact.
	var storedSource string
	var storedScreenMs int64
	if err := st.DB().QueryRowContext(ctx, "SELECT data_source, total_screen_on_ms FROM daily_usage WHERE device_id = ? AND date = ?", testDeviceID, "2026-12-01").Scan(&storedSource, &storedScreenMs); err != nil {
		t.Fatalf("query stored day: %v", err)
	}
	if storedSource != "events" || storedScreenMs != 400000 {
		t.Fatalf("stored = (%s, %d), want (events, 400000)", storedSource, storedScreenMs)
	}

	// 9. 'daily_stats' -> 'events' upgrade MUST succeed.
	dOldDailyStats := makeDay(t, "2026-11-25", "2026-11-25T00:00+06:00", "2026-11-26T00:00+06:00", true, "daily_stats", 0, 180000, 0, 0,
		makeApp(t, "com.example.old", "Old App", 180000, 0, "2026-11-25T20:00+06:00", true),
	)
	if res, err := st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000009", "BACKFILL", "2026-12-01T00:00+06:00", "Asia/Dhaka", "atlas-4", "1.0.1", 37, dOldDailyStats)); err != nil || res.DaysApplied != 1 {
		t.Fatalf("step 9a (insert daily_stats): res=%+v err=%v", res, err)
	}
	dUpgradeEvents := makeDay(t, "2026-11-25", "2026-11-25T00:00+06:00", "2026-11-26T00:00+06:00", true, "events", 300000, 190000, 25, 14,
		makeApp(t, "com.example.new", "New App", 190000, 5, "2026-11-25T21:00+06:00", true),
	)
	if res, err := st.IngestSync(ctx, makeSyncEnv(t, "00000000-0000-4000-8000-000000000010", "MANUAL", "2026-11-26T00:05+06:00", "Asia/Dhaka", "atlas-4", "1.0.1", 37, dUpgradeEvents)); err != nil || res.DaysApplied != 1 {
		t.Fatalf("step 9b (daily_stats -> events upgrade): res=%+v err=%v", res, err)
	}

	var upgradedSource, pkgName string
	if err := st.DB().QueryRowContext(ctx, "SELECT data_source FROM daily_usage WHERE device_id = ? AND date = '2026-11-25'", testDeviceID).Scan(&upgradedSource); err != nil {
		t.Fatalf("query upgraded source: %v", err)
	}
	if upgradedSource != "events" {
		t.Fatalf("upgradedSource = %q, want events", upgradedSource)
	}
	if err := st.DB().QueryRowContext(ctx, "SELECT package_name FROM daily_app_usage WHERE device_id = ? AND date = '2026-11-25'", testDeviceID).Scan(&pkgName); err != nil {
		t.Fatalf("query upgraded app: %v", err)
	}
	if pkgName != "com.example.new" {
		t.Fatalf("upgraded app = %q, want com.example.new", pkgName)
	}
}

func TestDSTEmptyDaysTestEventDedupeAndViews(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// 1. DST 23h spring-forward (2026-03-08) and 25h fall-back (2026-11-01) in America/Los_Angeles,
	// plus a daily_stats day (2026-10-15) to verify NULL handling in Grafana views.
	springDay := makeDay(t, "2026-03-08", "2026-03-08T00:00-08:00", "2026-03-09T00:00-07:00", true, "events", 7_200_000, 3_600_000, 40, 20,
		makeApp(t, "com.google.android.youtube", "YouTube", 3_600_000, 6, "2026-03-08T22:00-07:00", true),
	)
	fallDay := makeDay(t, "2026-11-01", "2026-11-01T00:00-07:00", "2026-11-02T00:00-08:00", true, "events", 3_600_000, 1_800_000, 15, 8,
		makeApp(t, "com.google.android.apps.wellbeing", "Digital Wellbeing", 1_800_000, 3, "2026-11-01T21:00-08:00", false),
	)
	statsDay := makeDay(t, "2026-10-15", "2026-10-15T00:00-07:00", "2026-10-16T00:00-07:00", true, "daily_stats", 0, 5_400_000, 0, 0,
		makeApp(t, "com.reddit.frontpage", "Reddit", 5_400_000, 0, "2026-10-15T20:00-07:00", true),
	)

	syncID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	env := makeSyncEnv(t, syncID, "BACKFILL", "2026-11-02T09:00-08:00", "America/Los_Angeles", "pixel-old", "1.0.0", 36, springDay, statsDay, fallDay)
	res, err := st.IngestSync(ctx, env)
	if err != nil || res.Duplicate || res.DaysApplied != 3 {
		t.Fatalf("ingest DST+stats: res=%+v err=%v", res, err)
	}

	// Verify DST window durations: 23h and 25h.
	var dur23h, dur25h int64
	if err := st.DB().QueryRowContext(ctx, "SELECT window_end_epoch_ms - window_start_epoch_ms FROM daily_usage WHERE date = '2026-03-08'").Scan(&dur23h); err != nil {
		t.Fatalf("query 23h: %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, "SELECT window_end_epoch_ms - window_start_epoch_ms FROM daily_usage WHERE date = '2026-11-01'").Scan(&dur25h); err != nil {
		t.Fatalf("query 25h: %v", err)
	}
	if dur23h != 23*3600*1000 {
		t.Errorf("spring-forward duration = %d ms, want 23h (%d)", dur23h, 23*3600*1000)
	}
	if dur25h != 25*3600*1000 {
		t.Errorf("fall-back duration = %d ms, want 25h (%d)", dur25h, 25*3600*1000)
	}

	// 2. Duplicate syncId dedupe returns Duplicate=true without re-applying.
	dupRes, err := st.IngestSync(ctx, env)
	if err != nil || !dupRes.Duplicate || dupRes.DaysApplied != 0 {
		t.Fatalf("duplicate syncId: res=%+v err=%v", dupRes, err)
	}

	// 3. Empty days: [] valid no-op that updates device metadata.
	emptyEnv := makeSyncEnv(t, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "AUTO", "2026-11-02T10:00-08:00", "America/Los_Angeles", "pixel-renamed", "1.1.0", 37)
	emptyRes, err := st.IngestSync(ctx, emptyEnv)
	if err != nil || emptyRes.Duplicate || emptyRes.DaysApplied != 0 || emptyRes.DaysSkipped != 0 {
		t.Fatalf("empty days sync: res=%+v err=%v", emptyRes, err)
	}

	// 4. usage_hook.test updates device metadata, preserves last_timezone, does not touch usage tables, and deduplicates syncId.
	_, testSentMs, _ := payload.ParseISOOffsetDateTime("2026-11-02T11:00-08:00")
	testEnv := &payload.Envelope{
		SchemaVersion: 1,
		Event:         payload.EventTest,
		SyncID:        "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		Trigger:       payload.TriggerTest,
		SentAt:        "2026-11-02T11:00-08:00",
		SentEpochMs:   testSentMs,
		Device: payload.Device{
			ID:         testDeviceID,
			Label:      "pixel-final-name",
			AndroidSDK: 37,
			AppVersion: "1.2.0",
		},
	}
	testRes, err := st.IngestTest(ctx, testEnv)
	if err != nil || testRes.Duplicate {
		t.Fatalf("IngestTest: res=%+v err=%v", testRes, err)
	}
	testDup, err := st.IngestTest(ctx, testEnv)
	if err != nil || !testDup.Duplicate {
		t.Fatalf("duplicate IngestTest: res=%+v err=%v", testDup, err)
	}

	// 5. Verify v_daily_usage view: current device_label, time_sec, minutes/hours, NULLs for daily_stats.
	var (
		vLabel                        string
		vTimeSec                      int64
		vScreenMs, vScreenCnt, vUnlk  sql.NullInt64
		vScreenMin, vScreenHrs        sql.NullFloat64
		vFgMin, vFgHrs                float64
	)
	err = st.DB().QueryRowContext(ctx, `
		SELECT device_label, time_sec, screen_on_ms, screen_on_min, screen_on_hours,
		       app_foreground_min, app_foreground_hours, screen_on_count, unlock_count
		FROM v_daily_usage
		WHERE device_id = ? AND date = '2026-10-15'`, testDeviceID,
	).Scan(&vLabel, &vTimeSec, &vScreenMs, &vScreenMin, &vScreenHrs, &vFgMin, &vFgHrs, &vScreenCnt, &vUnlk)
	if err != nil {
		t.Fatalf("query v_daily_usage (daily_stats): %v", err)
	}
	if vLabel != "pixel-final-name" {
		t.Errorf("v_daily_usage device_label = %q, want pixel-final-name", vLabel)
	}
	if vTimeSec != statsDay.WindowStartEpochMs/1000 {
		t.Errorf("v_daily_usage time_sec = %d, want %d", vTimeSec, statsDay.WindowStartEpochMs/1000)
	}
	if vScreenMs.Valid || vScreenMin.Valid || vScreenHrs.Valid || vScreenCnt.Valid || vUnlk.Valid {
		t.Errorf("expected NULL screen/unlock fields for daily_stats, got ms=%v min=%v hrs=%v cnt=%v unlock=%v",
			vScreenMs, vScreenMin, vScreenHrs, vScreenCnt, vUnlk)
	}
	if vFgMin != 90.0 || vFgHrs != 1.5 {
		t.Errorf("daily_stats fg min/hrs = (%.2f, %.3f), want (90.00, 1.500)", vFgMin, vFgHrs)
	}

	// Check events row in v_daily_usage has non-NULL metrics.
	err = st.DB().QueryRowContext(ctx, `
		SELECT screen_on_ms, screen_on_min, screen_on_count, unlock_count
		FROM v_daily_usage
		WHERE device_id = ? AND date = '2026-03-08'`, testDeviceID,
	).Scan(&vScreenMs, &vScreenMin, &vScreenCnt, &vUnlk)
	if err != nil {
		t.Fatalf("query v_daily_usage (events): %v", err)
	}
	if !vScreenMs.Valid || vScreenMs.Int64 != 7_200_000 || !vScreenMin.Valid || vScreenMin.Float64 != 120.0 || !vScreenCnt.Valid || vScreenCnt.Int64 != 40 || !vUnlk.Valid || vUnlk.Int64 != 20 {
		t.Errorf("unexpected events v_daily_usage metrics: ms=%v min=%v cnt=%v unlock=%v", vScreenMs, vScreenMin, vScreenCnt, vUnlk)
	}

	// 6. Verify v_daily_app_usage view: NULL launch_count for daily_stats, numeric for events, is_launchable preserved.
	var (
		appLabel      string
		appTimeSec    int64
		appLaunchable int
		appFgMin      float64
		appLaunches   sql.NullInt64
	)
	err = st.DB().QueryRowContext(ctx, `
		SELECT device_label, time_sec, is_launchable, foreground_min, launch_count
		FROM v_daily_app_usage
		WHERE device_id = ? AND date = '2026-10-15' AND package_name = 'com.reddit.frontpage'`, testDeviceID,
	).Scan(&appLabel, &appTimeSec, &appLaunchable, &appFgMin, &appLaunches)
	if err != nil {
		t.Fatalf("query v_daily_app_usage (daily_stats): %v", err)
	}
	if appLabel != "pixel-final-name" || appLaunchable != 1 || appFgMin != 90.0 || appLaunches.Valid {
		t.Errorf("unexpected daily_stats app view row: label=%q launchable=%d fgMin=%.2f launches=%v", appLabel, appLaunchable, appFgMin, appLaunches)
	}

	err = st.DB().QueryRowContext(ctx, `
		SELECT is_launchable, foreground_min, launch_count
		FROM v_daily_app_usage
		WHERE device_id = ? AND date = '2026-11-01' AND package_name = 'com.google.android.apps.wellbeing'`, testDeviceID,
	).Scan(&appLaunchable, &appFgMin, &appLaunches)
	if err != nil {
		t.Fatalf("query v_daily_app_usage (events): %v", err)
	}
	if appLaunchable != 0 || appFgMin != 30.0 || !appLaunches.Valid || appLaunches.Int64 != 3 {
		t.Errorf("unexpected events app view row: launchable=%d fgMin=%.2f launches=%v", appLaunchable, appFgMin, appLaunches)
	}

	// 7. Verify v_device_sync_status view.
	var (
		stLabel, stAppVer, stTZ, stEvent, stTrigger, stEarliest, stLatest string
		stSDK, stTracked, stFinalized, stDeliveries                       int
	)
	err = st.DB().QueryRowContext(ctx, `
		SELECT device_label, android_sdk, app_version, last_timezone, last_event, last_trigger,
		       tracked_days, finalized_days, earliest_date, latest_date, total_deliveries
		FROM v_device_sync_status
		WHERE device_id = ?`, testDeviceID,
	).Scan(&stLabel, &stSDK, &stAppVer, &stTZ, &stEvent, &stTrigger, &stTracked, &stFinalized, &stEarliest, &stLatest, &stDeliveries)
	if err != nil {
		t.Fatalf("query v_device_sync_status: %v", err)
	}
	if stLabel != "pixel-final-name" || stSDK != 37 || stAppVer != "1.2.0" || stTZ != "America/Los_Angeles" ||
		stEvent != "usage_hook.test" || stTrigger != "TEST" ||
		stTracked != 3 || stFinalized != 3 || stEarliest != "2026-03-08" || stLatest != "2026-11-01" || stDeliveries != 3 {
		t.Errorf("unexpected v_device_sync_status: label=%q sdk=%d ver=%q tz=%q event=%q trigger=%q tracked=%d final=%d earliest=%q latest=%q deliveries=%d",
			stLabel, stSDK, stAppVer, stTZ, stEvent, stTrigger, stTracked, stFinalized, stEarliest, stLatest, stDeliveries)
	}
}
