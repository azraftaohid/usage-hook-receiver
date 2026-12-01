package grafana_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/azraftaohid/usage-hook-receiver/internal/config"
	"github.com/azraftaohid/usage-hook-receiver/internal/server"
	"github.com/azraftaohid/usage-hook-receiver/internal/store"
)

type dashboardDoc struct {
	Inputs []struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		PluginID string `json:"pluginId"`
	} `json:"__inputs"`
	Panels     []panelDoc `json:"panels"`
	Templating struct {
		List []templateVarDoc `json:"list"`
	} `json:"templating"`
}

type panelDoc struct {
	ID         int    `json:"id"`
	Title      string `json:"title"`
	Type       string `json:"type"`
	Datasource *struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
	} `json:"datasource"`
	Targets []targetDoc `json:"targets"`
}

type targetDoc struct {
	RefID        string   `json:"refId"`
	QueryText    string   `json:"queryText"`
	RawQueryText string   `json:"rawQueryText"`
	TimeColumns  []string `json:"timeColumns"`
	Datasource   *struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
	} `json:"datasource"`
}

type templateVarDoc struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Datasource *struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
	} `json:"datasource"`
	Query json.RawMessage `json:"query"`
}

func TestGrafanaDashboardQueriesAgainstSeededSQLite(t *testing.T) {
	// 1. Parse grafana/dashboard.json.
	rawDashboard, err := os.ReadFile("dashboard.json")
	if err != nil {
		t.Fatalf("read dashboard.json: %v", err)
	}
	var dash dashboardDoc
	if err := json.Unmarshal(rawDashboard, &dash); err != nil {
		t.Fatalf("dashboard.json is invalid JSON: %v", err)
	}

	// Verify __inputs portability declaration.
	foundInput := false
	for _, inp := range dash.Inputs {
		if inp.Name == "DS_USAGE_HOOK_SQLITE" && inp.Type == "datasource" && inp.PluginID == "frser-sqlite-datasource" {
			foundInput = true
		}
	}
	if !foundInput {
		t.Fatalf("missing __inputs entry for DS_USAGE_HOOK_SQLITE (frser-sqlite-datasource)")
	}

	// 2. Seed a temporary SQLite DB through the real receiver HTTP endpoints.
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "usage-hook.db")
	st, err := store.Open(ctx, dbPath, "DELETE")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	const apiKey = "grafana-test-api-key"
	cfg := config.Config{
		APIKey:            apiKey,
		ListenAddr:        ":0",
		WebhookPath:       "/webhook",
		DBPath:            dbPath,
		MaxBodyBytes:      config.DefaultMaxBodyBytes,
		SQLiteJournalMode: "DELETE",
		LogLevel:          slog.LevelError,
	}
	ts := httptest.NewServer(server.New(cfg, st, slog.New(slog.NewJSONHandler(io.Discard, nil))))
	defer ts.Close()

	postWebhook := func(syncID, body string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/webhook", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-API-Key", apiKey)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("X-UsageHook-Delivery-Id", syncID)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("POST /webhook (%s): %v", syncID, err)
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /webhook (%s) status=%d body=%s", syncID, resp.StatusCode, respBody)
		}
	}

	const dev1 = "7ac7d348-ab68-4240-a7ae-d0311df64fca"
	const dev2 = "22222222-2222-4222-8222-222222222222"

	// Seed Device 1: usage_hook.test + daily_stats backfill day + 2 events days (1 final, 1 partial).
	postWebhook("9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11", `{
		"schemaVersion": 1,
		"event": "usage_hook.test",
		"syncId": "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11",
		"trigger": "TEST",
		"sentAt": "2026-12-01T21:35:00.120+06:00",
		"device": {"id": "`+dev1+`", "label": "atlas-4", "androidSdk": 37, "appVersion": "1.0.0"}
	}`)

	postWebhook("3b9b63d7-437a-461f-98fe-9fe6a91ec6c8", `{
		"schemaVersion": 1,
		"event": "usage_hook.sync",
		"syncId": "3b9b63d7-437a-461f-98fe-9fe6a91ec6c8",
		"trigger": "BACKFILL",
		"sentAt": "2026-12-01T21:34:53.173+06:00",
		"device": {"id": "`+dev1+`", "label": "atlas-4", "androidSdk": 37, "appVersion": "1.0.0"},
		"timezone": "Asia/Dhaka",
		"days": [
			{
				"date": "2026-11-20",
				"windowStart": "2026-11-20T00:00+06:00",
				"windowEnd": "2026-11-21T00:00+06:00",
				"isFinal": true,
				"totalScreenOnMs": 0,
				"totalAppForegroundMs": 3600000,
				"screenOnCount": 0,
				"unlockCount": 0,
				"apps": [
					{"packageName": "com.google.android.youtube", "appName": "YouTube", "foregroundMs": 3600000, "launchCount": 0, "lastUsedAt": "2026-11-20T22:15:00+06:00", "isLaunchable": true}
				],
				"dataSource": "daily_stats"
			},
			{
				"date": "2026-11-29",
				"windowStart": "2026-11-29T00:00+06:00",
				"windowEnd": "2026-11-30T00:00+06:00",
				"isFinal": true,
				"totalScreenOnMs": 14400000,
				"totalAppForegroundMs": 7200000,
				"screenOnCount": 60,
				"unlockCount": 40,
				"apps": [
					{"packageName": "com.google.android.youtube", "appName": "YouTube", "foregroundMs": 4800000, "launchCount": 9, "lastUsedAt": "2026-11-29T23:28:32.230+06:00", "isLaunchable": true},
					{"packageName": "com.reddit.frontpage", "appName": "Reddit", "foregroundMs": 2400000, "launchCount": 24, "lastUsedAt": "2026-11-29T22:21:16.692+06:00", "isLaunchable": true}
				],
				"dataSource": "events"
			}
		]
	}`)

	postWebhook("580de7b6-7d86-4af4-bc6b-4005fda7d189", `{
		"schemaVersion": 1,
		"event": "usage_hook.sync",
		"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
		"trigger": "MANUAL",
		"sentAt": "2026-12-01T21:33:42.824+06:00",
		"device": {"id": "`+dev1+`", "label": "atlas-4", "androidSdk": 37, "appVersion": "1.0.0"},
		"timezone": "Asia/Dhaka",
		"days": [
			{
				"date": "2026-12-01",
				"windowStart": "2026-12-01T00:00+06:00",
				"windowEnd": "2026-12-01T21:33:42.791+06:00",
				"isFinal": false,
				"totalScreenOnMs": 7200000,
				"totalAppForegroundMs": 5400000,
				"screenOnCount": 40,
				"unlockCount": 20,
				"apps": [
					{"packageName": "com.google.android.youtube", "appName": "YouTube", "foregroundMs": 3600000, "launchCount": 6, "lastUsedAt": "2026-12-01T20:22:42.502+06:00", "isLaunchable": true},
					{"packageName": "com.google.android.apps.wellbeing", "appName": "Digital Wellbeing", "foregroundMs": 1800000, "launchCount": 10, "lastUsedAt": "2026-12-01T20:15:30.899+06:00", "isLaunchable": false}
				],
				"dataSource": "events"
			}
		]
	}`)

	// Seed Device 2 to test multi-value device selection.
	postWebhook("44444444-4444-4444-8444-444444444444", `{
		"schemaVersion": 1,
		"event": "usage_hook.sync",
		"syncId": "44444444-4444-4444-8444-444444444444",
		"trigger": "AUTO",
		"sentAt": "2026-12-01T20:00Z",
		"device": {"id": "`+dev2+`", "label": "pixel-tablet", "androidSdk": 36, "appVersion": "1.0.0"},
		"timezone": "UTC",
		"days": [
			{
				"date": "2026-12-01",
				"windowStart": "2026-12-01T00:00Z",
				"windowEnd": "2026-12-01T20:00Z",
				"isFinal": false,
				"totalScreenOnMs": 3600000,
				"totalAppForegroundMs": 1800000,
				"screenOnCount": 12,
				"unlockCount": 8,
				"apps": [
					{"packageName": "com.android.chrome", "appName": "Chrome", "foregroundMs": 1800000, "launchCount": 4, "lastUsedAt": "2026-12-01T19:30Z", "isLaunchable": true}
				],
				"dataSource": "events"
			}
		]
	}`)

	// Open a separate read-only SQLite connection (simulating Grafana :ro mount).
	roDB, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open read-only sqlite: %v", err)
	}
	defer roDB.Close()

	// 3. Verify all query template variables execute cleanly and return expected rows.
	var deviceIDs []string
	for _, tv := range dash.Templating.List {
		if tv.Type != "query" {
			continue
		}
		if tv.Datasource == nil || tv.Datasource.UID != "${DS_USAGE_HOOK_SQLITE}" {
			t.Errorf("template var %q must reference ${DS_USAGE_HOOK_SQLITE}", tv.Name)
		}
		var q struct {
			QueryText    string `json:"queryText"`
			RawQueryText string `json:"rawQueryText"`
		}
		if err := json.Unmarshal(tv.Query, &q); err != nil {
			t.Fatalf("template var %q query unmarshal: %v", tv.Name, err)
		}
		if q.QueryText == "" || q.QueryText != q.RawQueryText {
			t.Fatalf("template var %q must set identical non-empty queryText and rawQueryText", tv.Name)
		}
		rows, err := roDB.QueryContext(ctx, q.RawQueryText)
		if err != nil {
			t.Fatalf("template var %q SQL failed: %v\nSQL:\n%s", tv.Name, err, q.RawQueryText)
		}
		cols, _ := rows.Columns()
		if len(cols) != 2 || cols[0] != "__text" || cols[1] != "__value" {
			t.Errorf("template var %q columns = %v, want [__text __value]", tv.Name, cols)
		}
		for rows.Next() {
			var text, val string
			if err := rows.Scan(&text, &val); err != nil {
				t.Fatalf("scan template var %q: %v", tv.Name, err)
			}
			deviceIDs = append(deviceIDs, val)
		}
		_ = rows.Close()
	}
	if len(deviceIDs) != 2 {
		t.Fatalf("device variable returned %d devices (%v), want 2", len(deviceIDs), deviceIDs)
	}

	// Build Grafana time range covering both the November fixtures and now (for received_epoch_ms).
	fromMs := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	toMs := time.Now().Add(24 * time.Hour).UnixMilli()

	substitute := func(sqlStr, deviceSQLString, launchableRaw string) string {
		r := strings.NewReplacer(
			"${__from}", fmt.Sprintf("%d", fromMs),
			"${__to}", fmt.Sprintf("%d", toMs),
			"${device:sqlstring}", deviceSQLString,
			"${launchable_only:raw}", launchableRaw,
		)
		return r.Replace(sqlStr)
	}

	scenarios := []struct {
		name            string
		deviceSQLString string
		launchableRaw   string
	}{
		{
			name:            "single_device_launchable_only",
			deviceSQLString: "'" + dev1 + "'",
			launchableRaw:   "1",
		},
		{
			name:            "all_devices_all_packages",
			deviceSQLString: "'" + dev1 + "','" + dev2 + "'",
			launchableRaw:   "0,1",
		},
	}

	// 4. Execute every single panel SQL query across both variable scenarios.
	dataPanelCount := 0
	for _, panel := range dash.Panels {
		if panel.Type == "row" {
			continue
		}
		dataPanelCount++

		if panel.Datasource == nil || panel.Datasource.UID != "${DS_USAGE_HOOK_SQLITE}" {
			t.Errorf("panel %d (%q) must reference ${DS_USAGE_HOOK_SQLITE}", panel.ID, panel.Title)
		}
		if len(panel.Targets) == 0 {
			t.Errorf("panel %d (%q) has no query targets", panel.ID, panel.Title)
			continue
		}

		for _, target := range panel.Targets {
			if target.Datasource == nil || target.Datasource.UID != "${DS_USAGE_HOOK_SQLITE}" {
				t.Errorf("panel %d (%q) target %s must reference ${DS_USAGE_HOOK_SQLITE}", panel.ID, panel.Title, target.RefID)
			}
			if target.RawQueryText == "" || target.QueryText != target.RawQueryText {
				t.Errorf("panel %d (%q) target %s must have matching non-empty queryText and rawQueryText", panel.ID, panel.Title, target.RefID)
			}

			for _, sc := range scenarios {
				query := substitute(target.RawQueryText, sc.deviceSQLString, sc.launchableRaw)
				if strings.Contains(query, "${") {
					t.Fatalf("panel %d (%q) has unsubstituted Grafana macro in query:\n%s", panel.ID, panel.Title, query)
				}

				rows, err := roDB.QueryContext(ctx, query)
				if err != nil {
					t.Fatalf("panel %d (%q) [%s] SQL error: %v\nSQL:\n%s", panel.ID, panel.Title, sc.name, err, query)
				}
				cols, err := rows.Columns()
				if err != nil {
					_ = rows.Close()
					t.Fatalf("panel %d (%q) columns error: %v", panel.ID, panel.Title, err)
				}

				var resultRows [][]any
				for rows.Next() {
					vals := make([]any, len(cols))
					ptrs := make([]any, len(cols))
					for i := range vals {
						ptrs[i] = &vals[i]
					}
					if err := rows.Scan(ptrs...); err != nil {
						_ = rows.Close()
						t.Fatalf("panel %d (%q) [%s] scan error: %v", panel.ID, panel.Title, sc.name, err)
					}
					resultRows = append(resultRows, vals)
				}
				if err := rows.Err(); err != nil {
					_ = rows.Close()
					t.Fatalf("panel %d (%q) [%s] rows error: %v", panel.ID, panel.Title, sc.name, err)
				}
				_ = rows.Close()

				if len(resultRows) == 0 {
					t.Errorf("panel %d (%q) [%s] returned 0 rows", panel.ID, panel.Title, sc.name)
					continue
				}

				// Panel-type structural assertions.
				switch panel.Type {
				case "stat":
					if len(cols) != 1 || len(resultRows) != 1 {
						t.Errorf("stat panel %d (%q) [%s]: got %d cols, %d rows; want 1x1", panel.ID, panel.Title, sc.name, len(cols), len(resultRows))
					}
					if resultRows[0][0] == nil {
						t.Errorf("stat panel %d (%q) [%s]: value is NULL", panel.ID, panel.Title, sc.name)
					}
				case "timeseries":
					if cols[0] != "time" {
						t.Errorf("timeseries panel %d (%q) [%s]: first column = %q, want 'time'", panel.ID, panel.Title, sc.name, cols[0])
					}
					if len(target.TimeColumns) == 0 || target.TimeColumns[0] != "time" {
						t.Errorf("timeseries panel %d (%q): timeColumns = %v, want ['time']", panel.ID, panel.Title, target.TimeColumns)
					}
				case "bargauge":
					if len(cols) != 2 || cols[0] != "app_name" || cols[1] != "foreground_min" {
						t.Errorf("bargauge panel %d (%q): cols = %v, want [app_name foreground_min]", panel.ID, panel.Title, cols)
					}
				case "table":
					if len(cols) < 5 {
						t.Errorf("table panel %d (%q): expected >= 5 columns, got %v", panel.ID, panel.Title, cols)
					}
				}

				// Specific daily_stats NULL-safety assertions for Device 1 (has 1 daily_stats day + 2 events days:
				// events screenOn = [14400s, 7200s] -> avg 10800s; events unlocks = [40, 20] -> avg 30.0).
				if sc.name == "single_device_launchable_only" {
					switch panel.ID {
					case 3: // Daily Avg Screen-On (Events)
						got := toFloat64(t, resultRows[0][0])
						if math.Abs(got-10800) > 0.01 {
							t.Errorf("Daily Avg Screen-On (Events) = %v, want 10800 (daily_stats must not drag average down)", got)
						}
					case 4: // Daily Avg Unlocks (Events)
						got := toFloat64(t, resultRows[0][0])
						if math.Abs(got-30.0) > 0.01 {
							t.Errorf("Daily Avg Unlocks (Events) = %v, want 30.0 (daily_stats must not drag average down)", got)
						}
					case 7: // Daily Screen Time: 2026-11-20 (first row) is daily_stats -> Screen On must be NULL
						if len(resultRows) != 3 {
							t.Errorf("Daily Screen Time returned %d days, want 3", len(resultRows))
						} else if resultRows[0][2] != nil {
							t.Errorf("Daily Screen Time on daily_stats day: Screen On = %v, want NULL", resultRows[0][2])
						}
					case 8: // Daily Unlocks & Screen-Ons: only 2 events days
						if len(resultRows) != 2 {
							t.Errorf("Daily Unlocks & Screen-Ons returned %d days, want 2 (events only)", len(resultRows))
						}
					}
				}
			}
		}
	}

	if dataPanelCount != 13 {
		t.Errorf("verified %d data panels, want 13", dataPanelCount)
	}
}

func toFloat64(t *testing.T, v any) float64 {
	t.Helper()
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	default:
		t.Fatalf("expected numeric value, got %T (%v)", v, v)
		return 0
	}
}
