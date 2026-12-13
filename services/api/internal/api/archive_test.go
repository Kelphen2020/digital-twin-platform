package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

// newArchiveServer builds an API with the archive job enabled and a short
// retention so tests can create expired events.
func newArchiveServer(t *testing.T, retention time.Duration) (*httptest.Server, *store.Memory, string) {
	t.Helper()
	memory := store.NewMemory(20000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetArchiveJob(retention, time.Hour)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts, memory, login(t, ts, "admin", "Admin@123456")
}

func TestArchiveRunEndpoint(t *testing.T) {
	ts, memory, admin := newArchiveServer(t, 24*time.Hour)
	ctx := store.WithTenant(context.Background(), "default")

	cameras, err := memory.ListCameras(ctx)
	if err != nil || len(cameras) == 0 {
		t.Fatalf("cameras: %v", err)
	}
	camera := cameras[0]
	now := time.Now().UTC()
	base := func(id string, at time.Time) model.Event {
		return model.Event{ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
			Type: "intrusion", Severity: "warn", Confidence: 0.9, OccurredAt: at, Status: "new"}
	}
	if err := memory.CreateEvents(ctx, []model.Event{
		base("evt_arch_endpoint_old_1", now.Add(-72*time.Hour)),
		base("evt_arch_endpoint_old_2", now.Add(-48*time.Hour)),
		base("evt_arch_endpoint_new", now.Add(-1*time.Hour)),
	}); err != nil {
		t.Fatalf("seed events: %v", err)
	}

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/admin/archive/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":true`) {
		t.Fatalf("status: %d %s", status, body)
	}

	status, body = authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/run", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("run: %d %s", status, body)
	}
	var payload struct {
		Results []struct {
			Tenant    string `json:"tenant"`
			Archived  int64  `json:"archived"`
			Purged    int64  `json:"purged"`
			ObjectKey string `json:"object_key"`
			Error     string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Results) == 0 {
		t.Fatal("expected at least one tenant result")
	}
	var archived, purged int64
	for _, result := range payload.Results {
		if result.Error != "" {
			t.Fatalf("archive error: %s", result.Error)
		}
		archived += result.Archived
		purged += result.Purged
	}
	if archived != 2 || purged != 2 {
		t.Fatalf("expected 2 archived/purged, got %d/%d", archived, purged)
	}

	// Retained events survive.
	remaining, err := memory.ListEvents(ctx, model.EventFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(remaining) != 1 {
		t.Fatalf("expected 1 retained event, got %d", len(remaining))
	}

	// Status now reports cumulative totals.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/admin/archive/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"purged_total":2`) {
		t.Fatalf("status after run: %d %s", status, body)
	}
}

func TestArchiveDisabled(t *testing.T) {
	ts, _, admin := newArchiveServer(t, 0)
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/run", admin, nil)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "archive_disabled") {
		t.Fatalf("disabled archive should be 400: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/admin/archive/status", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) {
		t.Fatalf("disabled status: %d %s", status, body)
	}
}

func TestArchiveRequiresAdmin(t *testing.T) {
	ts, _, _ := newArchiveServer(t, time.Hour)
	viewer := login(t, ts, "viewer", "Viewer@123")
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/run", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer run should be 403, got %d", status)
	}
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/admin/archive/status", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer status should be 403, got %d", status)
	}
}

// P52: an archived object can be restored, and replaying it is idempotent.
func TestArchiveRestore(t *testing.T) {
	ts, memory, admin := newArchiveServer(t, 24*time.Hour)
	ctx := store.WithTenant(context.Background(), "default")

	cameras, err := memory.ListCameras(ctx)
	if err != nil || len(cameras) == 0 {
		t.Fatalf("cameras: %v", err)
	}
	camera := cameras[0]
	now := time.Now().UTC()
	base := func(id string, at time.Time) model.Event {
		return model.Event{ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
			Type: "intrusion", Severity: "warn", Confidence: 0.9, OccurredAt: at, Status: "closed"}
	}
	if err := memory.CreateEvents(ctx, []model.Event{
		base("evt_restore_1", now.Add(-72*time.Hour)),
		base("evt_restore_2", now.Add(-48*time.Hour)),
		base("evt_restore_keep", now.Add(-time.Hour)),
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/run", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("archive run: %d %s", status, body)
	}
	var runPayload struct {
		Results []struct {
			ObjectKey string `json:"object_key"`
			Archived  int64  `json:"archived"`
		} `json:"results"`
	}
	_ = json.Unmarshal(body, &runPayload)
	var key string
	for _, result := range runPayload.Results {
		if result.Archived > 0 {
			key = result.ObjectKey
		}
	}
	if key == "" {
		t.Fatalf("no archive artifact produced: %s", body)
	}

	// After archiving only the in-window event remains.
	remaining, _ := memory.ListEvents(ctx, model.EventFilter{Limit: 10})
	if len(remaining) != 1 {
		t.Fatalf("expected 1 event after archive, got %d", len(remaining))
	}

	// Restore brings the archived events back.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/restore", admin,
		map[string]any{"key": key})
	if status != http.StatusOK {
		t.Fatalf("restore: %d %s", status, body)
	}
	var restorePayload struct {
		Imported int64  `json:"imported"`
		Skipped  int64  `json:"skipped"`
		Total    int64  `json:"total"`
		TenantID string `json:"tenant_id"`
	}
	if err := json.Unmarshal(body, &restorePayload); err != nil {
		t.Fatalf("decode restore: %v", err)
	}
	if restorePayload.TenantID != "default" || restorePayload.Total != 2 || restorePayload.Imported != 2 || restorePayload.Skipped != 0 {
		t.Fatalf("unexpected restore payload: %s", body)
	}
	afterRestore, _ := memory.ListEvents(ctx, model.EventFilter{Limit: 10})
	if len(afterRestore) != 3 {
		t.Fatalf("expected 3 events after restore, got %d", len(afterRestore))
	}

	// Replaying the same archive is a no-op (idempotent).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/restore", admin,
		map[string]any{"key": key})
	if status != http.StatusOK {
		t.Fatalf("second restore: %d %s", status, body)
	}
	_ = json.Unmarshal(body, &restorePayload)
	if restorePayload.Imported != 0 || restorePayload.Skipped != 2 {
		t.Fatalf("replay should skip everything: %s", body)
	}
	afterReplay, _ := memory.ListEvents(ctx, model.EventFilter{Limit: 10})
	if len(afterReplay) != 3 {
		t.Fatalf("replay must not duplicate events, got %d", len(afterReplay))
	}
}

func TestArchiveRestoreValidation(t *testing.T) {
	ts, _, admin := newArchiveServer(t, time.Hour)
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/restore", admin, map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("missing key should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/restore", admin,
		map[string]any{"key": "event-archive-default-20260101T000000Z"}); status != http.StatusNotFound {
		t.Fatalf("unknown artifact should be 404, got %d", status)
	}
	viewer := login(t, ts, "viewer", "Viewer@123")
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/admin/archive/restore", viewer,
		map[string]any{"key": "x"}); status != http.StatusForbidden {
		t.Fatalf("viewer should be 403, got %d", status)
	}
}
