package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/media"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

// newP53Server builds an API with a media gateway and a legacy HLS directory.
func newP53Server(t *testing.T) (*httptest.Server, *media.Gateway) {
	t.Helper()
	return newP53ServerWithConfig(t, media.Config{HLSRoot: t.TempDir()})
}

func newP53ServerWithConfig(t *testing.T, cfg media.Config) (*httptest.Server, *media.Gateway) {
	t.Helper()
	memory := store.NewMemory(2000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	gw := media.New(cfg)
	legacy := t.TempDir()
	// A tiny valid playlist so the legacy route can be tested without make_hls.sh.
	if err := os.WriteFile(filepath.Join(legacy, "test.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:3\n"), 0o644); err != nil {
		t.Fatalf("write legacy playlist: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetMediaGateway(gw)
	server.SetLegacyHLS(legacy)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(gw.Close)
	return ts, gw
}

// P53: saving a source points stream_url at the gateway playlist and starts the worker.
func TestCameraSourceLifecycle(t *testing.T) {
	ts, gw := newP53Server(t)
	admin := login(t, ts, "admin", "Admin@123456")

	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusOK {
		t.Fatalf("set source: %d %s", status, body)
	}
	var payload struct {
		Camera struct {
			ID             string  `json:"id"`
			SourceURL      string  `json:"source_url"`
			SourceProtocol string  `json:"source_protocol"`
			StreamURL      *string `json:"stream_url"`
		} `json:"camera"`
		Media struct {
			State string `json:"state"`
		} `json:"media"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Camera.SourceProtocol != "test" || payload.Camera.SourceURL != "testsrc2" {
		t.Fatalf("source not saved: %+v", payload.Camera)
	}
	if payload.Camera.StreamURL == nil || *payload.Camera.StreamURL != "/hls/cam_001/index.m3u8" {
		t.Fatalf("stream_url should point at the gateway playlist: %+v", payload.Camera)
	}
	if gw.Available() {
		if payload.Warning != "" {
			t.Fatalf("unexpected warning with ffmpeg available: %q", payload.Warning)
		}
		if payload.Media.State == "idle" {
			t.Fatalf("worker should be starting after set: %+v", payload.Media)
		}
	} else if payload.Warning == "" {
		t.Fatal("expected a warning when ffmpeg is unavailable")
	}

	// Status lists the camera and its source (never a raw credential).
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/media/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"camera_id":"cam_001"`) {
		t.Fatalf("media status: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"ffmpeg_available":`) {
		t.Fatalf("status must report ffmpeg availability: %s", body)
	}

	// Credential-bearing RTSP source is redacted in status output.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_002/source", admin, map[string]any{
		"source_protocol": "rtsp",
		"source_url":      "rtsp://admin:secret@10.0.0.9:554/live",
	})
	if status != http.StatusOK {
		t.Fatalf("set rtsp source: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/media/status", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("status: %d", status)
	}
	if strings.Contains(string(body), "secret@") {
		t.Fatalf("status leaked a raw credential: %s", body)
	}
	if !strings.Contains(string(body), `rtsp://admin:***@10.0.0.9:554/live`) {
		t.Fatalf("expected redacted source in status: %s", body)
	}

	// Restart works for a configured camera when ffmpeg is available; without
	// ffmpeg the API correctly reports 503 media_unavailable (CI has no ffmpeg).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/source/restart", admin, nil)
	if gw.Available() {
		if status != http.StatusOK {
			t.Fatalf("restart: %d %s", status, body)
		}
	} else if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "media_unavailable") {
		t.Fatalf("restart without ffmpeg should be 503 media_unavailable, got %d %s", status, body)
	}

	// Clearing removes the source and restores an empty stream_url.
	status, body = authorized(t, http.MethodDelete, ts.URL+"/api/cameras/cam_001/source", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("clear source: %d %s", status, body)
	}
	if strings.Contains(string(body), `"source_protocol":"test"`) {
		t.Fatalf("source should be cleared: %s", body)
	}
	if strings.Contains(string(body), `/hls/cam_001/index.m3u8`) {
		t.Fatalf("stream_url should be cleared: %s", body)
	}
}

// P53: input validation and permissions.
func TestCameraSourceValidation(t *testing.T) {
	ts, _ := newP53Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	cases := []map[string]any{
		{"source_protocol": "ftp", "source_url": "ftp://x/y"},
		{"source_protocol": "rtsp", "source_url": ""},
		{"source_protocol": "rtsp", "source_url": "http://not-rtsp/x"},
		{"source_protocol": "hls", "source_url": "ftp://x/y.m3u8"},
		{"source_protocol": "file", "source_url": "/tmp/x.mp4"},
	}
	for i, body := range cases {
		status, resp := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, body)
		if status != http.StatusBadRequest {
			t.Fatalf("case %d should be 400, got %d: %s", i, status, resp)
		}
	}
	// Viewer cannot change the source.
	status, _ := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", viewer, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusForbidden {
		t.Fatalf("viewer should be 403, got %d", status)
	}
	// Restart without a configured source is a 400.
	status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_003/source/restart", admin, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("restart without source should be 400, got %d", status)
	}
	// Unknown camera is 404.
	status, _ = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_missing/source", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusNotFound {
		t.Fatalf("unknown camera should be 404, got %d", status)
	}
}

