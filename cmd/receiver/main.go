package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/azraftaohid/usage-hook-receiver/internal/config"
	"github.com/azraftaohid/usage-hook-receiver/internal/server"
	"github.com/azraftaohid/usage-hook-receiver/internal/store"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe local /health endpoint and exit 0 on 200 OK")
	flag.Parse()

	if *healthcheck {
		if err := runHealthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "usage-hook-receiver fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))

	initCtx, initCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer initCancel()

	st, err := store.Open(initCtx, cfg.DBPath, cfg.SQLiteJournalMode)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.Error("error closing sqlite store", "error", closeErr)
		}
	}()

	handler := server.New(cfg, st, logger)
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      25 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddr, err)
	}

	logger.Info("usage-hook-receiver started",
		"listen_addr", ln.Addr().String(),
		"webhook_path", cfg.WebhookPath,
		"db_path", cfg.DBPath,
		"sqlite_journal_mode", cfg.SQLiteJournalMode,
		"max_body_bytes", cfg.MaxBodyBytes,
	)

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpServer.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			return fmt.Errorf("http server error: %w", serveErr)
		}
		return nil
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown failed: %w", err)
		}
		logger.Info("usage-hook-receiver stopped cleanly")
		return nil
	}
}

func runHealthcheck() error {
	targetURL := strings.TrimSpace(os.Getenv("HEALTHCHECK_URL"))
	if targetURL == "" {
		addr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
		if addr == "" {
			addr = config.DefaultListenAddr
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return fmt.Errorf("parse LISTEN_ADDR %q: %w", addr, err)
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		targetURL = fmt.Sprintf("http://%s/health", net.JoinHostPort(host, port))
	}

	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Get(targetURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d from %s", resp.StatusCode, targetURL)
	}
	return nil
}
