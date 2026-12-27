package api_test

import (
	"context"
	"encoding/base64"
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
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

func newP61Server(t *testing.T) (*httptest.Server, *store.Memory, *api.Server) {
	t.Helper()
	memory := store.NewMemory(5000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		ts.Close()
		server.WaitForExports()
	})
	return ts, memory, server
}

func p61Sample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "quality", "testdata", name+".jpg"))
	if err != nil {
		t.Fatalf("read quality sample %s: %v", name, err)
	}
	return data
}

func p61SampleDataURL(t *testing.T, name string) string {
	t.Helper()
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(p61Sample(t, name))
}

type p61QualityResp struct {
	Check         model.QualityCheck `json:"check"`
	Ticket        model.DeviceTicket `json:"ticket"`
	TicketCreated bool               `json:"ticket_created"`
}

func p61UploadQuality(t *testing.T, ts *httptest.Server, token, cameraID, sample string) (int, p61QualityResp) {
	t.Helper()
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/cameras/"+cameraID+"/quality-check", token, map[string]any{
		"image_base64": p61SampleDataURL(t, sample),
	})
	var resp p61QualityResp
	_ = json.Unmarshal(body, &resp)
	return status, resp
}

func p61SetRecording(t *testing.T, memory *store.Memory, cameraID string, enabled bool) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	if _, err := memory.UpdateCamera(ctx, cameraID, model.CameraPatch{RecordEnabled: &enabled}); err != nil {
		t.Fatalf("set record_enabled %s: %v", cameraID, err)
	}
}

func p61AddSegment(t *testing.T, memory *store.Memory, id, cameraID string, start, end time.Time) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	camera, err := memory.GetCamera(ctx, cameraID)
	if err != nil {
		t.Fatalf("get camera: %v", err)
	}
	add, err := memory.AddRecordingSegment(ctx, model.RecordingSegment{
		ID: id, CameraID: cameraID, CameraCode: camera.Code, FileName: id + ".ts",
		StartedAt: start, EndedAt: end, DurationSeconds: end.Sub(start).Seconds(), SizeBytes: 1024, CreatedAt: time.Now().UTC(),
	})
	if err != nil || !add {
		t.Fatalf("add recording segment: added=%v err=%v", add, err)
	}
}

