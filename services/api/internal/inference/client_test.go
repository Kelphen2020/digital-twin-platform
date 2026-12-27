package inference_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/inference"
)

func TestHealthReachable(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"dtp-inference","version":"0.1.0","backend":"motion","model":"foreground-v1","cameras":["cam_001","cam_002"]}`))
	}))
	defer server.Close()

	client := inference.NewClient(server.URL+"/", "tok-1", 2*time.Second)
	if !client.Configured() || client.Endpoint() != server.URL {
		t.Fatalf("client config wrong: configured=%v endpoint=%q", client.Configured(), client.Endpoint())
	}
	health := client.Health(context.Background())
	if !health.Reachable || health.Error != "" {
		t.Fatalf("expected reachable: %+v", health)
	}
	if health.Service != "dtp-inference" || health.Backend != "motion" || health.Model != "foreground-v1" ||
		health.Version != "0.1.0" || len(health.Cameras) != 2 {
		t.Fatalf("health payload wrong: %+v", health)
	}
	if health.Endpoint != server.URL || health.CheckedAt.IsZero() || health.LatencyMS < 0 {
		t.Fatalf("health metadata wrong: %+v", health)
	}
	if gotAuth != "Bearer tok-1" {
		t.Fatalf("token not sent: %q", gotAuth)
	}
}

func TestHealthEndpointWithSuffix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","service":"custom","backend":"yolo","model":"yolov8n"}`))
	}))
	defer server.Close()
	client := inference.NewClient(server.URL+"/health", "", 2*time.Second)
	health := client.Health(context.Background())
	if !health.Reachable || health.Service != "custom" || health.Backend != "yolo" {
		t.Fatalf("endpoint with /health suffix failed: %+v", health)
	}
}

func TestHealthFailures(t *testing.T) {
	// HTTP error.
	errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer errServer.Close()
	if h := inference.NewClient(errServer.URL, "", time.Second).Health(context.Background()); h.Reachable || h.Error == "" || !strings.Contains(h.Error, "HTTP") {
		t.Fatalf("expected HTTP error: %+v", h)
	}

	// Invalid JSON.
	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer badJSON.Close()
	if h := inference.NewClient(badJSON.URL, "", time.Second).Health(context.Background()); h.Reachable || !strings.Contains(h.Error, "invalid JSON") {
		t.Fatalf("expected invalid JSON error: %+v", h)
	}

	// Unreachable.
	if h := inference.NewClient("http://127.0.0.1:1", "", 300*time.Millisecond).Health(context.Background()); h.Reachable || h.Error == "" {
		t.Fatalf("expected unreachable error: %+v", h)
	}

	// Not configured / nil client must not panic.
	var nilClient *inference.Client
	if nilClient.Configured() || nilClient.Endpoint() != "" {
		t.Fatal("nil client should report not configured")
	}
	if h := nilClient.Health(context.Background()); h.Reachable || !strings.Contains(h.Error, "not configured") {
		t.Fatalf("nil client health: %+v", h)
	}
	empty := inference.NewClient("", "", time.Second)
	if empty.Configured() {
		t.Fatal("empty endpoint should not be configured")
	}
	if h := empty.Health(context.Background()); h.Reachable || !strings.Contains(h.Error, "not configured") {
		t.Fatalf("empty endpoint health: %+v", h)
	}
}

func TestHealthTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()
	client := inference.NewClient(server.URL, "", 60*time.Millisecond)
	health := client.Health(context.Background())
	if health.Reachable || health.Error == "" {
		t.Fatalf("expected timeout error: %+v", health)
	}
}
