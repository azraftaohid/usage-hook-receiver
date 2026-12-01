package payload

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseAndValidateForwardCompatibilityAndErrors(t *testing.T) {
	t.Run("accepts unknown additive fields across all levels", func(t *testing.T) {
		raw := `{
			"schemaVersion": 1,
			"futureTopField": {"nested": [1, 2, 3]},
			"event": "usage_hook.sync",
			"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
			"trigger": "MANUAL",
			"sentAt": "2026-12-01T21:33:42.824+06:00",
			"device": {
				"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca",
				"label": "atlas-4",
				"androidSdk": 37,
				"appVersion": "1.0.0",
				"manufacturer": "Google"
			},
			"timezone": "Asia/Dhaka",
			"days": [
				{
					"date": "2026-12-01",
					"windowStart": "2026-12-01T00:00+06:00",
					"windowEnd": "2026-12-01T21:33:42.791+06:00",
					"isFinal": false,
					"totalScreenOnMs": 10000,
					"totalAppForegroundMs": 5000,
					"screenOnCount": 2,
					"unlockCount": 1,
					"dataSource": "events",
					"extraDayMetric": 99,
					"apps": [
						{
							"packageName": "com.google.android.youtube",
							"appName": "YouTube",
							"foregroundMs": 5000,
							"launchCount": 1,
							"lastUsedAt": "2026-12-01T20:22+06:00",
							"isLaunchable": true,
							"category": "VIDEO"
						}
					]
				}
			]
		}`

		env, err := ParseAndValidate([]byte(raw))
		if err != nil {
			t.Fatalf("expected valid payload with unknown fields, got error: %v", err)
		}
		if len(env.Days) != 1 || len(env.Days[0].Apps) != 1 {
			t.Fatalf("unexpected parsed days/apps: %+v", env)
		}
	})

	t.Run("accepts empty days array", func(t *testing.T) {
		raw := `{
			"schemaVersion": 1,
			"event": "usage_hook.sync",
			"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
			"trigger": "AUTO",
			"sentAt": "2026-12-01T21:33Z",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 36, "appVersion": "1.0.0"},
			"timezone": "UTC",
			"days": []
		}`
		env, err := ParseAndValidate([]byte(raw))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(env.Days) != 0 {
			t.Fatalf("expected 0 days, got %d", len(env.Days))
		}
	})

	t.Run("rejects trailing JSON garbage", func(t *testing.T) {
		raw := `{
			"schemaVersion": 1,
			"event": "usage_hook.test",
			"syncId": "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11",
			"trigger": "TEST",
			"sentAt": "2026-12-01T21:35:00.120+06:00",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 37, "appVersion": "1.0.0"}
		} {"trailing": true}`
		if _, err := ParseAndValidate([]byte(raw)); err == nil {
			t.Fatal("expected error on trailing JSON value")
		}
	})

	t.Run("rejects unsupported schemaVersion", func(t *testing.T) {
		raw := `{
			"schemaVersion": 2,
			"event": "usage_hook.test",
			"syncId": "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11",
			"trigger": "TEST",
			"sentAt": "2026-12-01T21:35:00.120+06:00",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 37, "appVersion": "1.0.0"}
		}`
		_, err := ParseAndValidate([]byte(raw))
		if err == nil || !strings.Contains(err.Error(), "schemaVersion") {
			t.Fatalf("expected schemaVersion error, got: %v", err)
		}
	})

	t.Run("rejects more than 7 days", func(t *testing.T) {
		var days []string
		for i := 1; i <= 8; i++ {
			days = append(days, fmt.Sprintf(`{
				"date": "2026-11-%02d",
				"windowStart": "2026-11-%02dT00:00Z",
				"windowEnd": "2026-11-%02dT00:00Z",
				"isFinal": true,
				"totalScreenOnMs": 0,
				"totalAppForegroundMs": 0,
				"screenOnCount": 0,
				"unlockCount": 0,
				"apps": [],
				"dataSource": "events"
			}`, i, i, i+1))
		}
		raw := fmt.Sprintf(`{
			"schemaVersion": 1,
			"event": "usage_hook.sync",
			"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
			"trigger": "BACKFILL",
			"sentAt": "2026-12-01T00:00Z",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 36, "appVersion": "1.0.0"},
			"timezone": "UTC",
			"days": [%s]
		}`, strings.Join(days, ","))
		if _, err := ParseAndValidate([]byte(raw)); err == nil {
			t.Fatal("expected error for 8 days in batch")
		}
	})

	t.Run("rejects duplicate date in batch", func(t *testing.T) {
		day := `{
			"date": "2026-11-29",
			"windowStart": "2026-11-29T00:00Z",
			"windowEnd": "2026-11-30T00:00Z",
			"isFinal": true,
			"totalScreenOnMs": 0,
			"totalAppForegroundMs": 0,
			"screenOnCount": 0,
			"unlockCount": 0,
			"apps": [],
			"dataSource": "events"
		}`
		raw := fmt.Sprintf(`{
			"schemaVersion": 1,
			"event": "usage_hook.sync",
			"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
			"trigger": "MANUAL",
			"sentAt": "2026-12-01T00:00Z",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 36, "appVersion": "1.0.0"},
			"timezone": "UTC",
			"days": [%s, %s]
		}`, day, day)
		_, err := ParseAndValidate([]byte(raw))
		if err == nil || !strings.Contains(err.Error(), "duplicate date") {
			t.Fatalf("expected duplicate date error, got: %v", err)
		}
	})

	t.Run("rejects daily_stats with isFinal false", func(t *testing.T) {
		raw := `{
			"schemaVersion": 1,
			"event": "usage_hook.sync",
			"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
			"trigger": "BACKFILL",
			"sentAt": "2026-12-01T00:00Z",
			"device": {"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca", "label": "atlas-4", "androidSdk": 36, "appVersion": "1.0.0"},
			"timezone": "UTC",
			"days": [{
				"date": "2026-11-29",
				"windowStart": "2026-11-29T00:00Z",
				"windowEnd": "2026-11-30T00:00Z",
				"isFinal": false,
				"totalScreenOnMs": 0,
				"totalAppForegroundMs": 0,
				"screenOnCount": 0,
				"unlockCount": 0,
				"apps": [],
				"dataSource": "daily_stats"
			}]
		}`
		if _, err := ParseAndValidate([]byte(raw)); err == nil {
			t.Fatal("expected error for daily_stats with isFinal=false")
		}
	})

	t.Run("normalizes uppercase UUIDs to lowercase", func(t *testing.T) {
		raw := `{
			"schemaVersion": 1,
			"event": "usage_hook.test",
			"syncId": "9F2C1B4A-8C3D-4E51-A210-6C0D8E4B2F11",
			"trigger": "TEST",
			"sentAt": "2026-12-01T21:35:00.120+06:00",
			"device": {
				"id": "7AC7D348-AB68-4240-A7AE-D0311DF64FCA",
				"label": "atlas-4",
				"androidSdk": 37,
				"appVersion": "1.0.0"
			}
		}`
		env, err := ParseAndValidate([]byte(raw))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if env.SyncID != "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11" {
			t.Errorf("SyncID = %q, want lowercase", env.SyncID)
		}
		if env.Device.ID != "7ac7d348-ab68-4240-a7ae-d0311df64fca" {
			t.Errorf("Device.ID = %q, want lowercase", env.Device.ID)
		}
	})
}
