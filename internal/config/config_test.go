package config

import (
	"log/slog"
	"testing"
)

func TestLoadFromEnvValidationAndDefaults(t *testing.T) {
	t.Run("missing API_KEY fails fast", func(t *testing.T) {
		_, err := Load(func(string) string { return "" })
		if err == nil {
			t.Fatal("expected error when API_KEY is missing")
		}
	})

	t.Run("whitespace API_KEY fails fast", func(t *testing.T) {
		_, err := Load(func(k string) string {
			if k == "API_KEY" {
				return "   \t  "
			}
			return ""
		})
		if err == nil {
			t.Fatal("expected error when API_KEY is whitespace")
		}
	})

	t.Run("trims leading and trailing whitespace from API_KEY", func(t *testing.T) {
		cfg, err := Load(func(k string) string {
			if k == "API_KEY" {
				return "  \t super-secret-key \r\n "
			}
			return ""
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.APIKey != "super-secret-key" {
			t.Errorf("APIKey = %q, want %q", cfg.APIKey, "super-secret-key")
		}
	})

	t.Run("defaults applied with valid API_KEY", func(t *testing.T) {
		cfg, err := Load(func(k string) string {
			if k == "API_KEY" {
				return "super-secret-key"
			}
			return ""
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.ListenAddr != DefaultListenAddr {
			t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
		}
		if cfg.WebhookPath != DefaultWebhookPath {
			t.Errorf("WebhookPath = %q, want %q", cfg.WebhookPath, DefaultWebhookPath)
		}
		if cfg.DBPath != DefaultDBPath {
			t.Errorf("DBPath = %q, want %q", cfg.DBPath, DefaultDBPath)
		}
		if cfg.MaxBodyBytes != DefaultMaxBodyBytes {
			t.Errorf("MaxBodyBytes = %d, want %d", cfg.MaxBodyBytes, DefaultMaxBodyBytes)
		}
		if cfg.SQLiteJournalMode != "DELETE" {
			t.Errorf("SQLiteJournalMode = %q, want DELETE", cfg.SQLiteJournalMode)
		}
		if cfg.LogLevel != slog.LevelInfo {
			t.Errorf("LogLevel = %v, want info", cfg.LogLevel)
		}
	})

	t.Run("valid overrides", func(t *testing.T) {
		env := map[string]string{
			"API_KEY":             "secret",
			"LISTEN_ADDR":         "127.0.0.1:9090",
			"WEBHOOK_PATH":        "/ingest/usage",
			"DB_PATH":             "/tmp/test.db",
			"MAX_BODY_BYTES":      "1048576",
			"SQLITE_JOURNAL_MODE": "truncate",
			"LOG_LEVEL":           "debug",
		}
		cfg, err := Load(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.WebhookPath != "/ingest/usage" || cfg.MaxBodyBytes != 1048576 || cfg.SQLiteJournalMode != "TRUNCATE" || cfg.LogLevel != slog.LevelDebug {
			t.Fatalf("unexpected config: %+v", cfg)
		}
	})

	t.Run("invalid values rejected", func(t *testing.T) {
		cases := []map[string]string{
			{"API_KEY": "k", "WEBHOOK_PATH": "webhook"},
			{"API_KEY": "k", "WEBHOOK_PATH": "/health"},
			{"API_KEY": "k", "MAX_BODY_BYTES": "0"},
			{"API_KEY": "k", "MAX_BODY_BYTES": "-10"},
			{"API_KEY": "k", "MAX_BODY_BYTES": "abc"},
			{"API_KEY": "k", "SQLITE_JOURNAL_MODE": "MEMORY"},
			{"API_KEY": "k", "LOG_LEVEL": "verbose"},
		}
		for i, env := range cases {
			if _, err := Load(func(k string) string { return env[k] }); err == nil {
				t.Errorf("case %d (%v): expected error, got nil", i, env)
			}
		}
	})
}
