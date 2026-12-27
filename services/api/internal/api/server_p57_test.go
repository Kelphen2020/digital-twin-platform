package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/inference"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

func newP57Server(t *testing.T, ingestToken string) (*httptest.Server, *api.Server) {
	t.Helper()
	memory := store.NewMemory(3000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, ingestToken)
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetInferenceProvider(nil, 30*time.Second)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		ts.Close()
		server.WaitForExports()
	})
	return ts, server
}

func postHeartbeat(t *testing.T, url, token string, payload any) (int, string) {
	t.Helper()
	var reader io.Reader
	if raw, ok := payload.(string); ok {
		reader = strings.NewReader(raw)
	} else {
		encoded, _ := json.Marshal(payload)
		reader = strings.NewReader(string(encoded))
	}
	req, err := http.NewRequest(http.MethodPost, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Ingest-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post heartbeat: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestInferenceHeartbeatAndStatus(t *testing.T) {
	ts, server := newP57Server(t, "")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// Before any heartbeat.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/inference/status", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("status before heartbeat: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"heartbeat_present":false`) || !strings.Contains(string(body), `"provider_configured":false`) {
		t.Fatalf("unexpected initial status: %s", body)
	}
	if !strings.Contains(string(body), `"expected_classes":["person","vehicle","intrusion","smoke","no_helmet"]`) {
		t.Fatalf("expected classes missing: %s", body)
	}

	now := time.Now().UTC()
	code, resp := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "", map[string]any{
		"service": "dtp-inference", "version": "0.1.0", "backend": "motion", "model": "foreground-v1",
		"cameras": []string{"cam_001"}, "interval_seconds": 2.0,
		"frames_total": 12, "detections_total": 3, "ingested_total": 2,
		"last_frame_at": now.Format(time.RFC3339), "avg_detect_ms": 12.5, "avg_cycle_ms": 800.0,
	})
	if code != http.StatusOK || !strings.Contains(resp, `"ok":true`) {
		t.Fatalf("heartbeat: %d %s", code, resp)
	}

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/inference/status", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("status: %d %s", status, body)
	}
	var parsed struct {
		HeartbeatPresent   bool `json:"heartbeat_present"`
		ProviderConfigured bool `json:"provider_configured"`
		StaleAfterSeconds  int  `json:"stale_after_seconds"`
		Heartbeat          struct {
			Service         string     `json:"service"`
			Backend         string     `json:"backend"`
			Model           string     `json:"model"`
			Cameras         []string   `json:"cameras"`
			FramesTotal     int64      `json:"frames_total"`
			DetectionsTotal int64      `json:"detections_total"`
			IngestedTotal   int64      `json:"ingested_total"`
			AvgDetectMS     float64    `json:"avg_detect_ms"`
			Stale           bool       `json:"stale"`
			AgeSeconds      float64    `json:"age_seconds"`
			RemoteAddr      string     `json:"remote_addr"`
			ReceivedAt      *time.Time `json:"received_at"`
		} `json:"heartbeat"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !parsed.HeartbeatPresent || parsed.ProviderConfigured || parsed.StaleAfterSeconds != 30 {
		t.Fatalf("unexpected status flags: %+v (%s)", parsed, body)
	}
	if parsed.Heartbeat.Service != "dtp-inference" || parsed.Heartbeat.Backend != "motion" ||
		parsed.Heartbeat.FramesTotal != 12 || parsed.Heartbeat.IngestedTotal != 2 ||
		parsed.Heartbeat.AvgDetectMS != 12.5 || parsed.Heartbeat.Stale ||
		len(parsed.Heartbeat.Cameras) != 1 || parsed.Heartbeat.ReceivedAt == nil {
		t.Fatalf("heartbeat fields wrong: %+v", parsed.Heartbeat)
	}
	if parsed.Heartbeat.RemoteAddr == "" {
		t.Fatalf("remote_addr not recorded: %+v", parsed.Heartbeat)
	}

	// Staleness: shrink the threshold and wait.
	server.SetInferenceProvider(nil, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/inference/status", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"stale":true`) || !strings.Contains(string(body), `"stale_after_seconds":0`) {
		t.Fatalf("expected stale heartbeat: %d %.400s", status, body)
	}

	// Bad bodies.
	if code, _ := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "", "{not-json"); code != http.StatusBadRequest {
		t.Fatalf("invalid JSON heartbeat should be 400, got %d", code)
	}
	if code, _ := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "", map[string]any{"backend": "motion"}); code != http.StatusBadRequest {
		t.Fatalf("missing service heartbeat should be 400, got %d", code)
	}
}

func TestInferenceHeartbeatIngestToken(t *testing.T) {
	ts, _ := newP57Server(t, "s3cret-ingest")
	payload := map[string]any{"service": "dtp-inference", "backend": "motion"}
	if code, body := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "", payload); code != http.StatusUnauthorized || !strings.Contains(body, "ingest_unauthorized") {
		t.Fatalf("heartbeat without token should be 401, got %d %s", code, body)
	}
	if code, body := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "wrong", payload); code != http.StatusUnauthorized {
		t.Fatalf("heartbeat with wrong token should be 401, got %d %s", code, body)
	}
	if code, body := postHeartbeat(t, ts.URL+"/api/inference/heartbeat", "s3cret-ingest", payload); code != http.StatusOK {
		t.Fatalf("heartbeat with ingest token: %d %s", code, body)
	}
}

func TestInferenceProviderHealthAndProbe(t *testing.T) {
	ts, server := newP57Server(t, "")
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// No provider configured: probe is 400, status says not configured.
	if status, body := authorized(t, http.MethodPost, ts.URL+"/api/inference/probe", admin, nil); status != http.StatusBadRequest || !strings.Contains(string(body), "provider_not_configured") {
		t.Fatalf("probe without provider: %d %s", status, body)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/inference/probe", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer probe should be 403, got %d", status)
	}

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","service":"dtp-inference","version":"0.1.0","backend":"motion","model":"foreground-v1","cameras":["cam_001"]}`))
	}))
	server.SetInferenceProvider(inference.NewClient(provider.URL, "", time.Second), time.Hour)

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/inference/status", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("status with provider: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"provider_configured":true`) || !strings.Contains(string(body), `"reachable":true`) ||
		!strings.Contains(string(body), `"backend":"motion"`) {
		t.Fatalf("provider health not merged into status: %s", body)
	}

	status, body = authorized(t, http.MethodPost, ts.URL+"/api/inference/probe", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"reachable":true`) || !strings.Contains(string(body), `"service":"dtp-inference"`) {
		t.Fatalf("probe admin: %d %s", status, body)
	}

	// Provider goes away → still 200 with reachable=false.
	provider.Close()
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/inference/probe", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"reachable":false`) {
		t.Fatalf("probe unreachable provider: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/inference/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"reachable":false`) {
		t.Fatalf("status unreachable provider: %d %s", status, body)
	}
}