func TestQualityChecksAndAutoTickets(t *testing.T) {
	ts, _, _ := newP61Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	operator := login(t, ts, "operator", "Operator@123")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// Permissions / scope.
	if status, _ := p61UploadQuality(t, ts, viewer, "cam_001", "sample_live"); status != http.StatusForbidden {
		t.Fatalf("viewer quality-check should be 403, got %d", status)
	}
	if status, _ := p61UploadQuality(t, ts, operator, "cam_002", "sample_live"); status != http.StatusForbidden {
		t.Fatalf("operator out-of-scope quality-check should be 403, got %d", status)
	}
	// Operator uploads a live sample for cam_001 (area_gate) → ok, no ticket.
	status, resp := p61UploadQuality(t, ts, operator, "cam_001", "sample_live")
	if status != http.StatusOK {
		t.Fatalf("operator quality-check: %d", status)
	}
	if resp.Check.Status != "ok" || resp.Check.Score != 100 || resp.Check.Source != "upload" || !resp.Check.HasSample || resp.TicketCreated {
		t.Fatalf("live sample check wrong: %+v", resp)
	}
	if resp.Check.CameraID != "cam_001" || resp.Check.CameraCode != "CAM-001" || resp.Check.Metrics.Width != 1280 {
		t.Fatalf("check metadata wrong: %+v", resp.Check)
	}
	// Blurred sample → warning (no ticket).
	status, resp = p61UploadQuality(t, ts, admin, "cam_003", "sample_blurred")
	if status != http.StatusOK || resp.Check.Status != "warning" || resp.Check.Score != 75 || resp.TicketCreated {
		t.Fatalf("blur check wrong: %d %+v", status, resp)
	}
	// Black sample → failed + auto ticket; a second failure reuses the open ticket.
	status, resp = p61UploadQuality(t, ts, admin, "cam_001", "sample_black")
	if status != http.StatusOK || resp.Check.Status != "failed" || !resp.TicketCreated {
		t.Fatalf("black check should fail and open a ticket: %d %+v", status, resp)
	}
	blackCheck := resp.Check
	firstTicket := resp.Ticket
	if firstTicket.Category != "quality" || firstTicket.Severity != "critical" || firstTicket.Status != "open" ||
		firstTicket.CameraID != "cam_001" || firstTicket.SourceRef != blackCheck.ID || firstTicket.CreatedBy != "admin" {
		t.Fatalf("auto quality ticket wrong: %+v", firstTicket)
	}
	status, resp = p61UploadQuality(t, ts, admin, "cam_001", "sample_black")
	if status != http.StatusOK || resp.Check.Status != "failed" || resp.TicketCreated {
		t.Fatalf("repeat failure must not create a second ticket: %d %+v", status, resp.TicketCreated)
	}
	// Occluded sample on another camera → failed occlusion + its own ticket.
	status, resp = p61UploadQuality(t, ts, admin, "cam_002", "sample_occluded")
	if status != http.StatusOK || resp.Check.Status != "failed" || !resp.TicketCreated || resp.Ticket.CameraID != "cam_002" {
		t.Fatalf("occluded check wrong: %d %+v", status, resp)
	}

	// Check history (newest first, metadata without sample bytes) + operator scope.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/quality-checks?limit=10", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("quality history: %d %s", status, body)
	}
	var history struct {
		Items []model.QualityCheck `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if history.Total != 3 || len(history.Items) != 3 {
		t.Fatalf("expected 3 cam_001 checks, got %d", history.Total)
	}
	if history.Items[0].Status != "failed" || history.Items[0].Metrics.Width != 640 || history.Items[0].Score != 35 ||
		history.Items[2].Status != "ok" || history.Items[2].Metrics.Width != 1280 || history.Items[2].Score != 100 {
		t.Fatalf("history ordering/content wrong: %+v", history.Items)
	}
	if history.Items[0].HasSample != true {
		t.Fatalf("uploaded checks should report has_sample: %+v", history.Items[0])
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_002/quality-checks", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator cam_002 history should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/quality-checks?limit=0", admin, nil); status != http.StatusBadRequest {
		t.Fatalf("limit=0 should be 400, got %d", status)
	}

	// Sample image is served as-is and respects camera scope.
	status, sampleBytes := authorized(t, http.MethodGet, ts.URL+"/api/ops/quality/checks/"+blackCheck.ID+"/sample", viewer, nil)
	if status != http.StatusOK || len(sampleBytes) == 0 || !strings.HasPrefix(http.DetectContentType(sampleBytes), "image/") {
		t.Fatalf("sample download failed: %d (%d bytes)", status, len(sampleBytes))
	}
	if len(sampleBytes) != len(p61Sample(t, "sample_black")) {
		t.Fatalf("sample bytes length mismatch: %d", len(sampleBytes))
	}
	// operator is out of scope for cam_002's check sample.
	cam2CheckID := ""
	for _, item := range []string{resp.Check.ID} {
		cam2CheckID = item
	}
	if cam2CheckID != "" {
		if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/quality/checks/"+cam2CheckID+"/sample", operator, nil); status != http.StatusForbidden {
			t.Fatalf("operator cam_002 sample should be 403, got %d", status)
		}
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/quality/checks/qc_missing/sample", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing check sample should be 404, got %d", status)
	}

	// Live capture without a media gateway → clear 503 (upload path is always available).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/quality-check", operator, map[string]any{})
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "ffmpeg_unavailable") {
		t.Fatalf("live check without ffmpeg should be 503: %d %s", status, body)
	}
	// Invalid image / missing camera / bad payload.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/quality-check", admin, map[string]any{"image_base64": "not-an-image"}); status != http.StatusBadRequest {
		t.Fatalf("invalid image should be 400, got %d", status)
	}
	if status, _ = p61UploadQuality(t, ts, admin, "cam_missing", "sample_live"); status != http.StatusNotFound {
		t.Fatalf("missing camera quality-check should be 404, got %d", status)
	}

	// Tickets: quality tickets exist, deduplicated per camera.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets?status=open&limit=50", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("list tickets: %d %s", status, body)
	}
	var tickets struct {
		Items []model.DeviceTicket `json:"items"`
		Total int                  `json:"total"`
	}
	_ = json.Unmarshal(body, &tickets)
	qualityTickets := 0
	for _, ticket := range tickets.Items {
		if ticket.Category == "quality" {
			qualityTickets++
		}
	}
	if qualityTickets != 2 {
		t.Fatalf("expected 2 quality tickets (cam_001 + cam_002), got %d: %+v", qualityTickets, tickets.Items)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets?status=bogus", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("bad ticket status filter should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets?camera_id=cam_002", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator ticket list for cam_002 should be 403, got %d", status)
	}
	// Audits.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=ops.quality.check&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), blackCheck.ID) {
		t.Fatalf("ops.quality.check audit missing: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=ops.ticket.create&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), firstTicket.ID) {
		t.Fatalf("ops.ticket.create audit missing: %d %s", status, body)
	}
}

func TestRunDiagnosticsWithFakeGateway(t *testing.T) {
	ts, _, server := newP61Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	samplePath, err := filepath.Abs(filepath.Join("..", "quality", "testdata", "sample_live.jpg"))
	if err != nil {
		t.Fatalf("sample path: %v", err)
	}
	dir := t.TempDir()
	hls := filepath.Join(dir, "hls")
	if err := os.MkdirAll(filepath.Join(hls, "cam_001"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hls, "cam_001", "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatalf("write playlist: %v", err)
	}
	script := filepath.Join(dir, "fake-ffmpeg.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat '"+samplePath+"'\n"), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	gateway := media.New(media.Config{FFmpeg: script, FFprobe: script, HLSRoot: hls})
	if !gateway.Available() {
		t.Fatal("fake ffmpeg should be resolvable")
	}
	t.Cleanup(gateway.Close)
	server.SetMediaGateway(gateway)

	// A single live check: cam_001 has a (fake) HLS playlist → ok sample; cam_002 has none → 409.
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/quality-check", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("live quality check: %d %s", status, body)
	}
	var liveResp p61QualityResp
	_ = json.Unmarshal(body, &liveResp)
	if liveResp.Check.Status != "ok" || liveResp.Check.Source != "live" || !liveResp.Check.HasSample || liveResp.Check.Metrics.Width != 1280 {
		t.Fatalf("live check wrong: %+v", liveResp.Check)
	}
	status, liveSample := authorized(t, http.MethodGet, ts.URL+"/api/ops/quality/checks/"+liveResp.Check.ID+"/sample", admin, nil)
	if status != http.StatusOK || len(liveSample) == 0 {
		t.Fatalf("live sample download: %d (%d bytes)", status, len(liveSample))
	}
	if status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_002/quality-check", admin, map[string]any{}); status != http.StatusConflict {
		t.Fatalf("live check without playlist should be 409, got %d: %s", status, body)
	}

	// Diagnostics across all cameras: cam_001 ok, the other 5 get no_frame failures + tickets.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/diagnostics/run", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("diagnostics run: %d %s", status, body)
	}
	var diag struct {
		Checked     int `json:"checked"`
		OK          int `json:"ok"`
		Warning     int `json:"warning"`
		Failed      int `json:"failed"`
		TicketsMade int `json:"tickets_created"`
		Items       []struct {
			CameraID string `json:"camera_id"`
			CheckID  string `json:"check_id"`
			Status   string `json:"status"`
			Score    int    `json:"score"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatalf("decode diagnostics: %v", err)
	}
	// cam_001 gets a fresh "ok" check; 5 others fail with no_frame.
	if diag.Checked != 6 || diag.OK != 1 || diag.Failed != 5 {
		// Diagnostics counts are per run: 6 cameras → 1 ok (cam_001) + 5 no_frame.
		t.Fatalf("diagnostics counts: checked=%d ok=%d failed=%d (want 6/1/5)", diag.Checked, diag.OK, diag.Failed)
	}
	if diag.TicketsMade != 5 {
		t.Fatalf("expected 5 no_frame tickets, got %d", diag.TicketsMade)
	}
	for _, item := range diag.Items {
		if item.CameraID == "cam_001" && item.Status != "ok" {
			t.Fatalf("cam_001 should be ok: %+v", item)
		}
		if item.CameraID != "cam_001" && item.Status != "failed" {
			t.Fatalf("camera %s should fail without playlist: %+v", item.CameraID, item)
		}
	}
	// Second run: no duplicate tickets.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/diagnostics/run", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("second diagnostics run: %d %s", status, body)
	}
	var diag2 struct {
		TicketsMade int `json:"tickets_created"`
	}
	_ = json.Unmarshal(body, &diag2)
	if diag2.TicketsMade != 0 {
		t.Fatalf("second run should not duplicate tickets, got %d", diag2.TicketsMade)
	}
	// Restrict diagnostics to specific cameras; out-of-scope camera_ids → 403 for operator.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/diagnostics/run", admin, map[string]any{"camera_ids": []string{"cam_001"}})
	if status != http.StatusOK || !strings.Contains(string(body), `"checked":1`) {
		t.Fatalf("restricted diagnostics: %d %s", status, body)
	}
	operator := login(t, ts, "operator", "Operator@123")
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ops/diagnostics/run", operator, map[string]any{"camera_ids": []string{"cam_002"}}); status != http.StatusForbidden {
		t.Fatalf("operator diagnostics on cam_002 should be 403, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=ops.diagnostics.run&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "ops.diagnostics.run") {
		t.Fatalf("ops.diagnostics.run audit missing: %d %s", status, body)
	}
}

