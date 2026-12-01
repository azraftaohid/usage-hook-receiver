package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/azraftaohid/usage-hook-receiver/internal/config"
	"github.com/azraftaohid/usage-hook-receiver/internal/payload"
	"github.com/azraftaohid/usage-hook-receiver/internal/server"
	"github.com/azraftaohid/usage-hook-receiver/internal/store"
)

const testAPIKey = "test-secret-api-key-12345"

func newTestServer(t *testing.T, maxBody int64) (*httptest.Server, *store.Store) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "usage-hook.db")
	st, err := store.Open(context.Background(), dbPath, "DELETE")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		APIKey:            testAPIKey,
		ListenAddr:        ":0",
		WebhookPath:       "/webhook",
		DBPath:            dbPath,
		MaxBodyBytes:      maxBody,
		SQLiteJournalMode: "DELETE",
		LogLevel:          slog.LevelError,
	}
	h := server.New(cfg, st, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts, st
}

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func assertErrorBodyConcise(t *testing.T, body []byte) string {
	t.Helper()
	var parsed map[string]string
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("expected JSON error body, got %q: %v", string(body), err)
	}
	msg := parsed["error"]
	if msg == "" {
		t.Fatalf("expected non-empty error message in %q", string(body))
	}
	if len([]rune(msg)) > 200 {
		t.Errorf("error message exceeds 200 chars (%d): %q", len([]rune(msg)), msg)
	}
	if strings.Contains(msg, testAPIKey) {
		t.Errorf("error message leaked API key: %q", msg)
	}
	return msg
}

func TestHealthEndpointAndFailure(t *testing.T) {
	ts, _ := newTestServer(t, config.DefaultMaxBodyBytes)
	client := noRedirectClient()

	resp, err := client.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("unexpected health body: %s", body)
	}

	// Method not allowed on POST /health
	respPost, err := client.Post(ts.URL+"/health", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /health: %v", err)
	}
	defer respPost.Body.Close()
	if respPost.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /health status = %d, want 405", respPost.StatusCode)
	}

	// Simulated DB ping failure -> 503
	failingHandler := server.New(config.Config{
		APIKey:       testAPIKey,
		WebhookPath:  "/webhook",
		MaxBodyBytes: 1024,
	}, failingStore{}, nil)
	rec := httptest.NewRecorder()
	failingHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("failing /health status = %d, want 503", rec.Code)
	}
	assertErrorBodyConcise(t, rec.Body.Bytes())
}

type failingStore struct{}

func (failingStore) Ping(context.Context) error { return errors.New("db down") }
func (failingStore) IngestTest(context.Context, *payload.Envelope) (store.IngestResult, error) {
	return store.IngestResult{}, errors.New("boom")
}
func (failingStore) IngestSync(context.Context, *payload.Envelope) (store.IngestResult, error) {
	return store.IngestResult{}, errors.New("boom")
}

func TestAuthContentTypeLimitsAndNoRedirects(t *testing.T) {
	ts, _ := newTestServer(t, 512) // Small limit for 413 test
	client := noRedirectClient()

	validTestPayload := `{
		"schemaVersion": 1,
		"event": "usage_hook.test",
		"syncId": "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11",
		"trigger": "TEST",
		"sentAt": "2026-12-01T21:35:00.120+06:00",
		"device": {
			"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca",
			"label": "atlas-4",
			"androidSdk": 37,
			"appVersion": "1.0.0"
		}
	}`

	t.Run("missing API key returns 401", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook", strings.NewReader(validTestPayload))
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (%s)", resp.StatusCode, body)
		}
		assertErrorBodyConcise(t, body)
	})

	t.Run("wrong API key returns 401", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook", strings.NewReader(validTestPayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "wrong-key")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
		assertErrorBodyConcise(t, body)
	})

	t.Run("wrong method returns 405", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/webhook", nil)
		req.Header.Set("X-API-Key", testAPIKey)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", resp.StatusCode)
		}
		if resp.Header.Get("Allow") != http.MethodPost {
			t.Errorf("Allow = %q, want POST", resp.Header.Get("Allow"))
		}
	})

	t.Run("wrong Content-Type returns 415", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook", strings.NewReader(validTestPayload))
		req.Header.Set("X-API-Key", testAPIKey)
		req.Header.Set("Content-Type", "text/plain")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415 (%s)", resp.StatusCode, body)
		}
		assertErrorBodyConcise(t, body)
	})

	t.Run("oversized body returns 413", func(t *testing.T) {
		oversized := `{"pad":"` + strings.Repeat("a", 1024) + `"}`
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook", strings.NewReader(oversized))
		req.Header.Set("X-API-Key", testAPIKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (%s)", resp.StatusCode, body)
		}
		assertErrorBodyConcise(t, body)
	})

	t.Run("mismatched X-UsageHook-Delivery-Id returns 400", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook", strings.NewReader(validTestPayload))
		req.Header.Set("X-API-Key", testAPIKey)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("X-UsageHook-Delivery-Id", "11111111-1111-4111-8111-111111111111")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (%s)", resp.StatusCode, body)
		}
		assertErrorBodyConcise(t, body)
	})

	t.Run("no 3xx redirects on trailing slash or double slash paths", func(t *testing.T) {
		for _, path := range []string{"/webhook/", "//webhook", "/unknown", "/"} {
			req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(validTestPayload))
			req.Header.Set("X-API-Key", testAPIKey)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("path %q: %v", path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				t.Fatalf("path %q emitted 3xx redirect (%d)", path, resp.StatusCode)
			}
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("path %q status = %d, want 404", path, resp.StatusCode)
			}
		}
	})
}

