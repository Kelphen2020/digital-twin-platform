package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/recording"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

// newP55Server builds a server with a recorder attached but no media gateway.
func newP55Server(t *testing.T, recCfg recording.Config) (*httptest.Server, *store.Memory, *api.Server, *recording.Recorder) {
	t.Helper()
	memory := store.NewMemory(5000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if recCfg.Dir == "" {
		recCfg.Dir = t.TempDir()
	}
	rec := recording.New(recCfg)
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetRecording(rec, 24*time.Hour, 500*time.Millisecond)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		ts.Close()
		rec.Close()
		server.WaitForExports()
	})
	return ts, memory, server, rec
}

func noFFmpegRecorderConfig(dir string) recording.Config {
	return recording.Config{Dir: dir, FFmpeg: "/nonexistent/ffmpeg", FFprobe: "/nonexistent/ffprobe"}
}

// P55: recording can only be enabled for a camera with a media source; the
// status endpoint reflects the switch and the recorder runtime state.
func TestRecordingToggleAndStatus(t *testing.T) {
	ts, _, _, _ := newP55Server(t, noFFmpegRecorderConfig(t.TempDir()))
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// No source → cannot enable recording.
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{"enabled": true})
	if status != http.StatusBadRequest || !strings.Contains(string(body), "source_required") {
		t.Fatalf("enable without source: %d %s", status, body)
	}
	// Configure a test source, then enable recording.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, map[string]any{"source_protocol": "test"})
	if status != http.StatusOK {
		t.Fatalf("set source: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("enable recording: %d %s", status, body)
	}
	var payload struct {
		Camera struct {
			RecordEnabled bool `json:"record_enabled"`
		} `json:"camera"`
		Recording struct {
			State         string `json:"state"`
			RecordEnabled bool   `json:"record_enabled"`
		} `json:"recording"`
		FFmpegAvailable bool   `json:"ffmpeg_available"`
		Warning         string `json:"warning"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !payload.Camera.RecordEnabled || !payload.Recording.RecordEnabled {
		t.Fatalf("record_enabled not persisted: %s", body)
	}
	if payload.FFmpegAvailable || payload.Warning == "" {
		t.Fatalf("expected ffmpeg_available=false + warning without ffmpeg: %s", body)
	}
	if payload.Recording.State != "idle" {
		t.Fatalf("without ffmpeg recorder state should be idle, got %q", payload.Recording.State)
	}

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/recordings/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"camera_id":"cam_001"`) ||
		!strings.Contains(string(body), `"record_enabled":true`) || !strings.Contains(string(body), `"ffmpeg_available":false`) {
		t.Fatalf("recording status: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"retention_hours":24`) {
		t.Fatalf("retention not reported: %s", body)
	}

	// Viewer can read status but cannot toggle.
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/recordings/status", viewer, nil); status != http.StatusOK {
		t.Fatalf("viewer status should be 200, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", viewer, map[string]any{"enabled": false}); status != http.StatusForbidden {
		t.Fatalf("viewer toggle should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("missing enabled should be 400, got %d", status)
	}
	// Disable.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{"enabled": false})
	if status != http.StatusOK || strings.Contains(string(body), `"record_enabled":true`) {
		t.Fatalf("disable recording: %d %s", status, body)
	}
}

func seedSegment(t *testing.T, memory *store.Memory, id, cameraID string, start, end time.Time, size int64) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	_, err := memory.AddRecordingSegment(ctx, model.RecordingSegment{
		ID: id, CameraID: cameraID, CameraCode: "CAM-001", FileName: cameraID + "/" + id + ".mp4",
		StartedAt: start, EndedAt: end, DurationSeconds: end.Sub(start).Seconds(), SizeBytes: size,
		CreatedAt: start,
	})
	if err != nil {
		t.Fatalf("seed segment %s: %v", id, err)
	}
}

// P55: list recordings (window, camera, limit) and event-linked replay windows.
func TestRecordingsListAndReplay(t *testing.T) {
	ts, memory, _, _ := newP55Server(t, noFFmpegRecorderConfig(t.TempDir()))
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	ctx := store.WithTenant(context.Background(), "default")

	camera, err := memory.GetCamera(ctx, "cam_001")
	if err != nil {
		t.Fatalf("get camera: %v", err)
	}
	eventAt := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_replay_1", CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: "intrusion", Severity: "warn", OccurredAt: eventAt, Status: "new", Payload: map[string]any{},
	}}); err != nil {
		t.Fatalf("create event: %v", err)
	}
	seedSegment(t, memory, "seg_before", camera.ID, eventAt.Add(-35*time.Minute), eventAt.Add(-30*time.Minute), 100)
	seedSegment(t, memory, "seg_old", camera.ID, eventAt.Add(-30*time.Second), eventAt.Add(-10*time.Second), 200)
	seedSegment(t, memory, "seg_window1", camera.ID, eventAt.Add(-10*time.Second), eventAt.Add(5*time.Second), 300)
	seedSegment(t, memory, "seg_window2", camera.ID, eventAt.Add(5*time.Second), eventAt.Add(20*time.Second), 400)
	seedSegment(t, memory, "seg_after", camera.ID, eventAt.Add(20*time.Second), eventAt.Add(35*time.Second), 500)

	// before=15 → window starts 15s before the event; seg_old started 30s before
	// and ends 10s before, so it overlaps and start_offset_seconds = 15.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/events/evt_replay_1/replay?before=15&after=20", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("replay: %d %s", status, body)
	}
	var replay struct {
		EventID       string                   `json:"event_id"`
		CameraID      string                   `json:"camera_id"`
		HasRecording  bool                     `json:"has_recording"`
		BeforeSeconds int                      `json:"before_seconds"`
		AfterSeconds  int                      `json:"after_seconds"`
		Offset        float64                  `json:"start_offset_seconds"`
		Segments      []model.RecordingSegment `json:"segments"`
		WindowStart   time.Time                `json:"window_start"`
		WindowEnd     time.Time                `json:"window_end"`
	}
	if err := json.Unmarshal(body, &replay); err != nil {
		t.Fatalf("decode replay: %v", err)
	}
	if !replay.HasRecording || len(replay.Segments) != 3 {
		t.Fatalf("expected 3 overlapping segments, got %d: %s", len(replay.Segments), body)
	}
	if replay.Segments[0].ID != "seg_old" || replay.Segments[2].ID != "seg_window2" {
		t.Fatalf("segments not overlapping/ascending: %+v", replay.Segments)
	}
	if replay.Offset != 15 {
		t.Fatalf("start_offset_seconds = %v, want 15", replay.Offset)
	}
	if !replay.WindowStart.Equal(eventAt.Add(-15*time.Second)) || !replay.WindowEnd.Equal(eventAt.Add(20*time.Second)) {
		t.Fatalf("window wrong: %s .. %s", replay.WindowStart, replay.WindowEnd)
	}
	if replay.BeforeSeconds != 15 || replay.AfterSeconds != 20 {
		t.Fatalf("echoed before/after wrong: %+v", replay)
	}

	// Default before/after values and clamping.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_replay_1/replay?before=9999", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"before_seconds":120`) {
		t.Fatalf("before should clamp to 120: %d %.300s", status, body)
	}
	// Event without recordings → empty result (still 200).
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_replay_none", CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: "intrusion", Severity: "warn", OccurredAt: eventAt.Add(-6 * time.Hour), Status: "new",
	}}); err != nil {
		t.Fatalf("create second event: %v", err)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_replay_none/replay", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"has_recording":false`) {
		t.Fatalf("no-recording replay: %d %s", status, body)
	}
	status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_missing/replay", viewer, nil)
	if status != http.StatusNotFound {
		t.Fatalf("missing event replay should be 404, got %d", status)
	}

	// List with window around the event.
	from := eventAt.Add(-5 * time.Second).Format(time.RFC3339)
	to := eventAt.Add(25 * time.Second).Format(time.RFC3339)
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/recordings?camera_id=cam_001&from="+from+"&to="+to, viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("list recordings: %d %s", status, body)
	}
	var list struct {
		Items []model.RecordingSegment `json:"items"`
		Total int                      `json:"total"`
	}
	_ = json.Unmarshal(body, &list)
	if list.Total != 3 || list.Items[0].ID != "seg_window1" || list.Items[1].ID != "seg_window2" || list.Items[2].ID != "seg_after" {
		t.Fatalf("unexpected recording list: %s", body)
	}

	// limit keeps the most recent N.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/recordings?camera_id=cam_001&from="+from+"&to="+to+"&limit=1", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"id":"seg_after"`) || strings.Contains(string(body), `"id":"seg_window1"`) {
		t.Fatalf("limit=1 should keep only the newest: %s", body)
	}
	// Invalid parameters.
	for _, query := range []string{"from=not-a-time", "limit=0", "limit=1001", "from=" + to + "&to=" + from} {
		status, body = authorized(t, http.MethodGet, ts.URL+"/api/recordings?"+query, admin, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("query %q should be 400, got %d %s", query, status, body)
		}
	}
}

