package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/azraftaohid/usage-hook-receiver/internal/config"
	"github.com/azraftaohid/usage-hook-receiver/internal/payload"
	"github.com/azraftaohid/usage-hook-receiver/internal/store"
)

const maxErrorMessageLen = 200

// Store defines the persistence operations required by the HTTP server.
type Store interface {
	Ping(ctx context.Context) error
	IngestTest(ctx context.Context, env *payload.Envelope) (store.IngestResult, error)
	IngestSync(ctx context.Context, env *payload.Envelope) (store.IngestResult, error)
}

// Server handles incoming HTTP requests with exact path matching and zero 3xx redirects.
type Server struct {
	cfg        config.Config
	apiKeyHash [32]byte
	store      Store
	logger     *slog.Logger
}

// New creates an HTTP handler for the Usage Hook Receiver.
func New(cfg config.Config, st Store, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &Server{
		cfg:        cfg,
		apiKeyHash: sha256.Sum256([]byte(cfg.APIKey)),
		store:      st,
		logger:     logger,
	}
}

// ServeHTTP dispatches requests by exact URL path so Go's ServeMux path-cleaning
// 301 redirects can never occur.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		s.handleHealth(w, r)
	case s.cfg.WebhookPath:
		s.handleWebhook(w, r)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	if err := s.store.Ping(ctx); err != nil {
		s.logger.Error("health check failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if !s.authenticate(r) {
		s.logger.Warn("webhook authentication failed",
			"path", r.URL.Path,
			"remote_addr", r.RemoteAddr,
		)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	if !isJSONContentType(r.Header.Get("Content-Type")) {
		s.rejectWebhook(w, r, http.StatusUnsupportedMediaType, "unsupported media type: expected application/json")
		return
	}

	limitedBody := http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
	body, err := io.ReadAll(limitedBody)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.rejectWebhook(w, r, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			s.rejectWebhook(w, r, http.StatusRequestTimeout, "request body read timeout")
			return
		}
		s.rejectWebhook(w, r, http.StatusBadRequest, "failed to read request body")
		return
	}

	env, err := payload.ParseAndValidate(body)
	if err != nil {
		if payload.IsValidationError(err) {
			s.rejectWebhook(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.rejectWebhook(w, r, http.StatusBadRequest, "invalid request payload")
		return
	}

	if vals := r.Header.Values("X-UsageHook-Delivery-Id"); len(vals) > 0 {
		if len(vals) != 1 || !strings.EqualFold(vals[0], env.SyncID) {
			s.rejectWebhook(w, r, http.StatusBadRequest, "X-UsageHook-Delivery-Id header does not match syncId")
			return
		}
	}

	var res store.IngestResult
	switch env.Event {
	case payload.EventTest:
		res, err = s.store.IngestTest(r.Context(), env)
	case payload.EventSync:
		res, err = s.store.IngestSync(r.Context(), env)
	default:
		s.rejectWebhook(w, r, http.StatusBadRequest, "unsupported event")
		return
	}
	if err != nil {
		s.logger.Error("failed to persist webhook delivery",
			"sync_id", env.SyncID,
			"event", env.Event,
			"trigger", env.Trigger,
			"device_id", env.Device.ID,
			"duration_ms", time.Since(start).Milliseconds(),
			"error", err,
		)
		writeError(w, http.StatusInternalServerError, "failed to store webhook payload")
		return
	}

	s.logger.Info("webhook ingested",
		"sync_id", env.SyncID,
		"event", env.Event,
		"trigger", env.Trigger,
		"device_id", env.Device.ID,
		"days_count", len(env.Days),
		"days_applied", res.DaysApplied,
		"days_skipped", res.DaysSkipped,
		"duplicate", res.Duplicate,
		"duration_ms", time.Since(start).Milliseconds(),
	)

	resp := map[string]any{
		"status":    "ok",
		"event":     env.Event,
		"syncId":    env.SyncID,
		"duplicate": res.Duplicate,
	}
	if env.Event == payload.EventSync {
		resp["daysApplied"] = res.DaysApplied
		resp["daysSkipped"] = res.DaysSkipped
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) authenticate(r *http.Request) bool {
	vals := r.Header.Values("X-API-Key")
	if len(vals) != 1 {
		return false
	}
	provided := vals[0]
	providedHash := sha256.Sum256([]byte(provided))
	if subtle.ConstantTimeCompare(providedHash[:], s.apiKeyHash[:]) != 1 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.cfg.APIKey)) == 1
}

func (s *Server) rejectWebhook(w http.ResponseWriter, r *http.Request, status int, reason string) {
	clean := sanitizeErrorMessage(reason)
	s.logger.Warn("webhook request rejected",
		"status", status,
		"path", r.URL.Path,
		"remote_addr", r.RemoteAddr,
		"reason", clean,
	)
	writeJSON(w, status, map[string]string{"error": clean})
}

func isJSONContentType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "application/json")
}

func writeError(w http.ResponseWriter, status int, msg string) {
	clean := sanitizeErrorMessage(msg)
	writeJSON(w, status, map[string]string{"error": clean})
}

func sanitizeErrorMessage(msg string) string {
	clean := strings.Join(strings.Fields(msg), " ")
	if clean == "" {
		return "request failed"
	}
	runes := []rune(clean)
	if len(runes) > maxErrorMessageLen {
		return string(runes[:maxErrorMessageLen])
	}
	return clean
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
