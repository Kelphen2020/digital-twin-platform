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

func newP58Server(t *testing.T) (*httptest.Server, *store.Memory) {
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
	return ts, memory
}

func seedP58Event(t *testing.T, memory *store.Memory, id, cameraID, eventType string, at time.Time) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	camera, err := memory.GetCamera(ctx, cameraID)
	if err != nil {
		t.Fatalf("get camera %s: %v", cameraID, err)
	}
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: eventType, Severity: "warn", Confidence: 0.9, OccurredAt: at, Status: "new",
	}}); err != nil {
		t.Fatalf("seed event %s: %v", id, err)
	}
}

func TestEventFeedbackFalsePositiveFlow(t *testing.T) {
	ts, memory := newP58Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC()
	seedP58Event(t, memory, "evt_fp_1", "cam_001", "person", now.Add(-time.Hour))
	seedP58Event(t, memory, "evt_confirm_1", "cam_002", "vehicle", now.Add(-50*time.Minute))

	// Viewer cannot record feedback (no event.action permission).
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_fp_1/feedback", viewer, map[string]any{"verdict": "false_positive"}); status != http.StatusForbidden {
		t.Fatalf("viewer feedback should be 403, got %d", status)
	}

	// Mark false positive with a note.
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_fp_1/feedback", admin, map[string]any{
		"verdict": "false_positive", "note": "树影晃动导致误检",
	})
	if status != http.StatusOK {
		t.Fatalf("false positive feedback: %d %s", status, body)
	}
	var fp struct {
		OK    bool `json:"ok"`
		Event struct {
			Status   string     `json:"status"`
			ClosedAt *time.Time `json:"closed_at"`
		} `json:"event"`
		Feedback struct {
			Verdict  string `json:"verdict"`
			Note     string `json:"note"`
			Actor    string `json:"actor"`
			CameraID string `json:"camera_id"`
		} `json:"feedback"`
	}
	if err := json.Unmarshal(body, &fp); err != nil {
		t.Fatalf("decode feedback: %v", err)
	}
	if !fp.OK || fp.Event.Status != "false_positive" || fp.Event.ClosedAt == nil {
		t.Fatalf("event not marked false positive: %s", body)
	}
	if fp.Feedback.Verdict != "false_positive" || fp.Feedback.Actor != "admin" || fp.Feedback.Note != "树影晃动导致误检" || fp.Feedback.CameraID != "cam_001" {
		t.Fatalf("feedback record wrong: %+v", fp.Feedback)
	}
	// The GET event view reflects the new status.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_fp_1", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"false_positive"`) {
		t.Fatalf("event status not persisted: %d %s", status, body)
	}

	// False-positive events are terminal: ack/close are rejected, and a second
	// false-positive verdict is rejected.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_fp_1/ack", admin, nil); status != http.StatusConflict {
		t.Fatalf("ack of false-positive should be 409, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_fp_1/close", admin, map[string]any{}); status != http.StatusConflict {
		t.Fatalf("close of false-positive should be 409, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_fp_1/feedback", admin, map[string]any{"verdict": "false_positive"}); status != http.StatusConflict {
		t.Fatalf("duplicate false-positive verdict should be 409, got %d", status)
	}

	// Confirmed verdict records feedback but leaves the status untouched.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_confirm_1/feedback", admin, map[string]any{"verdict": "confirmed", "note": "确有其事"})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"new"`) {
		t.Fatalf("confirmed feedback: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_confirm_1/feedback", admin, map[string]any{"verdict": "bogus"}); status != http.StatusBadRequest {
		t.Fatalf("invalid verdict should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_missing/feedback", admin, map[string]any{"verdict": "confirmed"}); status != http.StatusNotFound {
		t.Fatalf("missing event should be 404, got %d", status)
	}

	// Feedback listing + filters.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/feedback?camera_id=cam_001", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":1`) || !strings.Contains(string(body), "tree-shadow") && !strings.Contains(string(body), "树影晃动") {
		t.Fatalf("feedback list: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/feedback?verdict=confirmed", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"event_id":"evt_confirm_1"`) || strings.Contains(string(body), "evt_fp_1") {
		t.Fatalf("verdict filter failed: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/feedback?verdict=bogus", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("bad verdict filter should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/feedback?limit=0", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("limit=0 should be 400, got %d", status)
	}
}

func TestEventReviewFlow(t *testing.T) {
	ts, memory := newP58Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	seedP58Event(t, memory, "evt_review_1", "cam_001", "intrusion", time.Now().UTC().Add(-time.Hour))
	seedP58Event(t, memory, "evt_review_2", "cam_001", "intrusion", time.Now().UTC().Add(-time.Hour))

	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_1/review", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer review should be 403, got %d", status)
	}
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_1/review", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"review"`) {
		t.Fatalf("review: %d %s", status, body)
	}
	// Idempotent second call.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_1/review", admin, nil); status != http.StatusOK {
		t.Fatalf("second review should be 200, got %d", status)
	}
	// review → close is allowed.
	if status, body = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_1/close", admin, map[string]any{"note": "已复核关闭"}); status != http.StatusOK || !strings.Contains(string(body), `"status":"closed"`) {
		t.Fatalf("close from review: %d %s", status, body)
	}
	// closed → review is rejected; review → false positive is allowed.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_1/review", admin, nil); status != http.StatusConflict {
		t.Fatalf("review of closed event should be 409, got %d", status)
	}
	if status, body = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_2/review", admin, nil); status != http.StatusOK {
		t.Fatalf("review second event: %d %s", status, body)
	}
	if status, body = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_2/feedback", admin, map[string]any{"verdict": "false_positive"}); status != http.StatusOK || !strings.Contains(string(body), `"status":"false_positive"`) {
		t.Fatalf("false positive from review: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_review_2/review", admin, nil); status != http.StatusConflict {
		t.Fatalf("review of false-positive should be 409, got %d", status)
	}
}