func TestMaintenanceRemindersAndTickets(t *testing.T) {
	ts, memory, _ := newP61Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	operator := login(t, ts, "operator", "Operator@123")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC()

	// PUT maintenance for cam_001: warranty due soon, maintenance overdue.
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/maintenance", operator, map[string]any{
		"camera_type": "ptz", "vendor": "Hikvision", "model": "DS-2CD", "serial": "SN-001",
		"install_date":              "2024-01-15",
		"warranty_until":            now.Add(10 * 24 * time.Hour).Format(time.RFC3339),
		"last_maintenance_at":       now.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
		"maintenance_interval_days": 30, "contact": "张工", "note": "每季度保养",
	})
	if status != http.StatusOK {
		t.Fatalf("put maintenance: %d %s", status, body)
	}
	var maint struct {
		Item struct {
			model.CameraMaintenance
			CameraCode string `json:"camera_code"`
			Computed   struct {
				WarrantyStatus    string `json:"warranty_status"`
				DaysToWarranty    *int   `json:"days_to_warranty"`
				MaintenanceStatus string `json:"maintenance_status"`
				DaysToMaintenance *int   `json:"days_to_maintenance"`
				NextMaintenanceAt string `json:"next_maintenance_at"`
			} `json:"computed"`
		} `json:"item"`
	}
	if err := json.Unmarshal(body, &maint); err != nil {
		t.Fatalf("decode maintenance: %v", err)
	}
	if maint.Item.CameraType != "ptz" || maint.Item.Vendor != "Hikvision" || maint.Item.MaintenanceIntervalDays != 30 ||
		maint.Item.CameraCode != "CAM-001" {
		t.Fatalf("maintenance round-trip wrong: %+v", maint.Item.CameraMaintenance)
	}
	if maint.Item.Computed.WarrantyStatus != "due_soon" || maint.Item.Computed.MaintenanceStatus != "overdue" {
		t.Fatalf("maintenance computed wrong: %+v", maint.Item.Computed)
	}
	if maint.Item.Computed.DaysToWarranty == nil || *maint.Item.Computed.DaysToWarranty > 10 || *maint.Item.Computed.DaysToWarranty < 9 {
		t.Fatalf("days_to_warranty wrong: %v", maint.Item.Computed.DaysToWarranty)
	}
	if maint.Item.Computed.NextMaintenanceAt == "" {
		t.Fatal("next_maintenance_at should be set")
	}

	// Read paths + scope + validation.
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/maintenance", viewer, nil); status != http.StatusOK {
		t.Fatalf("viewer get maintenance should be 200, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_002/maintenance", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator cam_002 maintenance should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_002/maintenance", operator, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("operator cam_002 maintenance PUT should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/maintenance", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer maintenance PUT should be 403, got %d", status)
	}
	for i, bad := range []map[string]any{
		{"camera_type": "laser"},
		{"maintenance_interval_days": 5000},
		{"warranty_until": "not-a-date"},
		{"install_date": "2026-13-40"},
	} {
		if status, resp := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/maintenance", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad maintenance case %d should be 400, got %d: %s", i, status, resp)
		}
	}

	// Maintenance overview includes all cameras with defaults + summary counts.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/maintenance", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("ops maintenance: %d %s", status, body)
	}
	var overview struct {
		Items   []map[string]any `json:"items"`
		Summary map[string]int   `json:"summary"`
	}
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatalf("decode ops maintenance: %v", err)
	}
	if len(overview.Items) != 6 || overview.Summary["total"] != 6 || overview.Summary["warranty_due_soon"] != 1 || overview.Summary["maintenance_overdue"] != 1 {
		t.Fatalf("ops maintenance summary wrong: %+v", overview.Summary)
	}

	// Reminders as operator: only visible cam_001 is due → 1 ticket; rerun dedupes.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/maintenance/reminders", operator, map[string]any{})
	if status != http.StatusOK || !strings.Contains(string(body), `"tickets_created":1`) {
		t.Fatalf("maintenance reminders: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/maintenance/reminders", operator, map[string]any{})
	if status != http.StatusOK || !strings.Contains(string(body), `"tickets_created":0`) {
		t.Fatalf("maintenance reminders should dedupe: %d %s", status, body)
	}
	// Admin configures cam_002 with expired warranty and an overdue service interval.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_002/maintenance", admin, map[string]any{
		"camera_type": "dome", "warranty_until": now.Add(-5 * 24 * time.Hour).Format(time.RFC3339),
		"last_maintenance_at": now.Add(-60 * 24 * time.Hour).Format(time.RFC3339), "maintenance_interval_days": 30,
	})
	if status != http.StatusOK {
		t.Fatalf("put cam_002 maintenance: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/maintenance/reminders", admin, map[string]any{})
	if status != http.StatusOK || !strings.Contains(string(body), `"tickets_created":1`) {
		t.Fatalf("admin reminders should create cam_002 ticket: %d %s", status, body)
	}
	ctx := store.WithTenant(context.Background(), "default")
	maintTickets, _ := memory.ListDeviceTickets(ctx, store.DeviceTicketFilter{CameraID: "cam_002", Limit: 10})
	foundMaint := false
	for _, ticket := range maintTickets {
		if ticket.Category == "maintenance" && ticket.Severity == "critical" && ticket.Status == "open" && strings.Contains(ticket.Title, "维保") {
			foundMaint = true
		}
	}
	if !foundMaint {
		t.Fatalf("cam_002 maintenance ticket missing: %+v", maintTickets)
	}

	// ---- device tickets CRUD ----
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", operator, map[string]any{
		"camera_id": "cam_001", "category": "offline", "severity": "warning", "title": "CAM-001 间歇掉线", "description": "现场排查供电",
	})
	if status != http.StatusCreated {
		t.Fatalf("create ticket: %d %s", status, body)
	}
	var created struct {
		Item model.DeviceTicket `json:"item"`
	}
	_ = json.Unmarshal(body, &created)
	ticket := created.Item
	if ticket.ID == "" || ticket.Status != "open" || ticket.CreatedBy != "operator" || ticket.CameraCode != "CAM-001" || ticket.Category != "offline" {
		t.Fatalf("created ticket wrong: %+v", ticket)
	}
	// Validation & permissions.
	for i, bad := range []map[string]any{
		{"camera_id": "", "title": "x"},
		{"camera_id": "cam_001", "category": "weird", "title": "x"},
		{"camera_id": "cam_001", "severity": "panic", "title": "x"},
		{"camera_id": "cam_001", "title": ""},
		{"camera_id": "cam_001", "title": strings.Repeat("长", 121)},
	} {
		if status, resp := authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad ticket case %d should be 400, got %d: %s", i, status, resp)
		}
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", operator, map[string]any{"camera_id": "cam_002", "title": "x"}); status != http.StatusForbidden {
		t.Fatalf("operator ticket on cam_002 should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", viewer, map[string]any{"camera_id": "cam_001", "title": "x"}); status != http.StatusForbidden {
		t.Fatalf("viewer ticket create should be 403, got %d", status)
	}
	// Viewer can read; operator list is scoped.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets/"+ticket.ID, viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), ticket.ID) {
		t.Fatalf("get ticket: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets/dt_missing", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing ticket should be 404, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets?limit=100", operator, nil)
	if status != http.StatusOK {
		t.Fatalf("operator ticket list: %d %s", status, body)
	}
	var opList struct {
		Items []model.DeviceTicket `json:"items"`
	}
	_ = json.Unmarshal(body, &opList)
	for _, item := range opList.Items {
		if item.CameraID == "cam_002" || item.CameraID == "cam_003" {
			t.Fatalf("operator ticket list leaked hidden camera ticket: %+v", item)
		}
	}
	// Update flow: in_progress → resolved (closed_at set) → reopened (closed_at cleared).
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/ops/tickets/"+ticket.ID, operator, map[string]any{"status": "in_progress", "assignee": "李工"})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"in_progress"`) || strings.Contains(string(body), `"closed_at"`) {
		t.Fatalf("ticket in_progress: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/ops/tickets/"+ticket.ID, operator, map[string]any{"status": "resolved"})
	if status != http.StatusOK || !strings.Contains(string(body), `"closed_at"`) {
		t.Fatalf("ticket resolve should set closed_at: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/ops/tickets/"+ticket.ID, operator, map[string]any{"status": "open"})
	if status != http.StatusOK || strings.Contains(string(body), `"closed_at"`) {
		t.Fatalf("reopening should clear closed_at: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/ops/tickets/"+ticket.ID, operator, map[string]any{"status": "bogus"}); status != http.StatusBadRequest {
		t.Fatalf("bad ticket status should be 400, got %d", status)
	}
	// Admin creates a cam_002 ticket; operator cannot read or patch it.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", admin, map[string]any{"camera_id": "cam_002", "category": "quality", "title": "CAM-002 检查"})
	if status != http.StatusCreated {
		t.Fatalf("admin cam_002 ticket: %d %s", status, body)
	}
	var cam2 struct {
		Item model.DeviceTicket `json:"item"`
	}
	_ = json.Unmarshal(body, &cam2)
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ops/tickets/"+cam2.Item.ID, operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator reading cam_002 ticket should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/ops/tickets/"+cam2.Item.ID, operator, map[string]any{"status": "closed"}); status != http.StatusForbidden {
		t.Fatalf("operator patching cam_002 ticket should be 403, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=ops.ticket.update&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), ticket.ID) {
		t.Fatalf("ticket update audit missing: %d %s", status, body)
	}
}

func TestRecordingIntegrityAndTickets(t *testing.T) {
	ts, memory, _ := newP61Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	operator := login(t, ts, "operator", "Operator@123")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC()

	p61SetRecording(t, memory, "cam_001", true)
	p61SetRecording(t, memory, "cam_002", true)
	// cam_001: [now-120m, now-70m] + [now-60m, now-5m] → gaps 10m, 5m; coverage 105m/120m.
	p61AddSegment(t, memory, "seg61-a", "cam_001", now.Add(-120*time.Minute), now.Add(-70*time.Minute))
	p61AddSegment(t, memory, "seg61-b", "cam_001", now.Add(-60*time.Minute), now.Add(-5*time.Minute))

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/ops/recording-integrity?hours=2&gap_seconds=60", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("recording integrity: %d %s", status, body)
	}
	var integ struct {
		Hours   int `json:"hours"`
		GapSecs int `json:"gap_seconds"`
		Cameras []struct {
			CameraID        string  `json:"camera_id"`
			RecordEnabled   bool    `json:"record_enabled"`
			Segments        int     `json:"segments"`
			CoverageSeconds float64 `json:"coverage_seconds"`
			ExpectedSeconds float64 `json:"expected_seconds"`
			CoverageRate    float64 `json:"coverage_rate"`
			Status          string  `json:"status"`
			Gaps            []struct {
				Seconds float64 `json:"seconds"`
			} `json:"gaps"`
		} `json:"cameras"`
		Totals map[string]any `json:"totals"`
	}
	if err := json.Unmarshal(body, &integ); err != nil {
		t.Fatalf("decode integrity: %v", err)
	}
	if integ.Hours != 2 || integ.GapSecs != 60 || len(integ.Cameras) != 6 {
		t.Fatalf("integrity shape wrong: hours=%d gap=%d cameras=%d", integ.Hours, integ.GapSecs, len(integ.Cameras))
	}
	byCam := map[string]int{}
	for i, cam := range integ.Cameras {
		byCam[cam.CameraID] = i
	}
	cam1 := integ.Cameras[byCam["cam_001"]]
	if cam1.Status != "gap" || !cam1.RecordEnabled || cam1.Segments != 2 || len(cam1.Gaps) != 2 ||
		cam1.ExpectedSeconds != 7200 || cam1.CoverageSeconds < 6200 || cam1.CoverageSeconds > 6400 ||
		cam1.CoverageRate < 0.86 || cam1.CoverageRate > 0.90 {
		t.Fatalf("cam_001 integrity wrong: %+v", cam1)
	}
	if cam1.Gaps[0].Seconds < 590 || cam1.Gaps[0].Seconds > 610 || cam1.Gaps[1].Seconds < 290 || cam1.Gaps[1].Seconds > 310 {
		t.Fatalf("gap durations wrong: %+v", cam1.Gaps)
	}
	cam2 := integ.Cameras[byCam["cam_002"]]
	if cam2.Status != "no_data" || cam2.Segments != 0 || cam2.CoverageRate != 0 {
		t.Fatalf("cam_002 should be no_data: %+v", cam2)
	}
	cam3 := integ.Cameras[byCam["cam_003"]]
	if cam3.Status != "disabled" || cam3.RecordEnabled {
		t.Fatalf("cam_003 should be disabled: %+v", cam3)
	}
	if integ.Totals["enabled"].(float64) != 2 || integ.Totals["gap"].(float64) != 1 || integ.Totals["no_data"].(float64) != 1 || integ.Totals["disabled"].(float64) != 4 {
		t.Fatalf("integrity totals wrong: %+v", integ.Totals)
	}

	// Operator only sees visible cameras (cam_001, cam_005, cam_006).
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/recording-integrity?hours=2&gap_seconds=60", operator, nil)
	if status != http.StatusOK {
		t.Fatalf("operator integrity: %d %s", status, body)
	}
	var opInteg struct {
		Cameras []struct {
			CameraID string `json:"camera_id"`
		} `json:"cameras"`
	}
	_ = json.Unmarshal(body, &opInteg)
	if len(opInteg.Cameras) != 3 {
		t.Fatalf("operator integrity should list 3 cameras, got %d", len(opInteg.Cameras))
	}
	foundCam1 := false
	for _, cam := range opInteg.Cameras {
		if cam.CameraID == "cam_002" || cam.CameraID == "cam_003" {
			t.Fatalf("operator integrity leaked %s", cam.CameraID)
		}
		if cam.CameraID == "cam_001" {
			foundCam1 = true
		}
	}
	if !foundCam1 {
		t.Fatal("operator integrity should include cam_001")
	}
	// Invalid params.
	for _, query := range []string{"hours=0", "hours=721", "gap_seconds=0", "gap_seconds=3601"} {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/ops/recording-integrity?"+query, admin, nil); status != http.StatusBadRequest {
			t.Fatalf("integrity %s should be 400, got %d: %s", query, status, resp)
		}
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ops/recording-integrity/check", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer recording check should be 403, got %d", status)
	}

	// POST check → tickets for cam_001 (gap) + cam_002 (no_data); rerun dedupes.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/recording-integrity/check", admin, map[string]any{"hours": 2, "gap_seconds": 60})
	if status != http.StatusOK || !strings.Contains(string(body), `"tickets_created":2`) {
		t.Fatalf("recording integrity check: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/recording-integrity/check", admin, map[string]any{"hours": 2, "gap_seconds": 60})
	if status != http.StatusOK || !strings.Contains(string(body), `"tickets_created":0`) {
		t.Fatalf("recording check rerun should dedupe: %d %.400s", status, body)
	}
	ctx := store.WithTenant(context.Background(), "default")
	recTickets, _ := memory.ListDeviceTickets(ctx, store.DeviceTicketFilter{Limit: 50})
	count := 0
	for _, ticket := range recTickets {
		if ticket.Category == "recording" && ticket.Status == "open" && strings.Contains(ticket.Title, "录像完整性") {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("expected 2 open recording tickets, got %d: %+v", count, recTickets)
	}
	// Fill the gaps → status ok and no additional ticket needed.
	p61AddSegment(t, memory, "seg61-c", "cam_001", now.Add(-70*time.Minute), now.Add(-60*time.Minute))
	p61AddSegment(t, memory, "seg61-d", "cam_001", now.Add(-5*time.Minute), now.Add(time.Minute))
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/recording-integrity?hours=2&gap_seconds=60", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("full coverage should be ok: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=ops.recording.check&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "ops.recording.check") {
		t.Fatalf("recording check audit missing: %d %s", status, body)
	}
}