// P55: recorded MP4 files are served with Range support and traversal protection.
func TestRecordingsFileServing(t *testing.T) {
	dir := t.TempDir()
	ts, _, _, _ := newP55Server(t, noFFmpegRecorderConfig(dir))
	if err := os.MkdirAll(filepath.Join(dir, "cam_001"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	if err := os.WriteFile(filepath.Join(dir, "cam_001", "20261227T100000Z.mp4"), content, 0o644); err != nil {
		t.Fatalf("write clip: %v", err)
	}

	resp, err := http.Get(ts.URL + "/recordings/cam_001/20261227T100000Z.mp4")
	if err != nil {
		t.Fatalf("get recording: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != string(content) {
		t.Fatalf("unexpected file response: %d %d bytes", resp.StatusCode, len(body))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "video/mp4") && ct != "application/octet-stream" {
		t.Fatalf("unexpected content-type %q", ct)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/recordings/cam_001/20261227T100000Z.mp4", nil)
	req.Header.Set("Range", "bytes=0-3")
	rangeResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	_ = rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent || string(rangeBody) != "0123" {
		t.Fatalf("range request failed: %d %q", rangeResp.StatusCode, string(rangeBody))
	}

	for _, bad := range []string{
		"/recordings/cam_001/missing.mp4",
		"/recordings/../go.mod",
		"/recordings/%2e%2e/go.mod",
		"/recordings/cam_001/../../go.mod",
	} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+bad, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("bad request %s: %v", bad, err)
		}
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatalf("%s must not be served", bad)
		}
	}
}

// P55: admin purge deletes segments (and files) older than the cutoff.
func TestRecordingsPurge(t *testing.T) {
	dir := t.TempDir()
	ts, memory, _, _ := newP55Server(t, noFFmpegRecorderConfig(dir))
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	ctx := store.WithTenant(context.Background(), "default")

	if err := os.MkdirAll(filepath.Join(dir, "cam_001"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	oldFile := filepath.Join(dir, "cam_001", "old.mp4")
	if err := os.WriteFile(oldFile, []byte("old-segment"), 0o644); err != nil {
		t.Fatalf("write old: %v", err)
	}
	oldStart := time.Now().UTC().Add(-72 * time.Hour)
	seedSegment(t, memory, "seg_purge_old", "cam_001", oldStart, oldStart.Add(time.Minute), 11)
	seedSegment(t, memory, "seg_purge_new", "cam_001", time.Now().UTC().Add(-time.Hour), time.Now().UTC(), 22)
	_, _ = memory.AddRecordingSegment(ctx, model.RecordingSegment{
		ID: "seg_purge_old_max", CameraID: "cam_001", CameraCode: "CAM-001", FileName: "cam_001/old.mp4",
		StartedAt: oldStart, EndedAt: oldStart.Add(time.Minute), DurationSeconds: 60, SizeBytes: 11,
	})
	// The AddRecordingSegment above shares file_name "cam_001/old.mp4" only with itself;
	// point the seeded old row at the real file by rewriting its FileName via a fresh row.
	// (seedSegment used `<id>.mp4`.) Write that file too so deletion can remove it.
	seedFile := filepath.Join(dir, "cam_001", "seg_purge_old.mp4")
	if err := os.WriteFile(seedFile, []byte("old-segment"), 0o644); err != nil {
		t.Fatalf("write old seed file: %v", err)
	}

	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/recordings/purge", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer purge should be 403, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/recordings/purge", admin, map[string]any{"before": "not-a-time"}); status != http.StatusBadRequest {
		t.Fatalf("bad before should be 400, got %d", status)
	}

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/recordings/purge", admin, map[string]any{
		"before": time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339),
	})
	if status != http.StatusOK {
		t.Fatalf("purge: %d %s", status, body)
	}
	var result struct {
		Removed    int   `json:"removed"`
		BytesFreed int64 `json:"bytes_freed"`
	}
	_ = json.Unmarshal(body, &result)
	if result.Removed != 2 {
		t.Fatalf("expected 2 removed old segments, got %+v (%s)", result, body)
	}
	if _, err := os.Stat(seedFile); !os.IsNotExist(err) {
		t.Fatalf("old recording file should be removed: %v", err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("old.mp4 should be removed: %v", err)
	}
	list, _ := memory.ListRecordingSegments(ctx, store.RecordingFilter{Limit: 10})
	if len(list) != 1 || list[0].ID != "seg_purge_new" {
		t.Fatalf("new segment should survive: %+v", list)
	}
}