func TestEndToEndWebhookSpecPayloads(t *testing.T) {
	ts, st := newTestServer(t, config.DefaultMaxBodyBytes)
	client := noRedirectClient()

	post := func(body string, deliveryID string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/webhook", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-API-Key", testAPIKey)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		if deliveryID != "" {
			req.Header.Set("X-UsageHook-Delivery-Id", deliveryID)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}

	// 1. Test ping (Spec 6.3)
	testBody := `{
		"schemaVersion": 1,
		"event": "usage_hook.test",
		"syncId": "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11",
		"trigger": "TEST",
		"sentAt": "2026-12-01T21:35:00.120+06:00",
		"device": {
			"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca",
			"label": "atlas-4",
			"androidSdk": 37,
			"appVersion": "1.0.0"
		}
	}`
	resp, raw := post(testBody, "9f2c1b4a-8c3d-4e51-a210-6c0d8e4b2f11")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test ping status = %d, body = %s", resp.StatusCode, raw)
	}

	// 2. Partial sync (Spec 6.1) with unknown additive field for forward compatibility
	partialBody := `{
		"schemaVersion": 1,
		"event": "usage_hook.sync",
		"syncId": "580de7b6-7d86-4af4-bc6b-4005fda7d189",
		"trigger": "MANUAL",
		"sentAt": "2026-12-01T21:33:42.824+06:00",
		"futureExtension": "ignored",
		"device": {
			"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca",
			"label": "atlas-4",
			"androidSdk": 37,
			"appVersion": "1.0.0"
		},
		"timezone": "Asia/Dhaka",
		"days": [
			{
				"date": "2026-12-01",
				"windowStart": "2026-12-01T00:00+06:00",
				"windowEnd": "2026-12-01T21:33:42.791+06:00",
				"isFinal": false,
				"totalScreenOnMs": 12489841,
				"totalAppForegroundMs": 10289646,
				"screenOnCount": 83,
				"unlockCount": 60,
				"apps": [
					{
						"packageName": "com.google.android.youtube",
						"appName": "YouTube",
						"foregroundMs": 2602912,
						"launchCount": 6,
						"lastUsedAt": "2026-12-01T20:22:42.502+06:00",
						"isLaunchable": true
					},
					{
						"packageName": "com.google.android.apps.wellbeing",
						"appName": "Digital Wellbeing",
						"foregroundMs": 159781,
						"launchCount": 17,
						"lastUsedAt": "2026-12-01T20:15:30.899+06:00",
						"isLaunchable": false
					}
				],
				"dataSource": "events"
			}
		]
	}`
	resp, raw = post(partialBody, "580de7b6-7d86-4af4-bc6b-4005fda7d189")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("partial sync status = %d, body = %s", resp.StatusCode, raw)
	}

	// 3. Replaying identical syncId returns 200 with duplicate: true
	resp, raw = post(partialBody, "580de7b6-7d86-4af4-bc6b-4005fda7d189")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("duplicate sync status = %d, body = %s", resp.StatusCode, raw)
	}
	var dupResp map[string]any
	if err := json.Unmarshal(raw, &dupResp); err != nil || dupResp["duplicate"] != true {
		t.Fatalf("expected duplicate=true, got %s", raw)
	}

	// 4. Backfill batch (Spec 6.2) with daily_stats + events
	backfillBody := `{
		"schemaVersion": 1,
		"event": "usage_hook.sync",
		"syncId": "3b9b63d7-437a-461f-98fe-9fe6a91ec6c8",
		"trigger": "BACKFILL",
		"sentAt": "2026-12-01T21:34:53.173+06:00",
		"device": {
			"id": "7ac7d348-ab68-4240-a7ae-d0311df64fca",
			"label": "atlas-4",
			"androidSdk": 37,
			"appVersion": "1.0.0"
		},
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
					{
						"packageName": "com.google.android.youtube",
						"appName": "YouTube",
						"foregroundMs": 3600000,
						"launchCount": 0,
						"lastUsedAt": "2026-11-20T22:15:00+06:00",
						"isLaunchable": true
					}
				],
				"dataSource": "daily_stats"
			},
			{
				"date": "2026-11-29",
				"windowStart": "2026-11-29T00:00+06:00",
				"windowEnd": "2026-11-30T00:00+06:00",
				"isFinal": true,
				"totalScreenOnMs": 14591971,
				"totalAppForegroundMs": 8162762,
				"screenOnCount": 66,
				"unlockCount": 43,
				"apps": [
					{
						"packageName": "com.google.android.youtube",
						"appName": "YouTube",
						"foregroundMs": 5056809,
						"launchCount": 9,
						"lastUsedAt": "2026-11-29T23:28:32.230+06:00",
						"isLaunchable": true
					},
					{
						"packageName": "com.reddit.frontpage",
						"appName": "Reddit",
						"foregroundMs": 3105953,
						"launchCount": 24,
						"lastUsedAt": "2026-11-29T22:21:16.692+06:00",
						"isLaunchable": true
					}
				],
				"dataSource": "events"
			}
		]
	}`
	resp, raw = post(backfillBody, "3b9b63d7-437a-461f-98fe-9fe6a91ec6c8")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("backfill sync status = %d, body = %s", resp.StatusCode, raw)
	}

	// Verify 3 days stored in v_daily_usage and 3 deliveries in sync_deliveries.
	var dayCnt, delCnt int
	if err := st.DB().QueryRow("SELECT COUNT(*) FROM v_daily_usage").Scan(&dayCnt); err != nil || dayCnt != 3 {
		t.Fatalf("v_daily_usage count = %d (err=%v), want 3", dayCnt, err)
	}
	if err := st.DB().QueryRow("SELECT COUNT(*) FROM sync_deliveries").Scan(&delCnt); err != nil || delCnt != 3 {
		t.Fatalf("sync_deliveries count = %d (err=%v), want 3", delCnt, err)
	}
}
