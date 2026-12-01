package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

const (
	DefaultListenAddr        = ":8080"
	DefaultWebhookPath       = "/webhook"
	DefaultDBPath            = "/data/usage-hook.db"
	DefaultMaxBodyBytes      = 2 * 1024 * 1024 // 2 MiB
	DefaultSQLiteJournalMode = "DELETE"
	DefaultLogLevel          = "info"
)

// Config holds runtime configuration loaded from environment variables.
type Config struct {
	APIKey            string
	ListenAddr        string
	WebhookPath       string
	DBPath            string
	MaxBodyBytes      int64
	SQLiteJournalMode string
	LogLevel          slog.Level
}

// LoadFromEnv parses and validates configuration from environment variables.
// It fails fast if API_KEY is missing or empty.
func LoadFromEnv() (Config, error) {
	return Load(os.Getenv)
}

// Load parses and validates configuration using the supplied lookup function.
func Load(getenv func(string) string) (Config, error) {
	apiKey := strings.TrimSpace(getenv("API_KEY"))
	if apiKey == "" {
		return Config{}, errors.New("API_KEY environment variable is required and must not be empty")
	}

	listenAddr := strings.TrimSpace(getenv("LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = DefaultListenAddr
	}

	webhookPath := strings.TrimSpace(getenv("WEBHOOK_PATH"))
	if webhookPath == "" {
		webhookPath = DefaultWebhookPath
	}
	if !strings.HasPrefix(webhookPath, "/") {
		return Config{}, fmt.Errorf("WEBHOOK_PATH must start with '/': %q", webhookPath)
	}
	if webhookPath == "/health" {
		return Config{}, errors.New("WEBHOOK_PATH must not conflict with /health")
	}

	dbPath := strings.TrimSpace(getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = DefaultDBPath
	}

	maxBodyBytes := int64(DefaultMaxBodyBytes)
	if raw := strings.TrimSpace(getenv("MAX_BODY_BYTES")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("MAX_BODY_BYTES must be a positive integer: %q", raw)
		}
		maxBodyBytes = n
	}

	journalMode := strings.ToUpper(strings.TrimSpace(getenv("SQLITE_JOURNAL_MODE")))
	if journalMode == "" {
		journalMode = DefaultSQLiteJournalMode
	}
	switch journalMode {
	case "DELETE", "TRUNCATE", "WAL":
	default:
		return Config{}, fmt.Errorf("SQLITE_JOURNAL_MODE must be one of DELETE, TRUNCATE, WAL: %q", journalMode)
	}

	logLevelStr := strings.ToLower(strings.TrimSpace(getenv("LOG_LEVEL")))
	if logLevelStr == "" {
		logLevelStr = DefaultLogLevel
	}
	var logLevel slog.Level
	switch logLevelStr {
	case "debug":
		logLevel = slog.LevelDebug
	case "info":
		logLevel = slog.LevelInfo
	case "warn", "warning":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		return Config{}, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error: %q", logLevelStr)
	}

	return Config{
		APIKey:            apiKey,
		ListenAddr:        listenAddr,
		WebhookPath:       webhookPath,
		DBPath:            dbPath,
		MaxBodyBytes:      maxBodyBytes,
		SQLiteJournalMode: journalMode,
		LogLevel:          logLevel,
	}, nil
}