func TestFeedbackStatsRulesAdviceAndApply(t *testing.T) {
	ts, memory := newP58Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	base := time.Now().UTC().Add(-2 * time.Hour)

	// cam_001: 6 person events → 3 false positives + 2 confirmed (reviewed=5, rate=0.6)
	for i := 0; i < 6; i++ {
		seedP58Event(t, memory, "evt_stats_a"+string(rune('0'+i)), "cam_001", "person", base.Add(time.Duration(i)*time.Minute))
	}
	for i, verdict := range []string{"false_positive", "false_positive", "false_positive", "confirmed", "confirmed"} {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_stats_a"+string(rune('0'+i))+"/feedback", admin, map[string]any{"verdict": verdict})
		if status != http.StatusOK {
			t.Fatalf("seed feedback %d: %d %s", i, status, body)
		}
	}
	// cam_002: 5 vehicle events → 1 false positive + 4 confirmed (rate 0.2 → no change)
	for i := 0; i < 5; i++ {
		seedP58Event(t, memory, "evt_stats_b"+string(rune('0'+i)), "cam_002", "vehicle", base.Add(time.Duration(i)*time.Minute))
	}
	for i, verdict := range []string{"false_positive", "confirmed", "confirmed", "confirmed", "confirmed"} {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_stats_b"+string(rune('0'+i))+"/feedback", admin, map[string]any{"verdict": verdict})
		if status != http.StatusOK {
			t.Fatalf("seed cam_002 feedback %d: %d %s", i, status, body)
		}
	}

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/events/feedback/stats?days=7", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("stats: %d %s", status, body)
	}
	var stats struct {
		Days  int `json:"days"`
		Items []struct {
			CameraID          string  `json:"camera_id"`
			EventType         string  `json:"event_type"`
			Events            int     `json:"events"`
			FalsePositives    int     `json:"false_positives"`
			Confirmed         int     `json:"confirmed"`
			FalsePositiveRate float64 `json:"false_positive_rate"`
		} `json:"items"`
		Totals struct {
			Events            int     `json:"events"`
			FalsePositives    int     `json:"false_positives"`
			Confirmed         int     `json:"confirmed"`
			Reviewed          int     `json:"reviewed"`
			FalsePositiveRate float64 `json:"false_positive_rate"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(body, &stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.Days != 7 || len(stats.Items) != 2 {
		t.Fatalf("stats shape wrong: %s", body)
	}
	first := stats.Items[0]
	if first.CameraID != "cam_001" || first.EventType != "person" || first.Events != 6 || first.FalsePositives != 3 || first.Confirmed != 2 || first.FalsePositiveRate != 0.6 {
		t.Fatalf("cam_001 stats wrong: %+v", first)
	}
	if stats.Totals.Events != 11 || stats.Totals.FalsePositives != 4 || stats.Totals.Confirmed != 6 || stats.Totals.Reviewed != 10 || stats.Totals.FalsePositiveRate != 0.4 {
		t.Fatalf("totals wrong: %+v", stats.Totals)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/feedback/stats?days=0", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("days=0 should be 400, got %d", status)
	}

	// Advice for every camera.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/rules/advice?days=7", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("advice: %d %s", status, body)
	}
	var adviceResp struct {
		Items []struct {
			CameraID             string  `json:"camera_id"`
			CurrentThreshold     float64 `json:"current_threshold"`
			RecommendedThreshold float64 `json:"recommended_threshold"`
			Changed              bool    `json:"changed"`
			Reviewed             int     `json:"reviewed"`
			FalsePositiveRate    float64 `json:"false_positive_rate"`
			Reason               string  `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &adviceResp); err != nil {
		t.Fatalf("decode advice: %v", err)
	}
	byCamera := map[string]int{}
	for i, item := range adviceResp.Items {
		byCamera[item.CameraID] = i
	}
	aIndex, ok := byCamera["cam_001"]
	if !ok {
		t.Fatalf("no advice for cam_001: %s", body)
	}
	a := adviceResp.Items[aIndex]
	if a.CurrentThreshold != 0.6 || a.RecommendedThreshold != 0.7 || !a.Changed || a.Reviewed != 5 || a.FalsePositiveRate != 0.6 || !strings.Contains(a.Reason, "上调") {
		t.Fatalf("cam_001 advice wrong: %+v", a)
	}
	b := adviceResp.Items[byCamera["cam_002"]]
	if b.Changed || b.RecommendedThreshold != 0.6 || b.FalsePositiveRate != 0.2 {
		t.Fatalf("cam_002 should keep 0.6 at 20%% rate: %+v", b)
	}
	cam3 := adviceResp.Items[byCamera["cam_003"]]
	if cam3.Changed || !strings.Contains(cam3.Reason, "没有事件") {
		t.Fatalf("cam_003 should have no events/no change: %+v", cam3)
	}

	// Apply advice: viewer 403, admin 200, rules updated, audit written.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/rules/apply-advice", viewer, map[string]any{"days": 7}); status != http.StatusForbidden {
		t.Fatalf("viewer apply-advice should be 403, got %d", status)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/rules/apply-advice", admin, map[string]any{"days": 7})
	if status != http.StatusOK || !strings.Contains(string(body), `"applied":true`) {
		t.Fatalf("apply advice: %d %s", status, body)
	}
	var applied struct {
		Applied bool `json:"applied"`
		Rules   struct {
			ConfidenceThreshold float64 `json:"confidence_threshold"`
		} `json:"rules"`
	}
	_ = json.Unmarshal(body, &applied)
	if !applied.Applied || applied.Rules.ConfidenceThreshold != 0.7 {
		t.Fatalf("applied threshold wrong: %+v", applied)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/rules", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"confidence_threshold":0.7`) {
		t.Fatalf("rules not persisted: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=camera.rules.auto_tune&limit=5", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "camera.rules.auto_tune") {
		t.Fatalf("auto-tune audit missing: %d %s", status, body)
	}
}

func TestRulesPutP58Fields(t *testing.T) {
	ts, _ := newP58Server(t)
	admin := login(t, ts, "admin", "Admin@123456")

	payload := map[string]any{
		"confidence_threshold": 0.6, "dedupe_seconds": 5,
		"enabled_classes": []string{"person", "vehicle"}, "roi": nil,
		"confirm_frames": 3, "confirm_window_seconds": 15, "min_track_seconds": 2.5,
		"min_box_area": 0.01, "max_box_area": 0.5,
		"time_thresholds": []map[string]any{{"start": "22:00", "end": "06:00", "threshold": 0.85}},
	}
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/rules", admin, payload)
	if status != http.StatusOK {
		t.Fatalf("put rules: %d %s", status, body)
	}
	var saved struct {
		ConfirmFrames        int     `json:"confirm_frames"`
		ConfirmWindowSeconds int     `json:"confirm_window_seconds"`
		MinTrackSeconds      float64 `json:"min_track_seconds"`
		MinBoxArea           float64 `json:"min_box_area"`
		MaxBoxArea           float64 `json:"max_box_area"`
		TimeThresholds       []struct {
			Start     string  `json:"start"`
			End       string  `json:"end"`
			Threshold float64 `json:"threshold"`
		} `json:"time_thresholds"`
	}
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatalf("decode rules: %v", err)
	}
	if saved.ConfirmFrames != 3 || saved.ConfirmWindowSeconds != 15 || saved.MinTrackSeconds != 2.5 ||
		saved.MinBoxArea != 0.01 || saved.MaxBoxArea != 0.5 || len(saved.TimeThresholds) != 1 ||
		saved.TimeThresholds[0].Start != "22:00" || saved.TimeThresholds[0].Threshold != 0.85 {
		t.Fatalf("P58 rule fields not persisted: %+v", saved)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/rules", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"confirm_frames":3`) || !strings.Contains(string(body), `"time_thresholds":[`) {
		t.Fatalf("rules get: %d %s", status, body)
	}

	// Backward compatibility: an older client that omits the P58 fields must not
	// reset them (scripts/smoke.sh used to clobber confirm_frames/time_thresholds).
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/rules", admin, map[string]any{
		"confidence_threshold": 0.7, "dedupe_seconds": 5,
		"enabled_classes": []string{"person", "vehicle", "intrusion", "smoke", "no_helmet"}, "roi": nil,
	})
	if status != http.StatusOK {
		t.Fatalf("legacy put rules: %d %s", status, body)
	}
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatalf("decode legacy rules: %v", err)
	}
	if saved.ConfirmFrames != 3 || saved.ConfirmWindowSeconds != 15 || saved.MinTrackSeconds != 2.5 ||
		saved.MinBoxArea != 0.01 || saved.MaxBoxArea != 0.5 || len(saved.TimeThresholds) != 1 {
		t.Fatalf("legacy payload must preserve P58 rule fields: %+v", saved)
	}

	bad := []map[string]any{
		{"confidence_threshold": 0.6, "dedupe_seconds": 5, "confirm_frames": 21},
		{"confidence_threshold": 0.6, "dedupe_seconds": 5, "min_box_area": 0.6, "max_box_area": 0.2},
		{"confidence_threshold": 0.6, "dedupe_seconds": 5, "time_thresholds": []map[string]any{{"start": "25:00", "end": "01:00", "threshold": 0.8}}},
		{"confidence_threshold": 0.6, "dedupe_seconds": 5, "time_thresholds": []map[string]any{{"start": "22:00", "end": "06:00", "threshold": 1.5}}},
		{"confidence_threshold": 0.6, "dedupe_seconds": 5, "min_track_seconds": 301},
	}
	for i, payload := range bad {
		status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/rules", admin, payload)
		if status != http.StatusBadRequest {
			t.Fatalf("bad rules case %d should be 400, got %d: %s", i, status, body)
		}
	}
}
