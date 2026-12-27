package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/vlm"
)

func TestVLMStatusAndEventReview(t *testing.T) {
	ts, memory, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	now := time.Now().UTC().Truncate(time.Second)
	ctx := store.WithTenant(context.Background(), "default")
	events := []model.Event{
		{ID: "evt_v_smoke", CameraID: "cam_006", CameraCode: "CAM-006", CameraName: "主干道", Type: "smoke", Severity: "critical", Confidence: 0.95, OccurredAt: now.Add(-30 * time.Minute), Status: "new"},
		{ID: "evt_v_low", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "info", Confidence: 0.45, OccurredAt: now.Add(-40 * time.Minute), Status: "new"},
		{ID: "evt_v_fp", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "info", Confidence: 0.9, OccurredAt: now.Add(-50 * time.Minute), Status: "new", Attributes: map[string]any{"mock_verdict": "false_positive"}},
		{ID: "evt_v_scope", CameraID: "cam_002", CameraCode: "CAM-002", CameraName: "1号楼北侧", Type: "intrusion", Severity: "warn", Confidence: 0.8, OccurredAt: now.Add(-60 * time.Minute), Status: "new"},
	}
	if err := memory.CreateEvents(ctx, events); err != nil {
		t.Fatalf("seed events: %v", err)
	}

	// Status: mock provider by default, no secret material.
	if status, _ := doRawJSON(t, http.MethodGet, ts.URL+"/api/ai/status", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated AI status should be 401, got %d", status)
	}
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/ai/status", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("AI status: %d %s", status, body)
	}
	var statusResp struct {
		Provider vlm.Info `json:"provider"`
	}
	_ = json.Unmarshal(body, &statusResp)
	if statusResp.Provider.Name != "mock" || statusResp.Provider.Mode != "mock" || !statusResp.Provider.Mock ||
		statusResp.Provider.Model != "mock-heuristic-v1" || len(statusResp.Provider.Capabilities) != 2 || statusResp.Provider.APIKeyConfigured {
		t.Fatalf("mock status wrong: %+v", statusResp.Provider)
	}
	if strings.Contains(string(body), "api_key\"") && strings.Contains(string(body), "secret") {
		t.Fatalf("status leaked key material: %s", body)
	}

	// Review a high-confidence critical event → confirm (no snapshot yet).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_v_smoke/review", viewer, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("review: %d %s", status, body)
	}
	var reviewResp struct {
		Review   model.EventVLMReview `json:"review"`
		Provider vlm.Info             `json:"provider"`
	}
	_ = json.Unmarshal(body, &reviewResp)
	review := reviewResp.Review
	if !strings.HasPrefix(review.ID, "vlm_") || review.EventID != "evt_v_smoke" || review.Verdict != "confirm" ||
		review.Confidence <= 0 || review.Confidence > 1 || review.Description == "" || review.Reason == "" ||
		review.SuggestedAction == "" || len(review.Tags) == 0 || review.UsedImage || review.Provider != "mock" ||
		review.Model != "mock-heuristic-v1" || review.Actor != "viewer" || review.Confidence < 0.85 {
		t.Fatalf("review wrong: %+v", review)
	}
	if reviewResp.Provider.Name != "mock" {
		t.Fatalf("review provider info wrong: %+v", reviewResp.Provider)
	}
	if strings.Contains(string(body), `"raw_response"`) || strings.Contains(string(body), "mock 规则") == false {
		t.Fatalf("review response should include reason/description text and hide raw: %s", body)
	}

	// Low confidence → uncertain; mock_verdict override → false_positive.
	for _, tc := range []struct{ eventID, want string }{{"evt_v_low", "uncertain"}, {"evt_v_fp", "false_positive"}} {
		status, body = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/"+tc.eventID+"/review", operator, map[string]any{})
		if status != http.StatusOK {
			t.Fatalf("review %s: %d %s", tc.eventID, status, body)
		}
		var resp struct {
			Review model.EventVLMReview `json:"review"`
		}
		_ = json.Unmarshal(body, &resp)
		if resp.Review.Verdict != tc.want {
			t.Fatalf("review %s verdict = %s want %s (%+v)", tc.eventID, resp.Review.Verdict, tc.want, resp.Review)
		}
	}

	// History (newest first) + audit.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ai/events/evt_v_smoke/reviews", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), review.ID) || !strings.Contains(string(body), `"total":1`) {
		t.Fatalf("review history: %d %.300s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/ai/events/evt_v_smoke/reviews?limit=0", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("limit=0 should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_missing/review", viewer, map[string]any{}); status != http.StatusNotFound {
		t.Fatalf("missing event review should be 404, got %d", status)
	}
	if status, _ = doRawJSON(t, http.MethodPost, ts.URL+"/api/ai/events/evt_v_smoke/review", "", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated review should be 401, got %d", status)
	}
	// Operator cannot review an event outside their areas (cam_002 not in operator areas).
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_v_scope/review", operator, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("operator out-of-scope review should be 403, got %d", status)
	}
	if status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=vlm.review&limit=20", admin, nil); status != http.StatusOK || !strings.Contains(string(body), review.ID) || !strings.Contains(string(body), "evt_v_smoke") {
		t.Fatalf("vlm.review audit missing: %d %.300s", status, body)
	}

	// Upload a real snapshot → review again uses the image (used_image=true).
	jpeg, err := os.ReadFile("../quality/testdata/sample_live.jpg")
	if err != nil {
		t.Fatalf("read sample jpeg: %v", err)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/events/evt_v_smoke/snapshot", admin, map[string]any{"image_base64": base64.StdEncoding.EncodeToString(jpeg)})
	if status != http.StatusOK {
		t.Fatalf("upload snapshot: %d %.300s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_v_smoke/review", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("review with snapshot: %d %s", status, body)
	}
	var withImage struct {
		Review model.EventVLMReview `json:"review"`
	}
	_ = json.Unmarshal(body, &withImage)
	if !withImage.Review.UsedImage || !strings.Contains(withImage.Review.Description, "快照") || !strings.Contains(withImage.Review.Description, "1280×720") || !strings.Contains(strings.Join(withImage.Review.Tags, ","), "with_snapshot") {
		t.Fatalf("review with snapshot wrong: %+v", withImage.Review)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ai/events/evt_v_smoke/reviews?limit=5", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), withImage.Review.ID) {
		t.Fatalf("latest review missing from history: %d %.300s", status, body)
	}

	_ = server
}

func TestVLMSearchIntentMock(t *testing.T) {
	ts, memory, _ := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	now := time.Now().UTC().Truncate(time.Second)
	ctx := store.WithTenant(context.Background(), "default")
	events := []model.Event{
		{ID: "evt_s_blue", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "info", Confidence: 0.8, OccurredAt: now.Add(-30 * time.Minute), Status: "new", Attributes: map[string]any{"color": "blue", "plate": "京A12345"}},
		{ID: "evt_s_red", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "warn", Confidence: 0.7, OccurredAt: now.Add(-90 * time.Minute), Status: "new", Attributes: map[string]any{"color": "red"}},
		{ID: "evt_s_smoke", CameraID: "cam_006", CameraCode: "CAM-006", CameraName: "主干道", Type: "smoke", Severity: "critical", Confidence: 0.95, OccurredAt: now.Add(-20 * time.Minute), Status: "new"},
		{ID: "evt_s_old_smoke", CameraID: "cam_006", CameraCode: "CAM-006", CameraName: "主干道", Type: "smoke", Severity: "critical", Confidence: 0.9, OccurredAt: now.Add(-3 * time.Hour), Status: "closed"},
		{ID: "evt_s_scope", CameraID: "cam_002", CameraCode: "CAM-002", CameraName: "1号楼北侧", Type: "intrusion", Severity: "warn", Confidence: 0.85, OccurredAt: now.Add(-10 * time.Minute), Status: "new"},
	}
	if err := memory.CreateEvents(ctx, events); err != nil {
		t.Fatalf("seed events: %v", err)
	}
	intentCall := func(token string, payload map[string]any) (int, map[string]any) {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/ai/search-intent", token, payload)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		return status, parsed
	}

	// "最近1小时 蓝色 车辆" → type vehicle + color=blue + 1h window → evt_s_blue only.
	status, resp := intentCall(admin, map[string]any{"query": "最近1小时 蓝色 车辆"})
	if status != http.StatusOK {
		t.Fatalf("intent: %d %+v", status, resp)
	}
	intent, _ := resp["intent"].(map[string]any)
	if intent["type"] != "vehicle" || intent["attrs"].(map[string]any)["color"] != "blue" || intent["from"] == nil || intent["to"] == nil || intent["explanation"] == "" {
		t.Fatalf("intent wrong: %+v", intent)
	}
	fromTime, _ := time.Parse(time.RFC3339, intent["from"].(string))
	if delta := time.Since(fromTime); delta < 59*time.Minute || delta > 61*time.Minute {
		t.Fatalf("from should be ~1h ago: %v (delta %v)", fromTime, delta)
	}
	if resp["executed"] != true || resp["total"].(float64) != 1 {
		t.Fatalf("expected 1 result: %+v", resp)
	}
	items, _ := resp["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "evt_s_blue" {
		t.Fatalf("wrong NL result item: %+v", items)
	}
	if resp["provider"].(map[string]any)["name"] != "mock" {
		t.Fatalf("provider wrong: %+v", resp["provider"])
	}

	// execute=false → parse only, no search.
	status, resp = intentCall(admin, map[string]any{"query": "最近1小时 蓝色 车辆", "execute": false})
	if status != http.StatusOK || resp["executed"] != false || resp["total"].(float64) != 0 || len(resp["items"].([]any)) != 0 {
		t.Fatalf("execute=false wrong: %d %+v", status, resp)
	}
	if resp["intent"].(map[string]any)["type"] != "vehicle" {
		t.Fatalf("execute=false should still return intent")
	}

	// "严重 烟雾": severity critical; both smoke events (no time filter).
	_, resp = intentCall(admin, map[string]any{"query": "严重 烟雾"})
	if resp["intent"].(map[string]any)["type"] != "smoke" || resp["intent"].(map[string]any)["severity"] != "critical" || resp["total"].(float64) != 2 {
		t.Fatalf("smoke critical intent wrong: %+v", resp)
	}

	// Scope: operator cannot see cam_002 intrusion; viewer can.
	_, resp = intentCall(operator, map[string]any{"query": "CAM-002 的入侵事件"})
	intent = resp["intent"].(map[string]any)
	if intent["camera_id"] != nil && intent["camera_id"] != "" {
		t.Fatalf("operator intent must not resolve an invisible camera: %+v", intent)
	}
	if resp["total"].(float64) != 0 || len(resp["items"].([]any)) != 0 {
		t.Fatalf("operator should not see out-of-scope intrusion events: %+v", resp)
	}
	_, resp = intentCall(viewer, map[string]any{"query": "入侵"})
	if resp["total"].(float64) != 1 {
		t.Fatalf("viewer should see the intrusion event: %+v", resp)
	}
	// Operator NL search for vehicle returns masked plate attr (P64 masking, operator role).
	_, resp = intentCall(operator, map[string]any{"query": "最近1小时 蓝色 车辆"})
	opItems := resp["items"].([]any)
	if len(opItems) != 1 {
		t.Fatalf("operator blue vehicle result wrong: %+v", resp)
	}
	attrs := opItems[0].(map[string]any)["attributes"].(map[string]any)
	if attrs["plate"] != "京A***45" || attrs["color"] != "blue" {
		t.Fatalf("operator NL result should be masked: %+v", attrs)
	}
	// Admin sees the original plate.
	_, resp = intentCall(admin, map[string]any{"query": "最近1小时 蓝色 车辆"})
	adminAttrs := resp["items"].([]any)[0].(map[string]any)["attributes"].(map[string]any)
	if adminAttrs["plate"] != "京A12345" {
		t.Fatalf("admin NL result should be unmasked: %+v", adminAttrs)
	}

	// limit respected.
	_, resp = intentCall(admin, map[string]any{"query": "车辆", "limit": 1})
	if resp["limit"].(float64) != 1 || len(resp["items"].([]any)) != 1 || resp["total"].(float64) != 2 {
		t.Fatalf("limit not respected: %+v", resp)
	}
	// Unstructured query falls back to keyword q → no hits.
	_, resp = intentCall(admin, map[string]any{"query": "莫名其妙"})
	if resp["intent"].(map[string]any)["q"] != "莫名其妙" || resp["total"].(float64) != 0 {
		t.Fatalf("unstructured keyword fallback wrong: %+v", resp)
	}

	// Validation + auth + audit.
	if status, _ := intentCall(admin, map[string]any{"query": ""}); status != http.StatusBadRequest {
		t.Fatalf("empty query should be 400, got %d", status)
	}
	if status, _ := intentCall(admin, map[string]any{"query": strings.Repeat("长", 501)}); status != http.StatusBadRequest {
		t.Fatalf("too-long query should be 400, got %d", status)
	}
	if status, _ := doRawJSON(t, http.MethodPost, ts.URL+"/api/ai/search-intent", "", map[string]any{"query": "车辆"}); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search-intent should be 401, got %d", status)
	}
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/audit?action=vlm.search_intent&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "evt_s_blue") == false && !strings.Contains(string(body), "search_intent") {
		t.Fatalf("vlm.search_intent audit missing: %d %.300s", status, body)
	}
}