// P53: the media probe endpoint inspects a source (ffmpeg required for success).
func TestMediaProbeEndpoint(t *testing.T) {
	ts, gw := newP53Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/media/probe", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusOK {
		t.Fatalf("probe: %d %s", status, body)
	}
	if gw.Available() {
		if !strings.Contains(string(body), `"ok":true`) || !strings.Contains(string(body), `"width":1280`) {
			t.Fatalf("unexpected probe result: %s", body)
		}
	}
	status, _ = authorized(t, http.MethodPost, ts.URL+"/api/media/probe", viewer, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusForbidden {
		t.Fatalf("viewer probe should be 403, got %d", status)
	}
	status, _ = authorized(t, http.MethodPost, ts.URL+"/api/media/probe", admin, map[string]any{
		"source_protocol": "ftp",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("unsupported protocol should be 400, got %d", status)
	}
}

// P53: /hls/ serves the legacy demo playlist without auth and blocks traversal.
func TestHLSServing(t *testing.T) {
	ts, _ := newP53Server(t)
	resp, err := http.Get(ts.URL + "/hls/test.m3u8")
	if err != nil {
		t.Fatalf("get legacy playlist: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy playlist should be public, got %d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Fatalf("playlist must not be cached, got %q", cc)
	}
	for _, bad := range []string{"/hls/../go.mod", "/hls/%2e%2e/go.mod", "/hls/", "/hls/missing.m3u8"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+bad, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request %s: %v", bad, err)
		}
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatalf("%s must not be served (status %d)", bad, res.StatusCode)
		}
	}
}

// P53: a live gateway playlist is served under /hls/<cameraID>/ and is playable.
func TestHLSServesGatewayPlaylist(t *testing.T) {
	ts, gw := newP53Server(t)
	if !gw.Available() {
		t.Skip("ffmpeg is not available on this host")
	}
	admin := login(t, ts, "admin", "Admin@123456")
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusOK {
		t.Fatalf("set source: %d %s", status, body)
	}
	deadline := time.Now().Add(25 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		resp, err := http.Get(ts.URL + "/hls/cam_001/index.m3u8")
		if err == nil {
			buf := make([]byte, 512)
			n, _ := resp.Body.Read(buf)
			_ = resp.Body.Close()
			last = string(buf[:n])
			if resp.StatusCode == http.StatusOK && strings.Contains(last, "#EXTM3U") {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("gateway playlist never became available; last=%q", last)
}

// P53: without ffmpeg the source is still saved (with a warning) and the API
// degrades cleanly (restart 503, probe ok=false). This mirrors the CI image.
func TestCameraSourceWithoutFFmpeg(t *testing.T) {
	ts, gw := newP53ServerWithConfig(t, media.Config{
		HLSRoot: t.TempDir(),
		FFmpeg:  "/nonexistent/ffmpeg",
		FFprobe: "/nonexistent/ffprobe",
	})
	if gw.Available() {
		t.Fatal("gateway should report unavailable with a bogus binary")
	}
	admin := login(t, ts, "admin", "Admin@123456")
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusOK {
		t.Fatalf("set source without ffmpeg: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"warning"`) || !strings.Contains(string(body), `"ffmpeg_available":false`) {
		t.Fatalf("expected warning + ffmpeg_available=false: %s", body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/source/restart", admin, nil)
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "media_unavailable") {
		t.Fatalf("restart without ffmpeg: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/media/probe", admin, map[string]any{
		"source_protocol": "test",
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":false`) {
		t.Fatalf("probe without ffprobe: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/media/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"ffmpeg_available":false`) {
		t.Fatalf("status without ffmpeg: %d %s", status, body)
	}
}