// P55 end-to-end with real ffmpeg: enable recording → ffmpeg segments → index →
// list/replay → serve file → disable.
func TestRecordingEndToEndLive(t *testing.T) {
	dir := t.TempDir()
	recCfg := recording.Config{Dir: dir, SegmentSeconds: 2, MinFileAge: 300 * time.Millisecond}
	ts, memory, server, rec := newP55Server(t, recCfg)
	if !rec.Available() {
		t.Skip("ffmpeg is not available on this host")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server.StartRecording(ctx)

	admin := login(t, ts, "admin", "Admin@123456")
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/source", admin, map[string]any{"source_protocol": "test"})
	if status != http.StatusOK {
		t.Fatalf("set source: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{"enabled": true})
	if status != http.StatusOK {
		t.Fatalf("enable recording: %d %s", status, body)
	}

	var segments []model.RecordingSegment
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, listBody := authorized(t, http.MethodGet, ts.URL+"/api/recordings?camera_id=cam_001", admin, nil)
		var list struct {
			Items []model.RecordingSegment `json:"items"`
		}
		if err := json.Unmarshal(listBody, &list); err == nil && len(list.Items) > 0 {
			segments = list.Items
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	if len(segments) == 0 {
		t.Fatal("no recording segment was indexed within 30s")
	}
	seg := segments[len(segments)-1]
	if seg.DurationSeconds <= 0 || seg.SizeBytes <= 0 || !strings.HasPrefix(seg.FileName, "cam_001/") {
		t.Fatalf("indexed segment metadata incomplete: %+v", seg)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(seg.FileName))); err != nil {
		t.Fatalf("indexed file missing: %v", err)
	}

	// Serve the recorded file.
	resp, err := http.Get(ts.URL + "/recordings/" + seg.FileName)
	if err != nil {
		t.Fatalf("get recording file: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength <= 0 {
		t.Fatalf("recording file http: %d len=%d", resp.StatusCode, resp.ContentLength)
	}

	// Event-linked replay should include the recorded window.
	camera, _ := memory.GetCamera(store.WithTenant(context.Background(), "default"), "cam_001")
	if err := memory.CreateEvents(store.WithTenant(context.Background(), "default"), []model.Event{{
		ID: "evt_live_replay", CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: "intrusion", Severity: "warn", OccurredAt: time.Now().UTC(), Status: "new",
	}}); err != nil {
		t.Fatalf("create event: %v", err)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_live_replay/replay?before=60&after=30", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"has_recording":true`) {
		t.Fatalf("live replay: %d %.400s", status, body)
	}

	// Disabling recording stops the worker.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/recording", admin, map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("disable recording: %d %s", status, body)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, statusBody := authorized(t, http.MethodGet, ts.URL+"/api/recordings/status", admin, nil)
		if strings.Contains(string(statusBody), `"camera_id":"cam_001"`) && !strings.Contains(string(statusBody), `"state":"recording"`) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("recorder should stop after disabling recording")
}