// fakeVLM is an httptest OpenAI-compatible chat/completions stub that serves
// both review and intent prompts and records what it received.
type fakeVLM struct {
	mu         sync.Mutex
	server     *httptest.Server
	reviewHits int
	intentHits int
	auth       string
	model      string
	lastBody   string
	fail       bool
}

func newFakeVLM(t *testing.T) *fakeVLM {
	t.Helper()
	f := &fakeVLM{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		System := ""
		if len(body.Messages) > 0 {
			System, _ = body.Messages[0].Content.(string)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = r.Header.Get("Authorization")
		f.model = body.Model
		f.lastBody = string(raw)
		if f.fail {
			http.Error(w, "fake-vlm-down", http.StatusInternalServerError)
			return
		}
		var content string
		if strings.Contains(System, "复核助手") {
			f.reviewHits++
			content = "```json\n{\"verdict\":\"false_positive\",\"confidence\":0.91,\"description\":\"OpenAI 兼容复核：画面为空场景\",\"reason\":\"未发现目标\",\"suggested_action\":\"人工复核后标记误报\",\"tags\":[\"empty_scene\",\"vlm\"]}\n```"
		} else if strings.Contains(System, "意图解析器") {
			f.intentHits++
			from := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
			to := time.Now().UTC().Format(time.RFC3339)
			content = "{\"type\":\"vehicle\",\"severity\":\"info\",\"status\":\"\",\"camera_code\":\"CAM-001\",\"attrs\":{\"color\":\"blue\"},\"q\":\"\",\"from\":\"" + from + "\",\"to\":\"" + to + "\",\"sort\":\"occurred_desc\",\"explanation\":\"OpenAI 兼容解析：蓝色车辆（东门入口）\"}"
		} else {
			content = "{}"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": content}}}})
	}))
	t.Cleanup(f.server.Close)
	return f
}

