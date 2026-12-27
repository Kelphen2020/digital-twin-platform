package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/inference"
)

const (
	defaultInferenceStale = 30 * time.Second
	maxHeartbeatBytes     = 64 * 1024
)

// SetInferenceProvider attaches the external inference provider health probe
// and the staleness threshold for inference heartbeats (P57.0).
func (s *Server) SetInferenceProvider(provider *inference.Client, staleAfter time.Duration) {
	s.inferenceProvider = provider
	if staleAfter <= 0 {
		staleAfter = defaultInferenceStale
	}
	s.inferenceStale = staleAfter
}

// inferenceHeartbeat is the last heartbeat posted by an inference service.
type inferenceHeartbeat struct {
	Service         string     `json:"service"`
	Version         string     `json:"version"`
	Backend         string     `json:"backend"`
	Model           string     `json:"model"`
	Cameras         []string   `json:"cameras"`
	IntervalSeconds float64    `json:"interval_seconds"`
	FramesTotal     int64      `json:"frames_total"`
	DetectionsTotal int64      `json:"detections_total"`
	IngestedTotal   int64      `json:"ingested_total"`
	LastFrameAt     *time.Time `json:"last_frame_at,omitempty"`
	LastDetectionAt *time.Time `json:"last_detection_at,omitempty"`
	AvgDetectMS     float64    `json:"avg_detect_ms"`
	AvgCycleMS      float64    `json:"avg_cycle_ms"`
	LastError       string     `json:"last_error,omitempty"`
	// Server-side fields filled when the heartbeat is received.
	ReceivedAt *time.Time `json:"received_at,omitempty"`
	AgeSeconds float64    `json:"age_seconds"`
	Stale      bool       `json:"stale"`
	RemoteAddr string     `json:"remote_addr,omitempty"`
}

// handleInferenceHeartbeat is POST /api/inference/heartbeat. It uses the same
// machine auth as /api/ingest/detections (X-Ingest-Token when configured).
func (s *Server) handleInferenceHeartbeat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHeartbeatBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid heartbeat body")
		return
	}
	var hb inferenceHeartbeat
	if err := json.Unmarshal(body, &hb); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	hb.Service = strings.TrimSpace(hb.Service)
	if hb.Service == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "service is required")
		return
	}
	if hb.Backend == "" {
		hb.Backend = "unknown"
	}
	now := time.Now().UTC()
	hb.ReceivedAt = &now
	hb.RemoteAddr = clientIP(r)
	hb.Stale = false
	hb.AgeSeconds = 0
	s.inferenceMu.Lock()
	stored := hb
	s.inferenceHeartbeat = &stored
	s.inferenceMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "received_at": now})
}

// handleInferenceStatus is GET /api/inference/status: the latest inference
// heartbeat (with staleness) + the external provider health probe.
func (s *Server) handleInferenceStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	staleAfter := s.inferenceStale
	if staleAfter <= 0 {
		staleAfter = defaultInferenceStale
	}
	payload := map[string]any{
		"heartbeat_present":   false,
		"heartbeat":           nil,
		"stale_after_seconds": int(staleAfter.Seconds()),
		"expected_classes":    []string{"person", "vehicle", "intrusion", "smoke", "no_helmet"},
		"provider_configured": s.inferenceProvider != nil && s.inferenceProvider.Configured(),
		"provider":            nil,
	}
	s.inferenceMu.Lock()
	if s.inferenceHeartbeat != nil {
		hb := *s.inferenceHeartbeat
		age := time.Since(*hb.ReceivedAt)
		if age < 0 {
			age = 0
		}
		hb.AgeSeconds = roundTo(age.Seconds(), 1)
		hb.Stale = age > staleAfter
		payload["heartbeat_present"] = true
		payload["heartbeat"] = hb
	}
	s.inferenceMu.Unlock()
	if s.inferenceProvider != nil && s.inferenceProvider.Configured() {
		health := s.inferenceProvider.Health(r.Context())
		payload["provider"] = health
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleInferenceProbe is POST /api/inference/probe (admin): actively probe the
// configured external inference provider and return its health.
func (s *Server) handleInferenceProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	if s.inferenceProvider == nil || !s.inferenceProvider.Configured() {
		writeError(w, http.StatusBadRequest, "provider_not_configured",
			"inference provider is not configured (set INFERENCE_PROVIDER_URL)")
		return
	}
	health := s.inferenceProvider.Health(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"provider": health, "configured": true})
}

// roundTo rounds v to the given number of decimal places.
func roundTo(v float64, places int) float64 {
	scale := 1.0
	for i := 0; i < places; i++ {
		scale *= 10
	}
	return float64(int64(v*scale+0.5)) / scale
}
