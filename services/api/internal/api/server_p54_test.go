package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// P54: video-wall preset CRUD (layout / dwell / camera sequence / auto-rotate).
func TestVideoWallPresetsCRUD(t *testing.T) {
	ts, _ := newP32Server(t)
	admin := login(t, ts, "admin", "Admin@123456")

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/video-wall/presets", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"items":[]`) {
		t.Fatalf("initial list: %d %s", status, body)
	}

	status, body = authorized(t, http.MethodPost, ts.URL+"/api/video-wall/presets", admin, map[string]any{
		"name": "夜间巡逻", "layout": 4, "dwell_seconds": 20,
		"camera_ids": []string{"cam_001", "cam_002", "cam_005"}, "auto_rotate": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, body)
	}
	var created struct {
		Item struct {
			ID           string   `json:"id"`
			Name         string   `json:"name"`
			Layout       int      `json:"layout"`
			DwellSeconds int      `json:"dwell_seconds"`
			CameraIDs    []string `json:"camera_ids"`
			AutoRotate   bool     `json:"auto_rotate"`
			TenantID     string   `json:"tenant_id"`
		} `json:"item"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Item.ID == "" || created.Item.Name != "夜间巡逻" || created.Item.Layout != 4 ||
		created.Item.DwellSeconds != 20 || len(created.Item.CameraIDs) != 3 || !created.Item.AutoRotate {
		t.Fatalf("unexpected created preset: %+v", created.Item)
	}
	if created.Item.TenantID != "default" {
		t.Fatalf("tenant not set: %+v", created.Item)
	}
	id := created.Item.ID

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/video-wall/presets", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), id) {
		t.Fatalf("list after create: %d %s", status, body)
	}

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/video-wall/presets/"+id, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"layout":4`) {
		t.Fatalf("get single: %d %s", status, body)
	}

	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/video-wall/presets/"+id, admin, map[string]any{
		"layout": 9, "dwell_seconds": 30, "auto_rotate": false,
		"camera_ids": []string{"cam_001", "cam_003"},
	})
	if status != http.StatusOK {
		t.Fatalf("patch: %d %s", status, body)
	}
	_ = json.Unmarshal(body, &created)
	if created.Item.Layout != 9 || created.Item.DwellSeconds != 30 || created.Item.AutoRotate ||
		len(created.Item.CameraIDs) != 2 || created.Item.Name != "夜间巡逻" {
		t.Fatalf("patch did not merge correctly: %+v", created.Item)
	}

	status, body = authorized(t, http.MethodDelete, ts.URL+"/api/video-wall/presets/"+id, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("delete: %d %s", status, body)
	}
	status, _ = authorized(t, http.MethodGet, ts.URL+"/api/video-wall/presets/"+id, admin, nil)
	if status != http.StatusNotFound {
		t.Fatalf("deleted preset should be 404, got %d", status)
	}
}

// P54: defaults, validation and permissions.
func TestVideoWallPresetValidation(t *testing.T) {
	ts, _ := newP32Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// Defaults: layout 4, dwell 15, auto-rotate on.
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/video-wall/presets", admin, map[string]any{
		"name": "默认布局",
	})
	if status != http.StatusCreated || !strings.Contains(string(body), `"layout":4`) ||
		!strings.Contains(string(body), `"dwell_seconds":15`) {
		t.Fatalf("defaults missing: %d %s", status, body)
	}

	bad := []map[string]any{
		{"name": ""},
		{"name": strings.Repeat("长", 61)},
		{"name": "x", "layout": 2},
		{"name": "x", "dwell_seconds": 3},
		{"name": "x", "dwell_seconds": 301},
		{"name": "x", "camera_ids": []string{"cam_001", "cam_001"}},
		{"name": "x", "camera_ids": []string{"cam_missing"}},
	}
	for i, payload := range bad {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/video-wall/presets", admin, payload)
		if status != http.StatusBadRequest {
			t.Fatalf("case %d should be 400, got %d: %s", i, status, body)
		}
	}

	// Viewers can read presets but cannot mutate them.
	status, _ = authorized(t, http.MethodGet, ts.URL+"/api/video-wall/presets", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("viewer list should be 200, got %d", status)
	}
	status, _ = authorized(t, http.MethodPost, ts.URL+"/api/video-wall/presets", viewer, map[string]any{"name": "x"})
	if status != http.StatusForbidden {
		t.Fatalf("viewer create should be 403, got %d", status)
	}

	// Unknown preset.
	status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/video-wall/presets/wall_missing", admin, map[string]any{"name": "y"})
	if status != http.StatusNotFound {
		t.Fatalf("patch missing should be 404, got %d", status)
	}
	status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/video-wall/presets/wall_missing", admin, nil)
	if status != http.StatusNotFound {
		t.Fatalf("delete missing should be 404, got %d", status)
	}
}