func TestOpsOverview(t *testing.T) {
	ts, memory, _ := newP61Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	operator := login(t, ts, "operator", "Operator@123")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC()

	// Maintenance: cam_001 ptz, warranty due soon, maintenance overdue.
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/maintenance", admin, map[string]any{
		"camera_type": "ptz", "warranty_until": now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
		"last_maintenance_at": now.Add(-40 * 24 * time.Hour).Format(time.RFC3339), "maintenance_interval_days": 30,
	})
	if status != http.StatusOK {
		t.Fatalf("maintenance setup: %d %s", status, body)
	}
	// Quality: cam_001 ok, cam_002 failed (+ticket), cam_003 warning.
	if status, _ := p61UploadQuality(t, ts, admin, "cam_001", "sample_live"); status != http.StatusOK {
		t.Fatalf("quality ok upload failed: %d", status)
	}
	if status, _ := p61UploadQuality(t, ts, admin, "cam_002", "sample_black"); status != http.StatusOK {
		t.Fatalf("quality black upload failed: %d", status)
	}
	if status, _ := p61UploadQuality(t, ts, admin, "cam_003", "sample_blurred"); status != http.StatusOK {
		t.Fatalf("quality blur upload failed: %d", status)
	}
	// Recording: cam_001 enabled with 1h of the last 24h → gap; cam_002 enabled, no segments → no_data.
	p61SetRecording(t, memory, "cam_001", true)
	p61SetRecording(t, memory, "cam_002", true)
	p61AddSegment(t, memory, "ov-seg-1", "cam_001", now.Add(-90*time.Minute), now.Add(-30*time.Minute))
	// Manual ticket on cam_001 (offline category).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ops/tickets", operator, map[string]any{
		"camera_id": "cam_001", "category": "offline", "title": "CAM-001 间歇掉线",
	})
	if status != http.StatusCreated {
		t.Fatalf("manual ticket setup: %d %s", status, body)
	}

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/overview?days=1", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("ops overview: %d %s", status, body)
	}
	var ov struct {
		Days    int `json:"days"`
		Cameras struct {
			Total      int     `json:"total"`
			Online     int     `json:"online"`
			Offline    int     `json:"offline"`
			Degraded   int     `json:"degraded"`
			OnlineRate float64 `json:"online_rate"`
		} `json:"cameras"`
		ByArea  []map[string]any `json:"by_area"`
		ByType  []map[string]any `json:"by_type"`
		Quality struct {
			Checked     int     `json:"checked"`
			OK          int     `json:"ok"`
			Warning     int     `json:"warning"`
			Failed      int     `json:"failed"`
			LastCheckAt *string `json:"last_check_at"`
		} `json:"quality"`
		Recording   map[string]any `json:"recording"`
		Maintenance map[string]int `json:"maintenance"`
		Tickets     struct {
			Open         int            `json:"open"`
			InProgress   int            `json:"in_progress"`
			Total        int            `json:"total"`
			CriticalOpen int            `json:"critical_open"`
			ByCategory   map[string]int `json:"by_category"`
		} `json:"tickets"`
		CameraItems []map[string]any `json:"camera_items"`
	}
	if err := json.Unmarshal(body, &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.Days != 1 || ov.Cameras.Total != 6 || ov.Cameras.Online != 5 || ov.Cameras.Offline != 0 || ov.Cameras.Degraded != 1 {
		t.Fatalf("camera totals wrong: %+v", ov.Cameras)
	}
	if ov.Cameras.OnlineRate < 0.83 || ov.Cameras.OnlineRate > 0.84 {
		t.Fatalf("online_rate wrong: %v", ov.Cameras.OnlineRate)
	}
	areaMap := map[string]map[string]any{}
	for _, row := range ov.ByArea {
		areaMap[row["area_id"].(string)] = row
	}
	if areaMap["area_gate"]["total"].(float64) != 2 || areaMap["area_gate"]["online"].(float64) != 2 || areaMap["area_gate"]["online_rate"].(float64) != 1 {
		t.Fatalf("area_gate row wrong: %+v", areaMap["area_gate"])
	}
	if areaMap["area_building_b"]["total"].(float64) != 1 || areaMap["area_building_b"]["degraded"].(float64) != 1 || areaMap["area_building_b"]["online_rate"].(float64) != 0 {
		t.Fatalf("area_building_b row wrong: %+v", areaMap["area_building_b"])
	}
	if len(areaMap) != 4 {
		t.Fatalf("expected 4 areas, got %d", len(areaMap))
	}
	typeMap := map[string]map[string]any{}
	for _, row := range ov.ByType {
		typeMap[row["camera_type"].(string)] = row
	}
	if typeMap["ptz"]["total"].(float64) != 1 || typeMap["ptz"]["online"].(float64) != 1 ||
		typeMap["fixed"]["total"].(float64) != 5 || typeMap["fixed"]["online"].(float64) != 4 {
		t.Fatalf("by_type wrong: %+v", typeMap)
	}
	if ov.Quality.Checked != 3 || ov.Quality.OK != 1 || ov.Quality.Warning != 1 || ov.Quality.Failed != 1 || ov.Quality.LastCheckAt == nil {
		t.Fatalf("quality summary wrong: %+v", ov.Quality)
	}
	if ov.Recording["enabled"].(float64) != 2 || ov.Recording["gap"].(float64) != 1 || ov.Recording["no_data"].(float64) != 1 {
		t.Fatalf("recording summary wrong: %+v", ov.Recording)
	}
	if ov.Maintenance["warranty_due_soon"] != 1 || ov.Maintenance["maintenance_overdue"] != 1 {
		t.Fatalf("maintenance summary wrong: %+v", ov.Maintenance)
	}
	// Tickets: quality cam_002 (critical) + manual cam_001 (offline) → 2 open.
	if ov.Tickets.Open != 2 || ov.Tickets.CriticalOpen != 1 || ov.Tickets.ByCategory["quality"] != 1 || ov.Tickets.ByCategory["offline"] != 1 {
		t.Fatalf("ticket summary wrong: %+v", ov.Tickets)
	}
	if len(ov.CameraItems) != 6 {
		t.Fatalf("camera_items length wrong: %d", len(ov.CameraItems))
	}
	camItems := map[string]map[string]any{}
	for _, item := range ov.CameraItems {
		camItems[item["camera_id"].(string)] = item
	}
	c1 := camItems["cam_001"]
	if c1["camera_type"] != "ptz" || c1["maintenance_status"] != "overdue" || c1["warranty_status"] != "due_soon" ||
		c1["recording_status"] != "gap" || c1["open_tickets"].(float64) != 1 {
		t.Fatalf("cam_001 overview row wrong: %+v", c1)
	}
	lq, ok := c1["latest_quality"].(map[string]any)
	if !ok || lq["status"] != "ok" {
		t.Fatalf("cam_001 latest_quality wrong: %+v", c1["latest_quality"])
	}
	c2 := camItems["cam_002"]
	lq2, ok := c2["latest_quality"].(map[string]any)
	if !ok || lq2["status"] != "failed" || c2["recording_status"] != "no_data" || c2["open_tickets"].(float64) != 1 {
		t.Fatalf("cam_002 overview row wrong: %+v", c2)
	}
	if camItems["cam_004"]["status"] != "degraded" || camItems["cam_004"]["latest_quality"] != nil {
		t.Fatalf("cam_004 row wrong: %+v", camItems["cam_004"])
	}

	// Operator only sees their 3 cameras (cam_001, cam_005, cam_006) and scoped counts.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ops/overview?days=1", operator, nil)
	if status != http.StatusOK {
		t.Fatalf("operator overview: %d %s", status, body)
	}
	var opOv struct {
		Cameras struct {
			Total  int `json:"total"`
			Online int `json:"online"`
		} `json:"cameras"`
		ByArea  []map[string]any `json:"by_area"`
		Quality struct {
			Checked int `json:"checked"`
			OK      int `json:"ok"`
			Failed  int `json:"failed"`
		} `json:"quality"`
		Tickets struct {
			Open       int            `json:"open"`
			ByCategory map[string]int `json:"by_category"`
		} `json:"tickets"`
		CameraItems []map[string]any `json:"camera_items"`
	}
	if err := json.Unmarshal(body, &opOv); err != nil {
		t.Fatalf("decode operator overview: %v", err)
	}
	if opOv.Cameras.Total != 3 || opOv.Cameras.Online != 3 || len(opOv.ByArea) != 2 || len(opOv.CameraItems) != 3 {
		t.Fatalf("operator overview scope wrong: %+v", opOv)
	}
	if opOv.Quality.Checked != 1 || opOv.Quality.OK != 1 || opOv.Quality.Failed != 0 {
		t.Fatalf("operator quality summary should be scoped: %+v", opOv.Quality)
	}
	if opOv.Tickets.Open != 1 || opOv.Tickets.ByCategory["offline"] != 1 || opOv.Tickets.ByCategory["quality"] != 0 {
		t.Fatalf("operator ticket summary should be scoped: %+v", opOv.Tickets)
	}
	for _, areaRow := range opOv.ByArea {
		id := areaRow["area_id"].(string)
		if id == "area_building_a" || id == "area_building_b" {
			t.Fatalf("operator overview leaked area %s", id)
		}
	}

	// Invalid days.
	for _, q := range []string{"days=0", "days=91", "days=abc"} {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/ops/overview?"+q, admin, nil); status != http.StatusBadRequest {
			t.Fatalf("overview %s should be 400, got %d: %s", q, status, resp)
		}
	}
	if status, _ = doRawJSON(t, http.MethodGet, ts.URL+"/api/ops/overview", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview should be 401, got %d", status)
	}
}