func TestVLMPluggableOpenAIAdapter(t *testing.T) {
	ts, memory, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC().Truncate(time.Second)
	ctx := store.WithTenant(context.Background(), "default")
	if err := memory.CreateEvents(ctx, []model.Event{
		{ID: "evt_p_vehicle", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "info", Confidence: 0.8, OccurredAt: now.Add(-30 * time.Minute), Status: "new", Attributes: map[string]any{"color": "blue"}},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	fake := newFakeVLM(t)
	server.SetVLM(vlm.NewOpenAI(vlm.OpenAIConfig{BaseURL: fake.server.URL + "/v1", APIKey: "sk-p67-secret", Model: "vision-test", Timeout: 5 * time.Second}))
	t.Cleanup(func() { server.SetVLM(vlm.NewMock()) })

	// Status reflects the plugged-in provider and never exposes the API key.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/ai/status", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("status: %d %s", status, body)
	}
	var st struct {
		Provider vlm.Info `json:"provider"`
	}
	_ = json.Unmarshal(body, &st)
	if st.Provider.Name != "openai" || st.Provider.Mode != "openai" || st.Provider.Model != "vision-test" || st.Provider.Mock ||
		!st.Provider.APIKeyConfigured || !strings.Contains(st.Provider.BaseURL, "127.0.0.1") {
		t.Fatalf("openai status wrong: %+v", st.Provider)
	}
	if strings.Contains(string(body), "sk-p67-secret") {
		t.Fatalf("status leaked the API key: %s", body)
	}

	// Review through the OpenAI-compatible adapter (with a snapshot so image_url is sent).
	jpeg, err := os.ReadFile("../quality/testdata/sample_live.jpg")
	if err != nil {
		t.Fatalf("read sample jpeg: %v", err)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/events/evt_p_vehicle/snapshot", admin, map[string]any{"image_base64": base64.StdEncoding.EncodeToString(jpeg)}); status != http.StatusOK {
		t.Fatalf("snapshot upload: %d", status)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_p_vehicle/review", viewer, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("openai review: %d %s", status, body)
	}
	var rev struct {
		Review   model.EventVLMReview `json:"review"`
		Provider vlm.Info             `json:"provider"`
	}
	_ = json.Unmarshal(body, &rev)
	if rev.Review.Verdict != "false_positive" || rev.Review.Confidence != 0.91 || rev.Review.Provider != "openai" ||
		rev.Review.Model != "vision-test" || !rev.Review.UsedImage || !strings.Contains(rev.Review.Description, "画面为空场景") ||
		rev.Review.SuggestedAction != "人工复核后标记误报" || rev.Provider.Name != "openai" {
		t.Fatalf("openai review wrong: %+v / %+v", rev.Review, rev.Provider)
	}
	fake.mu.Lock()
	reviewHits, auth, modelName, lastBody := fake.reviewHits, fake.auth, fake.model, fake.lastBody
	fake.mu.Unlock()
	if reviewHits != 1 || auth != "Bearer sk-p67-secret" || modelName != "vision-test" {
		t.Fatalf("fake VLM request wrong: hits=%d auth=%q model=%q", reviewHits, auth, modelName)
	}
	if !strings.Contains(lastBody, "data:image/jpeg;base64,") || !strings.Contains(lastBody, "evt_p_vehicle") {
		t.Fatalf("fake VLM body should contain event metadata + snapshot data URL: %.300s", lastBody)
	}

	// Natural-language intent through the OpenAI-compatible adapter executes the search.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/ai/search-intent", viewer, map[string]any{"query": "东门入口 蓝色车辆"})
	if status != http.StatusOK {
		t.Fatalf("openai search-intent: %d %s", status, body)
	}
	var si struct {
		Intent   vlm.SearchIntent `json:"intent"`
		Provider vlm.Info         `json:"provider"`
		Executed bool             `json:"executed"`
		Total    int              `json:"total"`
		Items    []model.Event    `json:"items"`
	}
	_ = json.Unmarshal(body, &si)
	if !si.Executed || si.Provider.Name != "openai" || si.Intent.Type != "vehicle" || si.Intent.CameraID != "cam_001" ||
		si.Intent.CameraCode != "CAM-001" || si.Intent.Attrs["color"] != "blue" || si.Intent.Explanation == "" || si.Total != 1 || len(si.Items) != 1 || si.Items[0].ID != "evt_p_vehicle" {
		t.Fatalf("openai search-intent result wrong: %+v", si)
	}
	fake.mu.Lock()
	intentHits := fake.intentHits
	fake.mu.Unlock()
	if intentHits != 1 {
		t.Fatalf("fake VLM intent hits = %d want 1", intentHits)
	}

	// Provider failure → 502 vlm_error for both endpoints (no review row written).
	fake.mu.Lock()
	fake.fail = true
	fake.mu.Unlock()
	if status, body := authorized(t, http.MethodPost, ts.URL+"/api/ai/events/evt_p_vehicle/review", viewer, map[string]any{}); status != http.StatusBadGateway || !strings.Contains(string(body), "vlm_error") {
		t.Fatalf("failing provider review should be 502 vlm_error: %d %s", status, body)
	}
	if status, body := authorized(t, http.MethodPost, ts.URL+"/api/ai/search-intent", viewer, map[string]any{"query": "车辆"}); status != http.StatusBadGateway || !strings.Contains(string(body), "vlm_error") {
		t.Fatalf("failing provider intent should be 502 vlm_error: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/ai/events/evt_p_vehicle/reviews", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("reviews after failure: %d", status)
	}
	var hist struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(body, &hist)
	if hist.Total != 1 {
		t.Fatalf("failed review must not be persisted; history total = %d", hist.Total)
	}
}
